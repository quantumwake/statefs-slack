-- The Approve permission of a link (docs/SPEC-0006-approval-gates.md): who
-- may answer an agent's question with a button in Slack. The same shape and
-- the same life as Talk (004_people.sql), in tables of their own, so that a
-- version that does not know them still works.
CREATE TABLE link_approve (
  tenant        text NOT NULL,
  conversation  text NOT NULL,
  mode          text NOT NULL CHECK (mode IN ('nobody', 'all', 'selected')),
  since         timestamptz NOT NULL,     -- when mode was last changed
  changed_by    text NOT NULL,
  changed_at    timestamptz NOT NULL,
  PRIMARY KEY (tenant, conversation),
  FOREIGN KEY (tenant, conversation) REFERENCES links ON DELETE CASCADE
);

CREATE TABLE link_approve_people (
  tenant        text NOT NULL,
  conversation  text NOT NULL,
  slack_user    text NOT NULL,
  member        text,
  since         timestamptz NOT NULL,
  PRIMARY KEY (tenant, conversation, slack_user),
  FOREIGN KEY (tenant, conversation) REFERENCES link_approve ON DELETE CASCADE
);
