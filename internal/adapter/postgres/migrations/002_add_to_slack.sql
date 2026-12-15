-- Add to Slack (docs/SPEC-0003-add-to-slack.md): pending installs, the
-- inbox of Slack events, and organizations with no app-level token.

-- An organization that Add to Slack installed holds a bot token and no
-- app-level token (its events come over HTTPS, not Socket Mode).
ALTER TABLE orgs ALTER COLUMN app_token DROP NOT NULL;

-- A pending install lives 10 minutes. Only the hash of the state is stored,
-- so a reader of this table cannot finish an install. enroll_url is sealed.
CREATE TABLE installs (
  state_hash   text PRIMARY KEY,         -- hex SHA-256 of the state
  tenant       text NOT NULL,
  tenant_slug  text NOT NULL,
  enroll_url   bytea NOT NULL,           -- sealed
  username     text NOT NULL DEFAULT '',
  created_by   text NOT NULL,            -- the admin who started it
  expires_at   timestamptz NOT NULL
);
CREATE INDEX installs_expires_at ON installs (expires_at);

-- Slack's events wait here until the worker has handled them. A row goes
-- with its organization, is deleted when handled, and is dropped after 24
-- hours.
CREATE TABLE inbox (
  id           bigserial PRIMARY KEY,
  event_id     text NOT NULL UNIQUE,     -- Slack's event_id: a repeat does nothing
  tenant       text NOT NULL REFERENCES orgs ON DELETE CASCADE,
  team_id      text NOT NULL,
  event        bytea NOT NULL,           -- the body of Slack's event_callback
  received_at  timestamptz NOT NULL
);
CREATE INDEX inbox_tenant_id ON inbox (tenant, id);
CREATE INDEX inbox_received_at ON inbox (received_at);

-- The worker hears of a new row (NOTIFY statefs_slack_inbox, '<tenant>').
CREATE FUNCTION statefs_slack_inbox_notify() RETURNS trigger AS $$
BEGIN
  PERFORM pg_notify('statefs_slack_inbox', NEW.tenant);
  RETURN NULL;
END
$$ LANGUAGE plpgsql;

CREATE TRIGGER inbox_notify AFTER INSERT ON inbox FOR EACH ROW EXECUTE FUNCTION statefs_slack_inbox_notify();
