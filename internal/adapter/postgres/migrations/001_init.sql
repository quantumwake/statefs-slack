-- The gateway's schema (docs/SPEC-0002-hosted.md §6), with three columns
-- that the build added: orgs.reason, links.state and links.reason (see
-- SPEC-0002 §10).

CREATE TABLE orgs (
  tenant        text PRIMARY KEY,
  tenant_slug   text NOT NULL,
  team_id       text NOT NULL UNIQUE,   -- one workspace, one org
  team_name     text NOT NULL,
  bot_user_id   text NOT NULL,
  bot_token     bytea NOT NULL,         -- sealed
  app_token     bytea NOT NULL,         -- sealed
  identity      bytea NOT NULL,         -- sealed: slack-bridge's identity file
  state         text NOT NULL,
  reason        text NOT NULL DEFAULT '',
  created_by    text NOT NULL,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE links (
  tenant          text NOT NULL REFERENCES orgs ON DELETE CASCADE,
  conversation    text NOT NULL,
  conversation_id text NOT NULL,
  channel         text NOT NULL,
  channel_name    text NOT NULL,
  kinds           text[] NOT NULL DEFAULT '{}',
  state           text NOT NULL DEFAULT 'pending',
  reason          text NOT NULL DEFAULT '',
  created_by      text NOT NULL,
  created_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant, conversation),
  UNIQUE (tenant, channel)
);

-- Every change tells the worker which tenant changed (NOTIFY statefs_slack,
-- '<tenant>').
CREATE FUNCTION statefs_slack_notify() RETURNS trigger AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    PERFORM pg_notify('statefs_slack', OLD.tenant);
  ELSE
    PERFORM pg_notify('statefs_slack', NEW.tenant);
  END IF;
  RETURN NULL;
END
$$ LANGUAGE plpgsql;

CREATE TRIGGER orgs_notify  AFTER INSERT OR UPDATE OR DELETE ON orgs  FOR EACH ROW EXECUTE FUNCTION statefs_slack_notify();
CREATE TRIGGER links_notify AFTER INSERT OR UPDATE OR DELETE ON links FOR EACH ROW EXECUTE FUNCTION statefs_slack_notify();
