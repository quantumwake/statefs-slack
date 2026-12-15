-- The new permissions of a link (docs/SPEC-0007-instruct-and-choices.md):
-- Instruct now; Merge, Release and Delete later. One table for all of them,
-- with the name of the permission as a column, so that a new permission
-- needs no new table. The same shape and the same life as Approve
-- (006_approve.sql): the rows go with the link. link_talk and link_approve
-- stay as they are, and a version that does not know these tables still
-- works: it never reads or writes them.
CREATE TABLE link_rights (
  tenant        text NOT NULL,
  conversation  text NOT NULL,
  perm          text NOT NULL CHECK (perm IN ('instruct', 'merge', 'release', 'delete')),
  mode          text NOT NULL CHECK (mode IN ('nobody', 'all', 'selected')),
  since         timestamptz NOT NULL,     -- when mode was last changed
  changed_by    text NOT NULL,
  changed_at    timestamptz NOT NULL,
  PRIMARY KEY (tenant, conversation, perm),
  FOREIGN KEY (tenant, conversation) REFERENCES links ON DELETE CASCADE
);

CREATE TABLE link_rights_people (
  tenant        text NOT NULL,
  conversation  text NOT NULL,
  perm          text NOT NULL,
  slack_user    text NOT NULL,
  member        text,
  since         timestamptz NOT NULL,
  PRIMARY KEY (tenant, conversation, perm, slack_user),
  FOREIGN KEY (tenant, conversation, perm) REFERENCES link_rights ON DELETE CASCADE
);

-- The agents of a link (005_agents.sql) belong to the link, not to the Talk
-- setting: a link that gives only Instruct needs the list too. The rows go
-- with the link (CASCADE); PutLink deletes them when the link gets another
-- channel or conversation id. The old worker's INSERT ... SELECT FROM
-- link_talk still works: the row it writes is for a link that exists.
ALTER TABLE link_agents DROP CONSTRAINT link_agents_tenant_conversation_fkey;
ALTER TABLE link_agents ADD FOREIGN KEY (tenant, conversation) REFERENCES links ON DELETE CASCADE;

-- The permissions and the agent list are for the pair of a conversation and a
-- channel: a link that gets another channel or conversation id starts with
-- nobody. The database enforces it, so that code that does not know
-- link_rights (a rolling update, or a roll back to v0.3.0) cannot keep a
-- right for another channel. This trigger is the one place of the rule: the
-- code of PutLink does not repeat it. The people rows go with their
-- settings (CASCADE). A save of the same pair changes nothing here.
CREATE FUNCTION links_end_permissions() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  DELETE FROM link_talk WHERE tenant = OLD.tenant AND conversation = OLD.conversation;
  DELETE FROM link_approve WHERE tenant = OLD.tenant AND conversation = OLD.conversation;
  DELETE FROM link_rights WHERE tenant = OLD.tenant AND conversation = OLD.conversation;
  DELETE FROM link_agents WHERE tenant = OLD.tenant AND conversation = OLD.conversation;
  RETURN NULL;
END $$;

CREATE TRIGGER links_end_permissions AFTER UPDATE OF channel, conversation_id ON links
  FOR EACH ROW
  WHEN (OLD.channel IS DISTINCT FROM NEW.channel OR OLD.conversation_id IS DISTINCT FROM NEW.conversation_id)
  EXECUTE FUNCTION links_end_permissions();
