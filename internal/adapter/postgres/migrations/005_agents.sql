-- The agents that a person can pick in /statefs ask
-- (docs/SPEC-0005-agents-in-slack.md §5). The worker, which reads the
-- conversation, replaces the list; the API, which opens the form, reads it.
-- A list belongs to a link that lets somebody talk: it goes with that
-- setting, so with the link and with another channel or conversation id.
CREATE TABLE link_agents (
  tenant        text NOT NULL,
  conversation  text NOT NULL,
  agents        jsonb NOT NULL,           -- [{"handle","session","last_active"}], the last active first
  PRIMARY KEY (tenant, conversation),
  FOREIGN KEY (tenant, conversation) REFERENCES link_talk ON DELETE CASCADE
);
