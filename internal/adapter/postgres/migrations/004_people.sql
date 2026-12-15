-- Talk to agents from Slack (docs/SPEC-0005-agents-in-slack.md): the Slack
-- users that are connected to statefs members, the Talk setting of each
-- link, and the connections that wait for the person.

-- One Slack user is one member, and one member is one Slack user of the
-- workspace.
CREATE TABLE people (
  tenant        text NOT NULL REFERENCES orgs ON DELETE CASCADE,
  team_id       text NOT NULL,
  slack_user    text NOT NULL,
  member        text NOT NULL,            -- the statefs username
  connected_at  timestamptz NOT NULL,
  PRIMARY KEY (tenant, team_id, slack_user),
  CONSTRAINT people_member_key UNIQUE (tenant, team_id, member)
);

-- A link with no row here lets nobody talk to agents. The row belongs to
-- the pair of a conversation and a channel: it goes when the link is
-- removed, or gets another channel or conversation id.
CREATE TABLE link_talk (
  tenant        text NOT NULL,
  conversation  text NOT NULL,
  mode          text NOT NULL CHECK (mode IN ('nobody', 'all', 'selected')),
  since         timestamptz NOT NULL,     -- when mode was last changed
  changed_by    text NOT NULL,
  changed_at    timestamptz NOT NULL,
  PRIMARY KEY (tenant, conversation),
  FOREIGN KEY (tenant, conversation) REFERENCES links ON DELETE CASCADE
);

-- The selected people of a link. member is NULL while the Slack user has
-- not connected; the first connection fills it, and it never changes then.
CREATE TABLE link_talk_people (
  tenant        text NOT NULL,
  conversation  text NOT NULL,
  slack_user    text NOT NULL,
  member        text,
  since         timestamptz NOT NULL,
  PRIMARY KEY (tenant, conversation, slack_user),
  FOREIGN KEY (tenant, conversation) REFERENCES link_talk ON DELETE CASCADE
);

-- A waiting connection lives 10 minutes. Only the hash of its code is
-- stored; reply_url is sealed.
CREATE TABLE connect_codes (
  code_hash     text PRIMARY KEY,         -- hex SHA-256 of the code
  tenant        text NOT NULL REFERENCES orgs ON DELETE CASCADE,
  team_id       text NOT NULL,
  slack_user    text NOT NULL,
  reply_url     bytea,                    -- sealed
  expires_at    timestamptz NOT NULL,
  CONSTRAINT connect_codes_user_key UNIQUE (tenant, team_id, slack_user)
);
CREATE INDEX connect_codes_expires_at ON connect_codes (expires_at);
