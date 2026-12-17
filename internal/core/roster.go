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
	membersTTL = 5 * time.Minute
	// membersFresh is how old they may be when somebody seems to be missing:
	// the person may have joined the channel a moment ago.
	membersFresh = 10 * time.Second
	// namesTTL is how long the name of a person is kept, and unreadFor how
	// long a person whom Slack could not answer for is not asked about again.
	namesTTL  = 24 * time.Hour
	unreadFor = 5 * time.Minute
	// NamesPerMinute is the most names that the gateway reads for one
	// workspace in a minute, in all its processes together. Slack allows
	// about 100 (users.info, tier 4) for the workspace. The rest is for the
	// workspace's bridge, which reads the names of writers with the same bot
	// token, and for a person who is named by id (the eighth part more).
	// A process that shares the work takes its part (WithNamesPerMinute).
	NamesPerMinute = 80
	// fillFor bounds one reading in the background.
	fillFor = 24 * time.Hour
	// lookupsAtOnce is how many names are read side by side.
	lookupsAtOnce = 8
	// maxRosters bounds the workspaces whose people are kept.
	maxRosters = 200
)

// roster is what Slack said about the people of one workspace.
type roster struct {
	reading chan struct{} // holds one token while names are read: one reader at a time
	limit   int           // the most names in a minute
	used    time.Time     // when it was asked for last; PeopleDesk.mu guards it

	mu      sync.Mutex
	members map[string]memberList
	users   map[string]knownUser
	unread  map[string]time.Time // whom Slack could not answer for, and when
	minute  time.Time            // when the minute of spent began
	spent   int                  // names read in that minute
	until   time.Time            // Slack asked for no call before this time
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

// reserve is the part of a minute that the reading in the background leaves
// for a person who waits, and extra what a person named by id may take above
// the limit.
func (r *roster) reserve() int { return r.limit / 4 }
func (r *roster) extra() int   { return max(1, r.limit/8) }

// missing answers the ids whose names are to be read now, in order.
func (r *roster) missing(ids []string, now time.Time) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.missingLocked(ids, now)
}

func (r *roster) missingLocked(ids []string, now time.Time) []string {
	var out []string
	for _, id := range ids {
		if at, ok := r.unread[id]; ok && now.Sub(at) < unreadFor {
			continue
		}
		if u, ok := r.users[id]; !ok || now.Sub(u.at) >= namesTTL {
			out = append(out, id)
		}
	}
	return out
}

// take answers how many of n names may be read now, and counts them.
// reserve is the part of the minute that the caller leaves alone; below 0 it
// is what the caller may take above the limit.
func (r *roster) take(n, reserve int, now time.Time) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.Before(r.until) {
		return 0
	}
	if now.Sub(r.minute) >= time.Minute {
		r.minute, r.spent = now, 0
	}
	n = max(0, min(n, r.limit-reserve-r.spent))
	r.spent += n
	return n
}

// give returns n names that take counted and nobody asked for.
func (r *roster) give(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spent -= n
}

// learn keeps a person.
func (r *roster) learn(u SlackUser, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.users[u.ID] = knownUser{SlackUser: u, at: now}
	delete(r.unread, u.ID)
}

// skip keeps that Slack could not answer for a person: one such member must
// not stop the names of the others.
func (r *roster) skip(id string, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unread[id] = now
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
	if r.spent >= r.limit-r.reserve() {
		wait = max(wait, r.minute.Add(time.Minute).Sub(now))
	}
	return ids, max(wait, 0)
}

// WithNamesPerMinute sets the part of NamesPerMinute that this process may
// take. Slack counts the calls of all processes together.
func (d *PeopleDesk) WithNamesPerMinute(n int) *PeopleDesk {
	d.namesPerMinute = max(1, n)
	return d
}

// roster answers what is kept of the organization's workspace. With too many
// kept, the one that nobody asked for the longest goes. One whose names are
// being read stays: the reader holds it, and a second one would count the
// same minute from zero.
func (d *PeopleDesk) roster(org Org) *roster {
	key, now := org.Tenant+"\x00"+org.TeamID, d.clock.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.rosters[key]
	if r == nil {
		if len(d.rosters) >= maxRosters {
			oldest := ""
			for k, o := range d.rosters {
				if !o.busy() && (oldest == "" || o.used.Before(d.rosters[oldest].used)) {
					oldest = k
				}
			}
			delete(d.rosters, oldest)
		}
		r = &roster{
			reading: make(chan struct{}, 1), limit: d.namesPerMinute,
			members: map[string]memberList{}, users: map[string]knownUser{}, unread: map[string]time.Time{}, want: map[string]bool{},
		}
		d.rosters[key] = r
	}
	r.used = now
	return r
}

// busy tells if the background reads names of the workspace.
func (r *roster) busy() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.filling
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
// too, as they were at most maxAge ago. When Slack asks to wait, what was
// read before is still good. ErrNotMember: the bot cannot see the channel.
func (d *PeopleDesk) channelMembers(ctx context.Context, org Org, channel string, maxAge time.Duration) ([]string, error) {
	r, now := d.roster(org), d.clock.Now()
	r.mu.Lock()
	kept, have := r.members[channel]
	r.mu.Unlock()
	if have && now.Sub(kept.at) < maxAge {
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
// allows. Slack's 429 is no error: nothing is read until the time that Slack
// gave. A person whom Slack cannot answer for is skipped for a while. The
// error is for a failure of them all: Slack or the token does not work.
func (d *PeopleDesk) lookup(ctx context.Context, org Org, r *roster, ids []string, reserve int) error {
	select {
	case r.reading <- struct{}{}:
		defer func() { <-r.reading }()
	case <-ctx.Done():
		return ctx.Err()
	}
	now := d.clock.Now()
	ids = r.missing(ids, now)
	bot, err := d.botToken(org)
	if err != nil {
		return err
	}
	n := r.take(len(ids), reserve, now)
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex // the three below
		read   int        // Slack answered
		bad    int        // Slack could not answer for this person
		failed error      // the last failure
		stop   bool       // ask for no more
		places = make(chan struct{}, lookupsAtOnce)
		asked  int
	)
	stopped := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return stop
	}
	for _, id := range ids[:n] {
		places <- struct{}{}
		if stopped() {
			<-places
			break
		}
		asked++
		wg.Go(func() {
			defer func() { <-places }()
			u, err := d.slack.User(ctx, bot, org.TeamID, id)
			if errors.Is(err, ErrNotFound) {
				u, err = SlackUser{ID: id, Outside: true}, nil
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				read++
				r.learn(u, now)
			case errors.Is(err, ErrRateLimited):
				r.pause(now.Add(RetryAfter(err, time.Minute)))
				stop = true
			case errors.Is(err, ErrTokenInvalid) || ctx.Err() != nil:
				failed, stop = err, true
			default:
				r.skip(id, now)
				failed = err
				bad++
				stop = stop || bad > lookupsAtOnce
			}
		})
	}
	wg.Wait()
	r.give(n - asked)
	if read > 0 && !stop {
		return nil
	}
	return failed
}

// peopleOf answers the people of ids by id, those whose names are read, and
// if some are not. The background reads those. reserve is as in take.
func (d *PeopleDesk) peopleOf(ctx context.Context, org Org, ids []string, reserve int) (map[string]SlackUser, bool, error) {
	r := d.roster(org)
	err := d.lookup(ctx, org, r, ids, reserve)
	if err == nil {
		if left := r.missing(ids, d.clock.Now()); len(left) > 0 && r.queue(left) {
			go d.fill(org.Tenant, org.TeamID, r)
		}
	}
	users := r.known(ids)
	loading := slices.ContainsFunc(ids, func(id string) bool { _, ok := users[id]; return !ok })
	return users, loading, err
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
				err = d.lookup(ctx, org, r, ids, r.reserve())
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
	out, _, _ := d.peopleOf(ctx, org, ids, 0)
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
// The names of a large channel are read over a longer time, the connected
// people first. loading tells that some are still to be read: there may be
// more people than the answer has. A person whose id is q is read at once.
func (d *PeopleDesk) Search(ctx context.Context, who Principal, conversation, q string) (found []FoundUser, loading bool, err error) {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" || len(q) > 100 {
		return nil, false, fmt.Errorf("%w: q is a part of a name", ErrBadInput)
	}
	org, err := d.org(ctx, who.Tenant)
	if err != nil {
		return nil, false, err
	}
	channels, err := d.channelsOf(ctx, org, conversation)
	if err != nil {
		return nil, false, err
	}
	member := map[string]bool{}
	for _, ch := range channels {
		ids, err := d.channelMembers(ctx, org, ch, membersTTL)
		if conversation == "" && errors.Is(err, ErrNotMember) {
			continue // a link that is refused: the others still count
		}
		if err != nil {
			return nil, false, err
		}
		for _, id := range ids {
			member[id] = true
		}
	}
	connected, err := d.connected(ctx, org)
	if err != nil {
		return nil, false, err
	}
	ids, reserve := make([]string, 0, len(member)), 0
	for id := range member {
		ids = append(ids, id)
	}
	if i := slices.IndexFunc(ids, func(id string) bool { return strings.EqualFold(id, q) }); i >= 0 {
		ids, reserve = ids[i:i+1], -d.roster(org).extra()
	}
	// The connected people first, then the rest.
	rank := func(id string) int {
		if connected[id] != "" {
			return 0
		}
		return 1
	}
	slices.SortFunc(ids, func(x, y string) int {
		if c := rank(x) - rank(y); c != 0 {
			return c
		}
		return strings.Compare(x, y)
	})
	users, loading, err := d.peopleOf(ctx, org, ids, reserve)
	// Slack fails now, and some names are known: those are an answer.
	if err != nil && (len(users) == 0 || errors.Is(err, ErrTokenInvalid) || ctx.Err() != nil) {
		return nil, false, err
	}
	var out []FoundUser
	for _, u := range users {
		if !u.Outside && (strings.EqualFold(u.ID, q) || strings.Contains(strings.ToLower(u.Name), q) || strings.Contains(strings.ToLower(u.RealName), q)) {
			out = append(out, FoundUser{SlackUser: u, Member: connected[u.ID]})
		}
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
	return out, loading, nil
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
