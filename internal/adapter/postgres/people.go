package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// Talk to agents (docs/SPEC-0005-agents-in-slack.md). Store implements
// core.People next to core.Orgs.

// lockPeople takes the row of an organization for the transaction. Every
// change of a connection or of a selection takes it, so that a selection
// is never stored against a connection that changes at the same time.
func lockPeople(ctx context.Context, tx pgx.Tx, tenant string) error {
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM orgs WHERE tenant = $1 FOR NO KEY UPDATE`, tenant).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("organization %s: %w", tenant, core.ErrNotFound)
	}
	return err
}

// PutPerson implements core.People.
func (s *Store) PutPerson(ctx context.Context, p core.Person) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockPeople(ctx, tx, p.Tenant); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO people (tenant, team_id, slack_user, member, connected_at) VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (tenant, team_id, slack_user) DO UPDATE SET member = EXCLUDED.member, connected_at = EXCLUDED.connected_at`,
			p.Tenant, p.Team, p.SlackUser, p.Member, p.ConnectedAt); err != nil {
			return err
		}
		done := map[string]bool{}
		for _, t := range permTables {
			if done[t.name] {
				continue // link_rights holds several permissions
			}
			done[t.name] = true
			if _, err := tx.Exec(ctx, `UPDATE `+t.name+`_people SET member = $3 WHERE tenant = $1 AND slack_user = $2 AND member IS NULL`, p.Tenant, p.SlackUser, p.Member); err != nil {
				return err
			}
		}
		return nil
	})
	switch {
	case constraint(err, "23505") == "people_member_key":
		return core.ErrPersonTaken
	case err != nil:
		return fmt.Errorf("put person: %w", err)
	}
	return nil
}

const personColumns = `tenant, team_id, slack_user, member, connected_at`

func scanPerson(row pgx.Row) (core.Person, error) {
	var p core.Person
	err := row.Scan(&p.Tenant, &p.Team, &p.SlackUser, &p.Member, &p.ConnectedAt)
	return p, err
}

// Person implements core.People.
func (s *Store) Person(ctx context.Context, tenant, team, slackUser string) (core.Person, error) {
	p, err := scanPerson(s.pool.QueryRow(ctx, `SELECT `+personColumns+` FROM people WHERE tenant = $1 AND team_id = $2 AND slack_user = $3`, tenant, team, slackUser))
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Person{}, fmt.Errorf("person: %w", core.ErrNotFound)
	}
	if err != nil {
		return core.Person{}, fmt.Errorf("get person: %w", err)
	}
	return p, nil
}

// PeopleOf implements core.People.
func (s *Store) PeopleOf(ctx context.Context, tenant, team string) ([]core.Person, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+personColumns+` FROM people WHERE tenant = $1 AND team_id = $2 ORDER BY slack_user COLLATE "C"`, tenant, team)
	if err != nil {
		return nil, fmt.Errorf("list people: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (core.Person, error) { return scanPerson(r) })
	if err != nil {
		return nil, fmt.Errorf("list people: %w", err)
	}
	return out, nil
}

// DeletePerson implements core.People.
func (s *Store) DeletePerson(ctx context.Context, tenant, team, slackUser, member string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM people WHERE tenant = $1 AND team_id = $2 AND slack_user = $3 AND ($4 = '' OR member = $4)`, tenant, team, slackUser, member); err != nil {
		return fmt.Errorf("delete person: %w", err)
	}
	return nil
}

// permTable is where the setting of one permission is stored; its selected
// people are in the table with _people after the name. Talk and Approve have
// a table each. The newer permissions share link_rights, with the name of the
// permission in the column perm (key).
type permTable struct {
	name string
	// key is the value of the column perm, or "" for a table of one
	// permission.
	key string
}

// on is the condition on the column perm of a table (alias is its name or
// "" ), or "". key is never from a request: permTable gives only the values
// of permTables.
func (t permTable) on(alias string) string {
	if t.key == "" {
		return ""
	}
	return " AND " + alias + "perm = '" + t.key + "'"
}

// insertKey is the column and the value of perm in an INSERT, or "".
func (t permTable) insertKey() (column, value string) {
	if t.key == "" {
		return "", ""
	}
	return ", perm", ", '" + t.key + "'"
}

// permTables names the table of each permission.
var permTables = map[string]permTable{
	core.PermTalk:     {name: "link_talk"},
	core.PermApprove:  {name: "link_approve"},
	core.PermInstruct: {name: "link_rights", key: core.PermInstruct},
	core.PermMerge:    {name: "link_rights", key: core.PermMerge},
	core.PermRelease:  {name: "link_rights", key: core.PermRelease},
	core.PermDelete:   {name: "link_rights", key: core.PermDelete},
}

func permTableOf(perm string) (permTable, error) {
	t, ok := permTables[perm]
	if !ok {
		return permTable{}, fmt.Errorf("%w: no permission %q", core.ErrBadInput, perm)
	}
	return t, nil
}

// querier is a pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// permission reads the setting of one permission of a link. One statement
// reads all of it, so a change never shows half.
func permission(ctx context.Context, q querier, tenant, conversation, perm string) (core.TalkSettings, error) {
	t, err := permTableOf(perm)
	if err != nil {
		return core.TalkSettings{}, err
	}
	rows, err := q.Query(ctx, `
SELECT COALESCE(t.mode, 'nobody'), t.since, COALESCE(t.changed_by, ''), t.changed_at, p.slack_user, p.member, p.since
FROM links l
LEFT JOIN `+t.name+` t ON t.tenant = l.tenant AND t.conversation = l.conversation`+t.on("t.")+`
LEFT JOIN `+t.name+`_people p ON p.tenant = l.tenant AND p.conversation = l.conversation`+t.on("p.")+`
WHERE l.tenant = $1 AND l.conversation = $2 ORDER BY p.slack_user COLLATE "C"`, tenant, conversation)
	if err != nil {
		return core.TalkSettings{}, err
	}
	defer rows.Close()
	var s core.TalkSettings
	found := false
	for rows.Next() {
		var since, changed, personSince *time.Time
		var user, member *string
		if err := rows.Scan(&s.Mode, &since, &s.ChangedBy, &changed, &user, &member, &personSince); err != nil {
			return core.TalkSettings{}, err
		}
		found = true
		if since != nil {
			s.Since, s.ChangedAt = *since, *changed
		}
		if user == nil {
			continue
		}
		p := core.TalkPerson{SlackUser: *user, Since: *personSince}
		if member != nil {
			p.Member = *member
		}
		s.People = append(s.People, p)
	}
	if err := rows.Err(); err != nil {
		return core.TalkSettings{}, err
	}
	if !found {
		return core.TalkSettings{}, fmt.Errorf("link %s: %w", conversation, core.ErrNotFound)
	}
	return s, nil
}

// Permission implements core.People.
func (s *Store) Permission(ctx context.Context, tenant, conversation, perm string) (core.TalkSettings, error) {
	t, err := permission(ctx, s.pool, tenant, conversation, perm)
	if err != nil {
		return core.TalkSettings{}, fmt.Errorf("read a permission: %w", err)
	}
	return t, nil
}

// SetPermissions implements core.People.
func (s *Store) SetPermissions(ctx context.Context, tenant, team, conversation string, next map[string]core.TalkSettings) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockPeople(ctx, tx, tenant); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT slack_user, member FROM people WHERE tenant = $1 AND team_id = $2`, tenant, team)
		if err != nil {
			return err
		}
		connected := map[string]string{}
		var user, member string
		if _, err := pgx.ForEachRow(rows, []any{&user, &member}, func() error { connected[user] = member; return nil }); err != nil {
			return err
		}
		for perm, s := range next {
			if err := setPermission(ctx, tx, tenant, conversation, perm, s, connected); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("set the permissions: %w", err)
	}
	return nil
}

func setPermission(ctx context.Context, tx pgx.Tx, tenant, conversation, perm string, next core.TalkSettings, connected map[string]string) error {
	old, err := permission(ctx, tx, tenant, conversation, perm)
	if err != nil {
		return err
	}
	if next, err = core.MergeTalk(old, next, connected); err != nil {
		return err
	}
	t := permTables[perm]
	column, value := t.insertKey()
	if _, err := tx.Exec(ctx, `
INSERT INTO `+t.name+` (tenant, conversation`+column+`, mode, since, changed_by, changed_at) VALUES ($1,$2`+value+`,$3,$4,$5,$6)
ON CONFLICT (tenant, conversation`+column+`) DO UPDATE SET mode = EXCLUDED.mode, since = EXCLUDED.since, changed_by = EXCLUDED.changed_by, changed_at = EXCLUDED.changed_at`,
		tenant, conversation, next.Mode, next.Since, next.ChangedBy, next.ChangedAt); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM `+t.name+`_people WHERE tenant = $1 AND conversation = $2`+t.on(""), tenant, conversation); err != nil {
		return err
	}
	for _, p := range next.People {
		var member *string
		if p.Member != "" {
			member = &p.Member
		}
		if _, err := tx.Exec(ctx, `INSERT INTO `+t.name+`_people (tenant, conversation`+column+`, slack_user, member, since) VALUES ($1,$2`+value+`,$3,$4,$5)`, tenant, conversation, p.SlackUser, member, p.Since); err != nil {
			return err
		}
	}
	return nil
}

// PutAgents implements core.People. The list is written only when it
// changed.
func (s *Store) PutAgents(ctx context.Context, tenant, conversation string, agents []core.Agent) error {
	b, err := json.Marshal(append([]core.Agent{}, agents...)) // never null
	if err != nil {
		return fmt.Errorf("put agents: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `
INSERT INTO link_agents (tenant, conversation, agents) SELECT tenant, conversation, $3 FROM links WHERE tenant = $1 AND conversation = $2
ON CONFLICT (tenant, conversation) DO UPDATE SET agents = EXCLUDED.agents WHERE link_agents.agents <> EXCLUDED.agents`, tenant, conversation, b); err != nil {
		return fmt.Errorf("put agents: %w", err)
	}
	return nil
}

// AgentsOf implements core.People.
func (s *Store) AgentsOf(ctx context.Context, tenant, conversation string) ([]core.Agent, error) {
	var b []byte
	err := s.pool.QueryRow(ctx, `SELECT agents FROM link_agents WHERE tenant = $1 AND conversation = $2`, tenant, conversation).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	var out []core.Agent
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err != nil {
		return nil, fmt.Errorf("read agents: %w", err)
	}
	return out, nil
}

// SaveCode implements core.People.
func (s *Store) SaveCode(ctx context.Context, c core.ConnectCode) error {
	_, err := s.pool.Exec(ctx, `
INSERT INTO connect_codes (code_hash, tenant, team_id, slack_user, reply_url, expires_at) VALUES ($1,$2,$3,$4,$5,$6)
ON CONFLICT (tenant, team_id, slack_user) DO UPDATE SET code_hash = EXCLUDED.code_hash, reply_url = EXCLUDED.reply_url, expires_at = EXCLUDED.expires_at`,
		c.CodeHash, c.Tenant, c.Team, c.SlackUser, nullBytes(c.SealedReply), c.ExpiresAt)
	if constraint(err, "23503") != "" {
		return fmt.Errorf("organization %s: %w", c.Tenant, core.ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("save connect code: %w", err)
	}
	return nil
}

const codeColumns = `code_hash, tenant, team_id, slack_user, reply_url, expires_at`

// code reads the one row of a query of connect_codes.
func (s *Store) code(ctx context.Context, sql, hash string) (core.ConnectCode, error) {
	var c core.ConnectCode
	err := s.pool.QueryRow(ctx, sql, hash).Scan(&c.CodeHash, &c.Tenant, &c.Team, &c.SlackUser, &c.SealedReply, &c.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.ConnectCode{}, fmt.Errorf("connect code: %w", core.ErrNotFound)
	}
	if err != nil {
		return core.ConnectCode{}, fmt.Errorf("read connect code: %w", err)
	}
	return c, nil
}

// Code implements core.People.
func (s *Store) Code(ctx context.Context, hash string) (core.ConnectCode, error) {
	return s.code(ctx, `SELECT `+codeColumns+` FROM connect_codes WHERE code_hash = $1`, hash)
}

// TakeCode implements core.People: one DELETE ... RETURNING, so two clicks
// on one link cannot both win.
func (s *Store) TakeCode(ctx context.Context, hash string) (core.ConnectCode, error) {
	return s.code(ctx, `DELETE FROM connect_codes WHERE code_hash = $1 RETURNING `+codeColumns, hash)
}

// PruneCodes implements core.People.
func (s *Store) PruneCodes(ctx context.Context, now time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM connect_codes WHERE expires_at < $1`, now)
	if err != nil {
		return 0, fmt.Errorf("prune connect codes: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

var _ core.People = (*Store)(nil)
