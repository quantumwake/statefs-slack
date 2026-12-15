package core

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// The times of MemberList (SPEC-0005 §3, §7).
const (
	// memberRefresh is how old the list may be before it is read again. The
	// rule allows 10 minutes; half of that leaves room for a retry.
	memberRefresh = 5 * time.Minute
	// memberMaxAge is how old the last good list may be and still count,
	// when the directory does not answer: the 10 minutes of the rule, and
	// the 10 more minutes that the spec accepts.
	memberMaxAge = 20 * time.Minute
	// memberRetry is the least time between two reads, so that a directory
	// that is down is not asked once for each message.
	memberRetry = 30 * time.Second
)

// MemberList keeps the live people of one organization, as the gateway's
// own seat reads them. A refusal, no answer, and a list that lacks the
// gateway's own seat are failures, never an empty organization: the last
// good list stays until memberMaxAge, and after that nobody is known.
type MemberList struct {
	src   MemberSource
	self  string // the gateway's enrolled username
	clock Clock

	mu     sync.Mutex
	people map[string]bool
	at     time.Time // when the good list was asked for
	tried  time.Time
}

// NewMemberList builds a MemberList. self is the username that the
// gateway's seat is enrolled with.
func NewMemberList(src MemberSource, self string, clock Clock) *MemberList {
	return &MemberList{src: src, self: self, clock: clock}
}

// refresh reads the list when it is older than maxAge. The caller holds mu.
func (l *MemberList) refresh(ctx context.Context, maxAge time.Duration) error {
	now := l.clock.Now()
	if !l.at.IsZero() && now.Sub(l.at) < maxAge {
		return nil
	}
	if !l.tried.IsZero() && now.Sub(l.tried) < memberRetry {
		return nil // asked a moment ago; the age of the list decides
	}
	l.tried = now
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	members, err := l.src.Members(ctx)
	if err != nil {
		return fmt.Errorf("list the members: %w", err)
	}
	people, self := map[string]bool{}, false
	for _, m := range members {
		self = self || m.Username == l.self
		if m.Kind == KindPerson {
			people[m.Username] = true
		}
	}
	if !self {
		return fmt.Errorf("list the members: the list lacks the gateway's own seat")
	}
	l.people, l.at = people, now
	return nil
}

// Has tells if username is a person of the organization now. known is
// false when there is no list that is young enough: then nobody may be
// addressed. since is when the person connected: a list that is older is
// read again before it says no, because the person may be new.
func (l *MemberList) Has(ctx context.Context, username string, since time.Time) (ok, known bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.refresh(ctx, memberRefresh) // the age of the last good list decides
	if !l.people[username] && !l.at.After(since) {
		_ = l.refresh(ctx, 0)
	}
	if l.at.IsZero() || l.clock.Now().Sub(l.at) >= memberMaxAge {
		return false, false
	}
	return l.people[username], true
}

// Gone answers those of the connections whose member is not a person of
// the organization any more. It reads the list again first, and answers an
// error when it cannot: then nobody is gone. A connection that is younger
// than the list is left out.
func (l *MemberList) Gone(ctx context.Context, people []Person) ([]Person, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.refresh(ctx, memberRefresh); err != nil {
		return nil, err
	}
	if l.at.IsZero() || l.clock.Now().Sub(l.at) >= memberMaxAge {
		return nil, fmt.Errorf("the list of members is too old")
	}
	var gone []Person
	for _, p := range people {
		if !l.people[p.Member] && p.ConnectedAt.Before(l.at) {
			gone = append(gone, p)
		}
	}
	return gone, nil
}

// KindPerson is the kind of a member that is a person (a service is not).
const KindPerson = "person"
