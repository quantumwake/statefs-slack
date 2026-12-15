-- The finish step of Add to Slack (docs/SPEC-0003-add-to-slack.md §3).
-- Slack's callback no longer changes the code for the bot token: it keeps
-- the code, sealed, in a pending install of the stage 'finish', whose key
-- is the hash of a one-time finish handle. Only the admin who started the
-- install finishes it, with their own token.

-- allow: waits for Slack's Allow (the key is the hash of the state).
-- finish: waits for the admin's finish call (the key is the hash of the
-- finish handle), and holds the code.
ALTER TABLE installs ADD COLUMN stage text NOT NULL DEFAULT 'allow' CHECK (stage IN ('allow', 'finish'));
ALTER TABLE installs ADD COLUMN code bytea;   -- sealed (tenant, field oauth_code); the finish stage only
