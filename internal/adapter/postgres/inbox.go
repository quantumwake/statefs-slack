package postgres

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// Add to Slack (docs/SPEC-0003-add-to-slack.md): the pending installs and
// the inbox of Slack's events. Store implements core.Installs and
// core.Inbox next to core.Orgs.

// inboxChannel is the NOTIFY channel of new inbox rows; the payload is the
// tenant.
const inboxChannel = "statefs_slack_inbox"

// Save implements core.Installs.
func (s *Store) Save(ctx context.Context, p core.PendingInstall) error {
	if p.Stage == "" {
		p.Stage = core.StageAllow
	}
	_, err := s.pool.Exec(ctx, `
INSERT INTO installs (state_hash, stage, tenant, tenant_slug, enroll_url, code, username, created_by, expires_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		p.StateHash, p.Stage, p.Tenant, p.TenantSlug, p.SealedEnrollURL, nullBytes(p.SealedCode), p.Username, p.Admin, p.ExpiresAt)
	if err != nil {
		return fmt.Errorf("save install: %w", err)
	}
	return nil
}

// Take implements core.Installs: one DELETE ... RETURNING, so two
// callbacks with the same state, or two finish calls with the same handle,
// cannot both win.
func (s *Store) Take(ctx context.Context, stage, stateHash string) (core.PendingInstall, error) {
	var p core.PendingInstall
	err := s.pool.QueryRow(ctx, `
DELETE FROM installs WHERE state_hash = $1 AND stage = $2
RETURNING state_hash, stage, tenant, tenant_slug, enroll_url, code, username, created_by, expires_at`, stateHash, stage).
		Scan(&p.StateHash, &p.Stage, &p.Tenant, &p.TenantSlug, &p.SealedEnrollURL, &p.SealedCode, &p.Username, &p.Admin, &p.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.PendingInstall{}, fmt.Errorf("install: %w", core.ErrNotFound)
	}
	if err != nil {
		return core.PendingInstall{}, fmt.Errorf("take install: %w", err)
	}
	return p, nil
}

// Prune implements core.Installs.
func (s *Store) Prune(ctx context.Context, now time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM installs WHERE expires_at < $1`, now)
	if err != nil {
		return 0, fmt.Errorf("prune installs: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// Add implements core.Inbox. The unique event id makes a repeat a no-op.
func (s *Store) Add(ctx context.Context, e core.InboxEvent) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
INSERT INTO inbox (event_id, tenant, team_id, event, received_at) VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (event_id) DO NOTHING`, e.EventID, e.Tenant, e.Team, e.Payload, e.ReceivedAt)
	if err != nil {
		return false, fmt.Errorf("add event: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// Next implements core.Inbox.
func (s *Store) Next(ctx context.Context, tenant string, limit int) ([]core.InboxRow, error) {
	rows, err := s.pool.Query(ctx, `
SELECT id, event_id, tenant, team_id, event, received_at FROM inbox WHERE tenant = $1 ORDER BY id LIMIT $2`, tenant, limit)
	if err != nil {
		return nil, fmt.Errorf("read inbox: %w", err)
	}
	defer rows.Close()
	var out []core.InboxRow
	for rows.Next() {
		var r core.InboxRow
		if err := rows.Scan(&r.ID, &r.EventID, &r.Tenant, &r.Team, &r.Payload, &r.ReceivedAt); err != nil {
			return nil, fmt.Errorf("read inbox: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read inbox: %w", err)
	}
	return out, nil
}

// Done implements core.Inbox.
func (s *Store) Done(ctx context.Context, id int64) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM inbox WHERE id = $1`, id); err != nil {
		return fmt.Errorf("delete inbox row: %w", err)
	}
	return nil
}

// Drop implements core.Inbox.
func (s *Store) Drop(ctx context.Context, cutoff time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM inbox WHERE received_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("drop old inbox rows: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// Clear implements core.Inbox.
func (s *Store) Clear(ctx context.Context, tenant string) (int, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM inbox WHERE tenant = $1`, tenant)
	if err != nil {
		return 0, fmt.Errorf("clear the inbox: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// inboxHub tells the waiters of Wait that a row was added. It is the one
// LISTEN connection of a Store: a Wait for each organization's bridge
// shares it.
type inboxHub struct {
	mu      sync.Mutex
	waiters map[string]map[chan struct{}]struct{} // tenant → waiters
	started bool
}

func (h *inboxHub) subscribe(tenant string) (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	if h.waiters == nil {
		h.waiters = map[string]map[chan struct{}]struct{}{}
	}
	if h.waiters[tenant] == nil {
		h.waiters[tenant] = map[chan struct{}]struct{}{}
	}
	h.waiters[tenant][ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.waiters[tenant], ch)
		if len(h.waiters[tenant]) == 0 {
			delete(h.waiters, tenant)
		}
		h.mu.Unlock()
	}
}

// wake wakes the waiters of a tenant, or of every tenant when tenant is "".
func (h *inboxHub) wake(tenant string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for t, set := range h.waiters {
		if tenant != "" && t != tenant {
			continue
		}
		for ch := range set {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}

// Wait implements core.Inbox. The first Wait starts the Store's LISTEN
// connection. When that connection is down, or a notification was missed,
// Wait still returns at d, and the caller reads the inbox again.
func (s *Store) Wait(ctx context.Context, tenant string, d time.Duration) error {
	s.startInboxListener()
	ch, done := s.hub.subscribe(tenant)
	defer done()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ch:
		return nil
	case <-t.C:
		return nil
	case <-s.life.Done():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Store) startInboxListener() {
	s.hub.mu.Lock()
	start := !s.hub.started && !s.cfg.DisableListen
	s.hub.started = true
	s.hub.mu.Unlock()
	if !start {
		return
	}
	s.listening.Add(1)
	go func() {
		defer s.listening.Done()
		s.listenInbox(s.life)
	}()
}

// listenInbox keeps a connection that LISTENs on the inbox channel until
// ctx ends, and connects again after it breaks. Every waiter is woken
// after each connect, because a notification sent while the connection
// was down is lost.
func (s *Store) listenInbox(ctx context.Context) {
	wait := time.Second
	for ctx.Err() == nil {
		conn, err := pgx.Connect(ctx, s.cfg.DSN)
		if err == nil {
			_, err = conn.Exec(ctx, `LISTEN `+inboxChannel)
			if err != nil {
				conn.Close(context.WithoutCancel(ctx))
			}
		}
		if err != nil {
			if !sleep(ctx, wait) {
				return
			}
			wait = min(wait*2, 30*time.Second)
			continue
		}
		wait = time.Second
		s.hub.wake("")
		for ctx.Err() == nil {
			n, err := conn.WaitForNotification(ctx)
			if err != nil {
				break
			}
			s.hub.wake(n.Payload)
		}
		conn.Close(context.WithoutCancel(ctx))
	}
}

var (
	_ core.Installs = (*Store)(nil)
	_ core.Inbox    = (*Store)(nil)
)
