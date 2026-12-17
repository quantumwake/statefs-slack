package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// This file reads the people that an admin's page shows. Slack limits how
// often the gateway may ask, and a large workspace has more people than the
// limit allows to read at once. So the gateway never lists the people of a
// workspace: it reads the members of the linked channel, and then the names
// of those members, a limited number each minute. What it read it keeps.

const (
	// membersTTL is how long the members of a channel are kept.
	membersTTL = time.Minute
	// namesTTL is how long the name of a person is kept.
	namesTTL = 12 * time.Hour
	// lookupsPerMinute is the most names that the gateway reads for one
	// workspace in a minute. Slack allows about 100 (users.info, tier 4), and
	// the workspace's bridge reads names with the same bot token.
	lookupsPerMinute = 80
	// fillReserve is the part of lookupsPerMinute that the reading in the
	// background leaves for a person who waits.
	fillReserve = 20
	// fillFor bounds one reading in the background.
	fillFor = 2 * time.Hour
	// lookupsAtOnce is how many names are read side by side.
	lookupsAtOnce = 8
	// maxRosters bounds the workspaces whose people are kept.
	maxRosters = 200
)

// roster is what Slack said about the people of one workspace.
type roster struct {
	reading sync.Mutex // held while names are read: one reader at a time

	mu      sync.Mutex
	members map[string]memberList
	users   map[string]knownUser
	minute  time.Time // when the minute of spent began
	spent   int       // names read in that minute
	until   time.Time // Slack asked for no call before this time
	want    map[string]bool
	filling bool // a reading in the background runs
}

type memberList struct {
	at  time.Time
	ids []string
}

type knownUser struct {
	SlackUser
	at time.Time
}

// missing answers the ids whose names are not known, in order.
func (r *roster) missing(ids []string, now time.Time) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.missingLocked(ids, now)
}

func (r *roster) missingLocked(ids []string, now time.Time) []string {
	var out []string
	for _, id := range ids {
		if u, ok := r.users[id]; !ok || now.Sub(u.at) >= namesTTL {
			out = append(out, id)
		}
	}
	return out
}

// take answers how many of n names may be read now, and counts them.
// reserve is the part of the minute that the caller leaves alone.
func (r *roster) take(n, reserve int, now time.Time) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.Before(r.until) {
		return 0
	}
	if now.Sub(r.minute) >= time.Minute {
		r.minute, r.spent = now, 0
	}
	n = max(0, min(n, lookupsPerMinute-reserve-r.spent))
	r.spent += n
	return n
}

// learn keeps a person.
func (r *roster) learn(u SlackUser, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.users[u.ID] = knownUser{SlackUser: u, at: now}
}

// pause keeps Slack's answer 429: no name is read before the time it gave.
func (r *roster) pause(until time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if until.After(r.until) {
		r.until = until
	}
}

// known answers the people of ids whose names were read, by id. A name that
// is old still shows until it is read again.
func (r *roster) known(ids []string) map[string]SlackUser {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]SlackUser{}
	for _, id := range ids {
		if u, ok := r.users[id]; ok {
			out[id] = u.SlackUser
		}
	}
	return out
}

// queue adds ids to what the background reads, and tells if the caller must
// start it.
func (r *roster) queue(ids []string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range ids {
		r.want[id] = true
	}
	start := !r.filling
	r.filling = true
	return start
}

// next answers the names that the background must still read, and how long
// it must wait first. With none left, or with stop, the reading has ended.
func (r *roster) next(now time.Time, stop bool) ([]string, time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]string, 0, len(r.want))
	for id := range r.want {
		ids = append(ids, id)
	}
	ids = r.missingLocked(ids, now)
	if stop || len(ids) == 0 {
		r.want, r.filling = map[string]bool{}, false
		return nil, 0
	}
	wait := r.until.Sub(now)
	if r.spent >= lookupsPerMinute-fillReserve {
		wait = max(wait, r.minute.Add(time.Minute).Sub(now))
	}
	return ids, max(wait, 0)
}

// roster answers what is kept of the organization's workspace.
func (d *PeopleDesk) roster(org Org) *roster {
	key := org.Tenant + "\x00" + org.TeamID
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.rosters[key]
	if r == nil {
		if len(d.rosters) >= maxRosters {
			clear(d.rosters)
		}
		r = &roster{members: map[string]memberList{}, users: map[string]knownUser{}, want: map[string]bool{}}
		d.rosters[key] = r
	}
	return r
}

// channelsOf answers the Slack channel of a link, or of every link when
// conversation is "". ErrNotFound: there is no such link.
func (d *PeopleDesk) channelsOf(ctx context.Context, org Org, conversation string) ([]string, error) {
	links, err := d.orgs.Links(ctx, org.Tenant)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range links {
		if conversation == "" || l.Conversation == conversation {
			out = append(out, l.Channel)
		}
	}
	if conversation != "" && len(out) == 0 {
		return nil, fmt.Errorf("the link of %q: %w", conversation, ErrNotFound)
	}
	return out, nil
}

// channelMembers answers the ids of the members of a Slack channel, bots
// too. When Slack asks to wait, what was read before is still good.
// ErrNotMember: the bot cannot see the channel.
func (d *PeopleDesk) channelMembers(ctx context.Context, org Org, channel string) ([]string, error) {
	r, now := d.roster(org), d.clock.Now()
	r.mu.Lock()
	kept, have := r.members[channel]
	r.mu.Unlock()
	if have && now.Sub(kept.at) < membersTTL {
		return kept.ids, nil
	}
	bot, err := d.botToken(org)
	if err != nil {
		return nil, err
	}
	ids, err := d.slack.Members(ctx, bot, channel)
	switch {
	case errors.Is(err, ErrRateLimited) && have:
		return kept.ids, nil
	case errors.Is(err, ErrNotFound):
		return nil, fmt.Errorf("channel %s: %w", channel, ErrNotMember)
	case err != nil:
		return nil, err
	}
	r.mu.Lock()
	r.members[channel] = memberList{at: now, ids: ids}
	r.mu.Unlock()
	return ids, nil
}

// lookup reads the names of ids that are not known, as many as this minute
// allows, and answers the ids that are left. Slack's 429 is no error: the
// ids are left, and nothing is read until the time that Slack gave.
func (d *PeopleDesk) lookup(ctx context.Context, org Org, ids []string, reserve int) ([]string, error) {
	r := d.roster(org)
	r.reading.Lock()
	defer r.reading.Unlock()
	now := d.clock.Now()
	ids = r.missing(ids, now)
	n := r.take(len(ids), reserve, now)
	if n == 0 {
		return ids, nil
	}
	bot, err := d.botToken(org)
	if err != nil {
		return ids, err
	}
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex // failed
		failed error
		places = make(chan struct{}, lookupsAtOnce)
	)
	stopped := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return failed != nil
	}
	for _, id := range ids[:n] {
		places <- struct{}{}
		if stopped() {
			<-places
			break
		}
		wg.Go(func() {
			defer func() { <-places }()
			u, err := d.slack.User(ctx, bot, org.TeamID, id)
			if errors.Is(err, ErrNotFound) {
				u, err = SlackUser{ID: id, Outside: true}, nil
			}
			if err != nil {
				mu.Lock()
				failed = err
				mu.Unlock()
				return
			}
			r.learn(u, now)
		})
	}
	wg.Wait()
	if errors.Is(failed, ErrRateLimited) {
		r.pause(now.Add(RetryAfter(failed, time.Minute)))
		failed = nil
	}
	return r.missing(ids, now), failed
}

// peopleOf answers the people of ids by id, and how many names are still to
// be read. The background reads those.
func (d *PeopleDesk) peopleOf(ctx context.Context, org Org, ids []string) (map[string]SlackUser, int, error) {
	r := d.roster(org)
	left, err := d.lookup(ctx, org, ids, 0)
	if err == nil && len(left) > 0 && r.queue(left) {
		go d.fill(org.Tenant, org.TeamID, r)
	}
	return r.known(ids), len(left), err
}

// fill reads the names that a request had no room for, at the pace that
// Slack allows. It ends when none is left, when Slack fails, or when the
// organization is no longer connected; the next request starts it again.
func (d *PeopleDesk) fill(tenant, team string, r *roster) {
	ctx, cancel := context.WithTimeout(context.Background(), fillFor)
	defer cancel()
	for {
		ids, wait := r.next(d.clock.Now(), false)
		if len(ids) == 0 {
			return
		}
		err := d.clock.Sleep(ctx, wait)
		if err == nil {
			var org Org
			if org, err = d.org(ctx, tenant); err == nil && org.TeamID != team {
				err = ErrNotConnected
			}
			if err == nil {
				_, err = d.lookup(ctx, org, ids, fillReserve)
			}
		}
		if err != nil {
			r.next(d.clock.Now(), true)
			return
		}
	}
}

// names answers the people of ids by id. Names are a help for the admin:
// when Slack does not answer, the ids still show.
func (d *PeopleDesk) names(ctx context.Context, org Org, ids []string) map[string]SlackUser {
	if len(ids) == 0 {
		return nil
	}
	out, _, _ := d.peopleOf(ctx, org, ids)
	return out
}

// FoundUser is a person of a search, with the member they are connected to
// ("" for none).
type FoundUser struct {
	SlackUser
	Member string
}

// Search answers the members of the Slack channel of a link whose name holds
// q, or whose id is q, ordered by name, at most 20. With no conversation it
// looks in the channels of all links: a page that does not know the link
// asks so. It never looks at the rest of the workspace.
//
// The names of a large channel are read over some minutes, the connected
// people first. ErrNamesLoading: nobody was found, and names are still to be
// read.
func (d *PeopleDesk) Search(ctx context.Context, who Principal, conversation, q string) ([]FoundUser, error) {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" || len(q) > 100 {
		return nil, fmt.Errorf("%w: q is a part of a name", ErrBadInput)
	}
	org, err := d.org(ctx, who.Tenant)
	if err != nil {
		return nil, err
	}
	channels, err := d.channelsOf(ctx, org, conversation)
	if err != nil {
		return nil, err
	}
	member := map[string]bool{}
	for _, ch := range channels {
		ids, err := d.channelMembers(ctx, org, ch)
		if conversation == "" && errors.Is(err, ErrNotMember) {
			continue // a link that is refused: the others still count
		}
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			member[id] = true
		}
	}
	connected, err := d.connected(ctx, org)
	if err != nil {
		return nil, err
	}
	// The person whose id was typed, then the connected people, then the rest.
	rank := func(id string) int {
		switch {
		case strings.ToLower(id) == q:
			return 0
		case connected[id] != "":
			return 1
		}
		return 2
	}
	ids := make([]string, 0, len(member))
	for id := range member {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(x, y string) int {
		if c := rank(x) - rank(y); c != 0 {
			return c
		}
		return strings.Compare(x, y)
	})
	users, left, err := d.peopleOf(ctx, org, ids)
	if err != nil {
		return nil, err
	}
	var out []FoundUser
	for _, u := range users {
		if !u.Outside && (strings.ToLower(u.ID) == q || strings.Contains(strings.ToLower(u.Name), q) || strings.Contains(strings.ToLower(u.RealName), q)) {
			out = append(out, FoundUser{SlackUser: u, Member: connected[u.ID]})
		}
	}
	if len(out) == 0 && left > 0 {
		return nil, ErrNamesLoading
	}
	slices.SortFunc(out, func(x, y FoundUser) int {
		if c := strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name)); c != 0 {
			return c
		}
		return strings.Compare(x.ID, y.ID)
	})
	if len(out) > maxFound {
		out = out[:maxFound]
	}
	return out, nil
}

// connected answers the member of each connected Slack user.
func (d *PeopleDesk) connected(ctx context.Context, org Org) (map[string]string, error) {
	people, err := d.people.PeopleOf(ctx, org.Tenant, org.TeamID)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, p := range people {
		out[p.SlackUser] = p.Member
	}
	return out, nil
}

// slackUsers answers the Slack user ids of selected people.
func slackUsers(people []TalkPerson) []string {
	out := make([]string, len(people))
	for i, p := range people {
		out[i] = p.SlackUser
	}
	return out
}
