package postgres

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// channelName is the NOTIFY channel that the triggers use.
const channelName = "statefs_slack"

// pending is the set of tenants that the reader of a Watch has not yet
// taken. Adding never blocks, so a slow reader loses nothing: a tenant
// that changes twice is delivered once.
type pending struct {
	mu   sync.Mutex
	list []string
	wake chan struct{}
}

func newPending() *pending { return &pending{wake: make(chan struct{}, 1)} }

func (p *pending) add(tenants ...string) {
	p.mu.Lock()
	for _, t := range tenants {
		if !slices.Contains(p.list, t) {
			p.list = append(p.list, t)
		}
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// pump sends the pending tenants to out until ctx ends, then closes out.
func (p *pending) pump(ctx context.Context, out chan<- string) {
	defer close(out)
	for {
		p.mu.Lock()
		var next string
		have := len(p.list) > 0
		if have {
			next, p.list = p.list[0], p.list[1:]
		}
		p.mu.Unlock()
		if !have {
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
			}
			continue
		}
		select {
		case out <- next:
		case <-ctx.Done():
			return
		}
	}
}

// Watch implements core.Orgs.
//
// It LISTENs for the triggers' NOTIFY, and every PollInterval, and after
// every reconnect, it reads the tenants again and reports each one that
// exists and each one it knew that has gone. A NOTIFY that was sent while
// the connection was down is lost; the poll finds what it changed.
func (s *Store) Watch(ctx context.Context) (<-chan string, error) {
	// The first read fails the call early when the database is down.
	known, err := s.tenants(ctx)
	if err != nil {
		return nil, err
	}
	p := newPending()
	out := make(chan string)
	go p.pump(ctx, out)
	go s.watch(ctx, p, known)
	return out, nil
}

// tenants answers every tenant that has a record.
func (s *Store) tenants(ctx context.Context) ([]string, error) {
	orgs, err := s.All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(orgs))
	for i, o := range orgs {
		out[i] = o.Tenant
	}
	return out, nil
}

func (s *Store) watch(ctx context.Context, p *pending, known []string) {
	var conn *pgx.Conn
	defer func() {
		if conn != nil {
			conn.Close(context.WithoutCancel(ctx))
		}
	}()
	wait := time.Second
	for ctx.Err() == nil {
		if conn == nil && !s.cfg.DisableListen {
			c, err := s.listen(ctx)
			if err != nil {
				if !sleep(ctx, wait) {
					return
				}
				wait = min(wait*2, 30*time.Second)
				// Without LISTEN the poll still runs.
				known = s.poll(ctx, p, known)
				continue
			}
			conn, wait = c, time.Second
			// Anything sent before LISTEN was on is found by a read.
			known = s.poll(ctx, p, known)
		}

		if conn == nil {
			if !sleep(ctx, s.cfg.PollInterval) {
				return
			}
			known = s.poll(ctx, p, known)
			continue
		}

		wctx, cancel := context.WithTimeout(ctx, s.cfg.PollInterval)
		n, err := conn.WaitForNotification(wctx)
		cancel()
		switch {
		case err == nil:
			p.add(n.Payload)
		case ctx.Err() != nil:
			return
		case errors.Is(err, context.DeadlineExceeded):
			known = s.poll(ctx, p, known)
		default:
			// The connection broke: drop it, and read everything again once
			// the next LISTEN is on.
			conn.Close(context.WithoutCancel(ctx))
			conn = nil
		}
	}
}

// listen opens a connection of its own (a pooled connection would be
// handed to someone else) and LISTENs.
func (s *Store) listen(ctx context.Context) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, s.cfg.DSN)
	if err != nil {
		return nil, redact(err, s.cfg.DSN)
	}
	if _, err := conn.Exec(ctx, `LISTEN `+channelName); err != nil {
		conn.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	return conn, nil
}

// poll reports every tenant that exists now and every one in known that
// is gone, and answers the tenants that exist now. A failed read changes
// nothing.
func (s *Store) poll(ctx context.Context, p *pending, known []string) []string {
	now, err := s.tenants(ctx)
	if err != nil {
		return known
	}
	p.add(now...)
	for _, t := range known {
		if !slices.Contains(now, t) {
			p.add(t)
		}
	}
	return now
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
