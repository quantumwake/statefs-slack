package postgres

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// Config configures Store.
type Config struct {
	// DSN is the connection string (postgres://user:pass@host/db). It is
	// never logged or put in an error.
	DSN string
	// PollInterval is how often Watch reads every tenant again, as the
	// fallback of LISTEN (30 s).
	PollInterval time.Duration
	// DisableListen makes Watch rely on the poll alone (for a test of the
	// fallback).
	DisableListen bool
}

// Store implements core.Orgs.
type Store struct {
	cfg  Config
	pool *pgxpool.Pool

	hub       *inboxHub
	life      context.Context // ends at Close: it stops the inbox's LISTEN
	stop      context.CancelFunc
	listening *sync.WaitGroup
}

// Open connects to the database. It does not migrate: call Migrate first.
func Open(ctx context.Context, cfg Config) (*Store, error) {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 30 * time.Second
	}
	pool, err := pgxpool.New(ctx, cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", redact(err, cfg.DSN))
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres: %w", redact(err, cfg.DSN))
	}
	life, stop := context.WithCancel(context.Background())
	return &Store{cfg: cfg, pool: pool, hub: &inboxHub{}, life: life, stop: stop, listening: &sync.WaitGroup{}}, nil
}

// Close stops the inbox's LISTEN and closes the connections.
func (s *Store) Close() {
	s.stop()
	s.listening.Wait()
	s.pool.Close()
}

// Ping answers nil when the database answers.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

const orgColumns = `tenant, tenant_slug, team_id, team_name, bot_user_id, bot_token, app_token, identity, state, reason, created_by, created_at, updated_at`

func scanOrg(row pgx.Row) (core.Org, error) {
	var o core.Org
	err := row.Scan(&o.Tenant, &o.TenantSlug, &o.TeamID, &o.TeamName, &o.BotUserID, &o.SealedBotToken, &o.SealedAppToken, &o.SealedIdentity,
		&o.State, &o.Reason, &o.CreatedBy, &o.CreatedAt, &o.UpdatedAt)
	return o, err
}

// constraint answers the name of the constraint that an error broke, or "".
func constraint(err error, code string) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == code {
		return pg.ConstraintName
	}
	return ""
}

// Put implements core.Orgs.
func (s *Store) Put(ctx context.Context, o core.Org) error {
	o.SealedAppToken = nullBytes(o.SealedAppToken)
	_, err := s.pool.Exec(ctx, `
INSERT INTO orgs (`+orgColumns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11, now(), now())
ON CONFLICT (tenant) DO UPDATE SET
  tenant_slug = EXCLUDED.tenant_slug, team_id = EXCLUDED.team_id, team_name = EXCLUDED.team_name, bot_user_id = EXCLUDED.bot_user_id,
  bot_token = EXCLUDED.bot_token, app_token = EXCLUDED.app_token, identity = EXCLUDED.identity,
  state = EXCLUDED.state, reason = EXCLUDED.reason, created_by = EXCLUDED.created_by, updated_at = now()`,
		o.Tenant, o.TenantSlug, o.TeamID, o.TeamName, o.BotUserID, o.SealedBotToken, o.SealedAppToken, o.SealedIdentity, o.State, o.Reason, o.CreatedBy)
	if constraint(err, "23505") == "orgs_team_id_key" {
		return core.ErrTeamTaken
	}
	if err != nil {
		return fmt.Errorf("put organization: %w", err)
	}
	return nil
}

// Get implements core.Orgs.
func (s *Store) Get(ctx context.Context, tenant string) (core.Org, error) {
	o, err := scanOrg(s.pool.QueryRow(ctx, `SELECT `+orgColumns+` FROM orgs WHERE tenant = $1`, tenant))
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Org{}, fmt.Errorf("organization %s: %w", tenant, core.ErrNotFound)
	}
	if err != nil {
		return core.Org{}, fmt.Errorf("get organization: %w", err)
	}
	return o, nil
}

// ByTeam implements core.Orgs.
func (s *Store) ByTeam(ctx context.Context, teamID string) (core.Org, error) {
	o, err := scanOrg(s.pool.QueryRow(ctx, `SELECT `+orgColumns+` FROM orgs WHERE team_id = $1`, teamID))
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Org{}, fmt.Errorf("workspace %s: %w", teamID, core.ErrNotFound)
	}
	if err != nil {
		return core.Org{}, fmt.Errorf("get organization by workspace: %w", err)
	}
	return o, nil
}

// SetStateIf implements core.Orgs: one UPDATE, keyed on the sealed
// tokens and identity, so that no write of a new connection can fall between a check
// and the change.
func (s *Store) SetStateIf(ctx context.Context, tenant string, sealedBot, sealedApp, sealedIdentity []byte, state, reason string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE orgs SET state = $2, reason = $3, updated_at = now()
		WHERE tenant = $1 AND bot_token = $4 AND app_token IS NOT DISTINCT FROM $5::bytea AND identity = $6`, tenant, state, reason, sealedBot, nullBytes(sealedApp), sealedIdentity)
	if err != nil {
		return fmt.Errorf("set state: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("organization %s with these tokens: %w", tenant, core.ErrNotFound)
	}
	return nil
}

// Delete implements core.Orgs. The links go with it (ON DELETE CASCADE).
func (s *Store) Delete(ctx context.Context, tenant string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM orgs WHERE tenant = $1`, tenant); err != nil {
		return fmt.Errorf("delete organization: %w", err)
	}
	return nil
}

// PutLink implements core.Orgs.
func (s *Store) PutLink(ctx context.Context, l core.LinkRecord) error {
	if l.State == "" {
		l.State = core.LinkPending
	}
	kinds := l.Kinds
	if kinds == nil {
		kinds = []string{}
	}
	// The permissions and the agent list are for the pair of a conversation
	// and a channel: a link that gets another channel or conversation id
	// starts with nobody (SPEC-0005 §3.1). The database ends them, in a
	// trigger of links (007_rights.sql), so that no code can forget it.
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO links (tenant, conversation, conversation_id, channel, channel_name, kinds, state, reason, created_by, created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9, COALESCE($10, now()))
ON CONFLICT (tenant, conversation) DO UPDATE SET
  conversation_id = EXCLUDED.conversation_id, channel = EXCLUDED.channel, channel_name = EXCLUDED.channel_name,
  kinds = EXCLUDED.kinds, state = EXCLUDED.state, reason = EXCLUDED.reason`,
			l.Tenant, l.Conversation, l.ConversationID, l.Channel, l.ChannelName, kinds, l.State, l.Reason, l.CreatedBy, nullTime(l.CreatedAt))
		return err
	})
	switch {
	case constraint(err, "23503") != "":
		return fmt.Errorf("organization %s: %w", l.Tenant, core.ErrNotFound)
	case constraint(err, "23505") == "links_tenant_channel_key":
		return core.ErrChannelTaken
	case err != nil:
		return fmt.Errorf("put link: %w", err)
	}
	return nil
}

// nullBytes makes an empty value NULL: an organization that Add to Slack
// installed has no app-level token.
func nullBytes(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return b
}

func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// SetLinkState implements core.Orgs.
func (s *Store) SetLinkState(ctx context.Context, tenant, conversation, state, reason string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE links SET state = $3, reason = $4 WHERE tenant = $1 AND conversation = $2`, tenant, conversation, state, reason)
	if err != nil {
		return fmt.Errorf("set link state: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("link %s: %w", conversation, core.ErrNotFound)
	}
	return nil
}

// DeleteLink implements core.Orgs.
func (s *Store) DeleteLink(ctx context.Context, tenant, conversation string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM links WHERE tenant = $1 AND conversation = $2`, tenant, conversation); err != nil {
		return fmt.Errorf("delete link: %w", err)
	}
	return nil
}

// Links implements core.Orgs.
func (s *Store) Links(ctx context.Context, tenant string) ([]core.LinkRecord, error) {
	rows, err := s.pool.Query(ctx, `
SELECT tenant, conversation, conversation_id, channel, channel_name, kinds, state, reason, created_by, created_at
FROM links WHERE tenant = $1 ORDER BY conversation`, tenant)
	if err != nil {
		return nil, fmt.Errorf("list links: %w", err)
	}
	defer rows.Close()
	var out []core.LinkRecord
	for rows.Next() {
		var l core.LinkRecord
		if err := rows.Scan(&l.Tenant, &l.Conversation, &l.ConversationID, &l.Channel, &l.ChannelName, &l.Kinds, &l.State, &l.Reason, &l.CreatedBy, &l.CreatedAt); err != nil {
			return nil, fmt.Errorf("list links: %w", err)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list links: %w", err)
	}
	return out, nil
}

// All implements core.Orgs.
func (s *Store) All(ctx context.Context) ([]core.Org, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+orgColumns+` FROM orgs ORDER BY tenant`)
	if err != nil {
		return nil, fmt.Errorf("list organizations: %w", err)
	}
	defer rows.Close()
	var out []core.Org
	for rows.Next() {
		o, err := scanOrg(rows)
		if err != nil {
			return nil, fmt.Errorf("list organizations: %w", err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list organizations: %w", err)
	}
	return out, nil
}

var _ core.Orgs = (*Store)(nil)
