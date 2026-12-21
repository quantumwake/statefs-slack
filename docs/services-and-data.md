# Services and data

This page shows each part of the hosted Slack gateway, what data each part keeps, and what data goes between the parts. It is the service view. For the code view, see [architecture.md](architecture.md). For the install flow, see [add-to-slack-overview.md](add-to-slack-overview.md).

## In short

- The **API** talks to people and to Slack. It writes to Postgres. It does not copy messages. It answers the `/statefs` command and opens the forms of Slack, because Slack waits only 3 seconds. It never reads a statefs conversation.
- The **worker** copies messages. For each connected organization it runs one bridge. For each linked channel, the bridge keeps the statefs conversation and the Slack channel in sync, in both directions. It also decides who a Slack message is for (an agent or nobody), and it carries the questions and the clicks of the buttons.
- **Postgres** is the only path from the API to the worker. The API writes a row. A trigger sends a `NOTIFY`. The worker reads the row. The worker also writes one table back for the API: the list of agents (`link_agents`).
- The bridge keeps its own memory (which post is which Slack message, and how far it has read) in **statefs**, in a journal namespace. It does not keep this in Postgres.

## The services

```mermaid
flowchart LR
  subgraph people["People"]
    ADM["admin<br/>browser, in home"]
    SU["Slack users"]
  end
  subgraph slack["Slack"]
    SAPI["Slack Web API<br/>slack.com/api"]
    SEV["Slack Events, commands,<br/>buttons and forms<br/>(send to us)"]
  end
  subgraph gw["statefs Slack gateway (namespace statefs)"]
    API["gateway API<br/>2 copies"]
    WRK["gateway worker<br/>1 copy"]
    PG[("Postgres<br/>orgs, links, installs, inbox,<br/>people, connect codes,<br/>permissions, agent lists")]
    SEC["Kubernetes Secrets<br/>seal key, DB password,<br/>Slack app secrets"]
  end
  subgraph sf["statefs"]
    DIR["directory<br/>directory.statefs.io"]
    MEM["member nodes<br/>(the namespaces)"]
  end

  ADM -- "1 HTTPS + admin token<br/>plugin description, state,<br/>install, links, people,<br/>permissions" --> API
  SU -- "1 HTTPS + acting token<br/>connect page (home)" --> API
  API -- "2 HTTPS + admin or person token<br/>who is this? members,<br/>enroll, revoke" --> DIR
  API -- "3 HTTPS + bot token<br/>OAuth code, channel list,<br/>user list, open a form,<br/>reply to a command" --> SAPI
  SEV -- "4 HTTPS, signed<br/>new and deleted messages,<br/>uninstall, /statefs command,<br/>button and form" --> API
  API -- "5 SQL<br/>write rows" --> PG
  PG -- "6 NOTIFY<br/>tenant id" --> WRK
  WRK -- "7 SQL<br/>read orgs, links, inbox;<br/>write link state" --> PG
  WRK -- "8 HTTPS + slack-bridge token<br/>sign in, tickets, route,<br/>member list" --> DIR
  WRK -- "9 HTTPS + ticket<br/>read, tail, append posts;<br/>journal rows" --> MEM
  WRK -- "10 HTTPS + bot token<br/>post and update messages,<br/>private notes, read history,<br/>user names" --> SAPI
  SAPI -- "messages" --> SU
  SU -- "messages" --> SEV
  SEC --> API
  SEC --> WRK
```

Each number is a row in the next table. A person who connects Slack to statefs opens a page in home; home calls the API (row 1). An organization with its own Slack app has no Slack-to-API arrow (row 4): see the end of the table.

## Each connection

| # | From → to | How | Who it is | What goes | When |
|---|---|---|---|---|---|
| 1 | home → API | HTTPS, JSON. CORS: home's origin only. | The acting token (15 min), from home. Admin routes need an admin with `manage`. The two connect routes need only a person of the organization. | **Admin:** `GET /v1/plugin` (the description, no token). `GET /v1/slack` (the state and the links). `POST /v1/slack/install`, `/install/finish`. `POST`/`DELETE /v1/slack/links`. `DELETE /v1/slack`. **People (admin):** `GET /v1/slack/people`, `DELETE /v1/slack/people/{slack_user}`, `GET /v1/slack/links/{conversation}/users?q=` (search the people of the linked channel), `GET /v1/slack/users?q=` (the same, for all linked channels). `GET`/`PUT /v1/slack/links/{conversation}/permissions` (Talk, Approve and Instruct). **Connect (any person):** `POST /v1/slack/people/lookup` (show who the code connects), `POST /v1/slack/people` (connect). Both take the code in the body. | Only when someone opens or uses Plugins → Slack, or the connect page. The people routes exist only when the gateway has the Slack app values (Add to Slack on). |
| 2 | API → directory | HTTPS, JSON. | The same token. | `GET /api/v1/tenant/members`: is this an admin with `manage`, and which members exist (the answer is kept 30 s). For a connect call: is this token a live member of kind `person`? `POST /auth/enroll`: register slack-bridge's public key. Revoke the old key on Reconnect. | Each admin or connect call. |
| 3 | API → Slack | HTTPS, form or JSON. | The app's client id and secret, then the new bot token. | `oauth.v2.access` (the code for the bot token). `auth.test`, `bots.info`. `users.conversations` (the channel picker: only the channels that the bot is in). `conversations.info` (the channel of a new link). `auth.revoke` when an install is refused. `users.info` (is this a person of the workspace?). `conversations.members` (the search of people: only the linked channel; kept 1 min), and `users.info` for their names (at most 80 in a minute; kept 12 h). `views.open` (the form of `/statefs ask`). `chat.postMessage` (one short note in the channel after a save that changes who has a permission). `POST` to the `response_url` of a command (the note after a connect). | During an install, when an admin picks a channel or a person, and when someone types `/statefs`. |
| 4 | Slack → API | HTTPS `POST`, signed. Slack's signature (HMAC v0 with the signing secret) and a timestamp less than 5 min from now. | Slack. | `POST /slack/events` (JSON): `message` events in the public and private channels that the bot is in, `app_uninstalled`, `tokens_revoked`, the `url_verification` check. `POST /slack/commands` (form): the `/statefs` command. `POST /slack/interactions` (form): a click on Approve or Refuse, and the form of `/statefs ask`. | Each Slack message in a channel the bot is in; each command, click or form. The API answers in less than 3 s. |
| 5 | API → Postgres | SQL. | The DB password, from a Secret. | An org row (sealed tokens and the sealed identity file). A link row. An install row (10 min). One inbox row for each Slack event (key: Slack's `event_id`, so a repeat does nothing). A `people` row when a person connects. A `connect_codes` row for each `/statefs connect`. The `link_talk`, `link_approve` and `link_rights` rows (and their people) when an admin saves permissions. One inbox row for each sent question (`ask:<form id>`) and each click (`decide:<hash>`). Reads `link_agents`. | After each step of 1 and 4. |
| 6 | Postgres → worker | `LISTEN`/`NOTIFY`. | | Channel `statefs_slack`: the tenant id of an org or link that changed. Channel `statefs_slack_inbox`: the tenant id of a new inbox row. Never the data itself. | At once, after each write. |
| 7 | worker → Postgres | SQL. | The DB password. | Reads orgs and links (all of them again every 30 s, in case a `NOTIFY` was lost). Reads and deletes inbox rows. Writes each link's state (`running`, `refused` + reason) and the org's state (`paused` + reason). Reads `people`, `link_talk`, `link_approve` and `link_rights`. Deletes `people` rows of members who left (every 5 min). Writes `link_agents` (every 20 s, for the links where Talk or Instruct names somebody). | Always. |
| 8 | worker → directory | HTTPS, JSON. | slack-bridge's own key: one member per org (`slack-bridge-<org>`), never an admin token. | `POST /auth/token` (sign in with the key). `/auth/ticket` (a ticket for each conversation: read and write). `/api/v1/cluster/route/<ns>` (which member node holds it). Name lookup for a conversation. `GET /api/v1/tenant/members` with the seat's own token: the list of members, to check that a Slack user's account is still in the organization (read at most every 5 min; the last good list counts for 20 min). | At start, then when a token or ticket ends; the member list when a message or click needs it. |
| 9 | worker → member node | HTTPS, JSON and a live stream. | The ticket for that namespace. | `GET /api/v1/state/<ns>/events?from=<n>` (the live tail: a new post rings the doorbell). Scan from a position (pages of 500). Append posts (messages, questions, answers to approvals). The same calls on the journal namespace. Scan the last 24 h of a conversation to list its agents. | Always, for each running link. |
| 10 | worker → Slack | HTTPS, JSON. | The org's bot token (unsealed in the worker's memory only). | `chat.postMessage` (each post that goes out, and each question of `/statefs ask`). `chat.update` (a decided question loses its buttons). `chat.postEphemeral` (a private note to one person: why a message or click did not count). `conversations.join` (Add to Slack: the bot joins the channel of a new link). `conversations.history`, `conversations.replies` (catch-up). `conversations.info` (is the channel still public?). `users.info` (the author's name). | Always, for each running link. |

An org that uses its **own Slack app** (the advanced way) has no row 4. The worker opens a Socket Mode WebSocket to Slack (`apps.connections.open`) with the org's app token, and Slack messages, commands, forms and clicks come to the worker on it (`internal/adapter/slack/listener.go`, `desk.go`). Everything else is the same, with these differences:

- **The answer is in the ack.** The worker does the command in less than 2.5 s and puts the private answer, or the errors of the form, in the ack of the envelope. It needs home's address (`--home-url`) for the link of `/statefs connect`.
- **Questions and clicks still go through the inbox.** The worker writes the row and reads it, so a restart does not lose it.
- **The admin must add the command.** An app with no `/statefs` command has the mirror only: nobody can connect there, and questions show no buttons. The worker sees the command by the scope `commands` of the bot token (`Client.Commands`).
- **The HTTPS routes refuse such an org.** The gateway checks every signed command, click and form against **one** signing secret, the secret of the statefs Slack app. A question or a click from that app for a workspace with its own app is refused (`internal/core/desk.go`, `otherApp`).

## Where the data is

| Where | What | Kept for | Secret? |
|---|---|---|---|
| Postgres `orgs` | One row per org: tenant, Slack team id and name, bot user id, the bot token, the app token (own app only), slack-bridge's identity file, state and reason. | Until Disconnect or uninstall. | Tokens and the identity file are sealed (AES-256-GCM). The key is in a Secret, never in the database. |
| Postgres `links` | One row per linked channel: the statefs conversation (name and id), the Slack channel (id and name), the kinds that go out, state and reason. | Until the link is removed. | No. |
| Postgres `installs` | One row per started install: the hash of the `state`, the tenant, the admin, the sealed code (finish step). | 10 min at the Allow step, 5 min at the finish step. Used once. | The code is sealed. |
| Postgres `inbox` | One row per Slack event: `event_id`, tenant, team, the event body. The same table holds the rows of a sent question (`ask:…`) and of a click (`decide:…`), as JSON with a `type`. | Until the worker carried it in (then deleted), at most 24 h. A question or click stays until it is done; after 10 min the worker refuses it and tells the person. | It holds message text. |
| Postgres `people` | One row per connected Slack user: tenant, workspace, Slack user, the statefs member, when it was connected. One Slack user has one member, and one member has one Slack user. | Until the person types `/statefs disconnect`, an admin removes it, the worker finds that the member left the organization (check every 5 min), or the org is disconnected. | No. |
| Postgres `connect_codes` | One row for each waiting `/statefs connect`: the hash of the code, the Slack user, the sealed `response_url` of the command. One row for each Slack user (a new command replaces it). | 10 min. Used once (the row is deleted when the person confirms). Expired rows are deleted when someone types `/statefs connect`. | The code is stored as a hash. The `response_url` is sealed. |
| Postgres `link_talk`, `link_talk_people` | The **Talk** permission of a link: `nobody`, `all` or `selected`, who and when it changed, and the selected Slack users (with their member, once known). A link with no row has nobody. | While the link has the same conversation id and Slack channel. It goes when the link is removed, or when the link gets another channel or conversation id (a trigger of `links`, `007_rights.sql`: the database ends the Talk, Approve and Instruct settings and the agent list, so that older code cannot keep them). | No. |
| Postgres `link_approve`, `link_approve_people` | The **Approve** permission of a link. Same shape and same life as Talk, in tables of their own. | Same as Talk. | No. |
| Postgres `link_rights`, `link_rights_people` | The newer permissions of a link, in one pair of tables, with the name of the permission in the column `perm`: `instruct`, `merge`, `release` and `delete` (the last three are the sub-permissions of Instruct, SPEC-0007 step 2a). Same shape and same life as Approve. A version of the gateway that does not know these tables still works: it never touches them. | Same as Talk. | No. |
| Postgres `link_agents` | For each link where Talk or Instruct names somebody: the agents that posted in the conversation in the last 24 h (handle, session id, last active). At most 100 are shown in the form. The worker writes it; the API reads it. | Replaced every 20 s while the link is running. It belongs to the link (migration 007): it goes when the link is removed or gets another channel or conversation id, not when a permission goes. | No. |
| statefs: the linked conversation | The posts, both ways. A Slack message becomes a post (below). | The namespace's own rules. | |
| statefs: the journal `statefs-slack/<team>/journal` | The bridge's memory. `pair` rows: this post is that Slack message (with the session id of the agent it was for, when it was addressed). `decision` rows: this question has an answer. `out` rows: how far the out loop has read. `in` rows: the last Slack message carried in. `floor`/`hidden` rows: the channel was private for a time, so those messages stay out. | Loaded at start (at most 500,000 rows). slack-bridge owns this namespace. | No. |
| Kubernetes Secrets | The seal key (`sealing.existingSecret` in the chart). `statefs-slack-postgres` (the DB password). `statefs-slack-app` (the app's client secret and signing secret). | | Yes. |
| Memory only | The admin cache (30 s). Rate limits. The queue of Slack messages per link. The unsealed tokens of each running org. In the API: the list of workspace users (10 min). In the worker: the list of members (5 min), the agents of each conversation, and how far each question or click got. | Until the process stops. | |

## Inside the worker

```mermaid
flowchart TB
  SUP["Supervisor<br/>reads orgs and links;<br/>wakes on NOTIFY, and every 30 s"]
  subgraph org["one Runner per connected org"]
    CHK["link check<br/>at start and every 5 min:<br/>is the bot in the channel?<br/>may slack-bridge read and write?"]
    subgraph link["for each running link"]
      OUT["out loop<br/>statefs → Slack"]
      IN["in loop<br/>Slack → statefs"]
      CU["catch-up loop<br/>at start and every 5 min"]
    end
    LIS["listener<br/>inbox rows (Add to Slack)<br/>or Socket Mode (own app)"]
    CH["two chores<br/>every 5 min: end connections<br/>of people who left;<br/>every 20 s: write the agent list"]
  end
  SUP -- "start, change or stop" --> org
  CHK -- "running / refused + reason" --> SUP
  SUP -- "link state" --> PGW[("Postgres")]
  LIS -- "a message for this channel" --> IN
  LIS -- "a question or a click<br/>(inbox rows only)" --> IN
  CH -- "people, link_agents" --> PGW
```

- The **Supervisor** starts a Runner for each org whose state allows it. When an org or its links change, it rebuilds that org's Runner. Other orgs keep running. A panic in one org stops only that org.
- The **link check** runs before a link starts, and again every 5 min. A link runs only when the bot is in its Slack channel, the channel is not shared with another workspace, and slack-bridge has a ticket to read and write its conversation. Otherwise the link is `refused`, with a reason that home shows.
- Each running link has **three loops**. They are below.
- The **inbox listener** (Add to Slack) also carries the rows of `/statefs ask` and of button clicks. It keeps such a row, and tries again every 3 s, until the work is done or 10 min have passed. A Slack message that fails comes back from catch-up. A question or click does not, so its row stays.
- The **in loop** decides who a message is for (the Addresser, `internal/core/address.go`). It reads the connected people, the Talk, Approve and Instruct settings of the link, the member list (with the gateway's own seat) and the agents of the conversation. This runs for every org, also one with its own app.
- Two **chores** run next to the Runner of each org: the check that each connected person is still a member (every 5 min), and the agent list for the form (every 20 s).

## The flows

### A post goes out: statefs → Slack (the out loop)

```mermaid
sequenceDiagram
  participant M as member node
  participant W as worker (out loop)
  participant J as journal
  participant S as Slack
  W->>M: tail events?from=cursor (waits up to 30 s)
  M-->>W: a new post (the doorbell)
  W->>M: scan from the cursor
  M-->>W: posts
  W->>W: keep only the kinds that go out; skip posts from Slack; check for secrets
  W->>S: chat.postMessage (username = the post's author, text escaped)
  S-->>W: ts of the new Slack message
  W->>J: pair row (event id ↔ channel, ts); out row (new cursor)
```

- **The Slack author** is the statefs author, as parley shows it (`participant (identity#session)`). It is not "slack-bridge".
- **What does not go out:** posts that came from Slack (no loop back), kinds that the link does not carry, and posts that look like secrets (tokens, keys, enrollment links).
- **A reply in statefs** goes to the Slack thread of its parent, when the parent's pair is in the journal.
- **An approval question** (a `post.ask_…`, or a `post.question` with the tag `approve`, and a session id) gets Approve and Refuse buttons, on an org that uses the statefs Slack app. A question for a merge, a release or a delete shows its `content.action`, and has no Approve without one ([SPEC-0010](SPEC-0010-the-action-of-an-approval.md)). See the approval flow below.

### A message comes in: Slack → statefs (the in loop)

```mermaid
sequenceDiagram
  participant S as Slack
  participant A as gateway API
  participant P as Postgres inbox
  participant W as worker (in loop)
  participant M as member node
  participant J as journal
  S->>A: POST /slack/events (signed)
  A->>A: check the signature and the time
  A->>P: insert the row (event_id unique)
  A-->>S: 200, in less than 3 s
  P-->>W: NOTIFY statefs_slack_inbox (tenant)
  W->>P: read the org's rows, in order
  W->>S: users.info (the author's name)
  W->>M: append a post.comment
  W->>J: pair row; in row
  W->>P: delete the row
```

The post that a Slack message makes:

| Field | Value |
|---|---|
| `kind` | `post.comment` (a deleted message makes a `post.status` that withdraws the first post) |
| `participant` | `slack:<Slack name>` (or `slack:<user id>` when there is no name) |
| `identity` | `slack:<Slack user id>` |
| `source`, `tags` | the bridge; tags `bridge`, `slack`, `external` |
| `content.text` | the message text |
| `content.slack` | channel, ts, team, and `in_reply_to` (the parent's event id) for a reply in a thread |
| not set | `to`, `cc`, `reply_to`, `thread` |

`cc` and `thread` stay empty. `to` and `reply_to` stay empty too, **unless the message is addressed to an agent** (next section). Then the post also has `to` (the agent's session id) and `reply_to`, and `content.slack` gets `member` (the statefs account of the writer), `address` (`thread`, `name`, `button` or `picker`) and, on every addressed message, `right` (`talk` or `instruct`: the widest right that the writer had when the worker read the permissions, in the same read as the address). A button answer has a `decision` and never a `right`. The gateway's check (`CheckBridgePost`) refuses a `right` without `member`, any other value, a `right` on a post that is not addressed, and a `right` on a decision. A message that is not addressed wakes nobody. Only plain messages, thread broadcasts and file shares come in, plus deletes. An edit in Slack does not change the post. Each Slack user may send a limited number of messages per minute (default 20); a message over the limit is dropped for good (catch-up does not bring it back).

### Catch-up (the catch-up loop)

At start, and every 5 min, the bridge reads the Slack channel's history (`conversations.history`, and `conversations.replies` for threads) after the last message it carried in. It carries in what it missed: for example, an event that came while the worker restarted. The `pair` rows stop a message from coming in twice.

### An admin adds a link

1. home → API: `POST /v1/slack/links` (conversation, channel). Before this, home gives slack-bridge a read and write grant on the conversation.
2. The API checks the admin and writes a `links` row with state `pending`.
3. The trigger sends `NOTIFY statefs_slack`. The Supervisor rebuilds the org's Runner. The link check runs: with Add to Slack, the bot first joins the channel (`conversations.join`).
4. The worker writes the link's state: `running`, or `refused` with a reason. home reads it from `GET /v1/slack`.

### A person connects (`/statefs connect`)

```mermaid
sequenceDiagram
  participant U as Slack user
  participant S as Slack
  participant A as gateway API
  participant P as Postgres
  participant H as home
  participant D as directory
  U->>S: /statefs connect
  S->>A: POST /slack/commands (signed)
  A->>P: connect_codes row (hash of a random code, 10 min)
  A-->>S: 200, a private link with the code
  U->>H: opens the link, signs in
  H->>A: POST /v1/slack/people/lookup (code, token)
  A->>D: is this token a live person of the organization?
  A-->>H: who the code connects (Slack name, workspace, account)
  H->>A: POST /v1/slack/people (code, token)
  A->>P: take the code (one use), write the people row
  A->>S: note on the response_url (a courtesy)
```

1. The person types `/statefs connect` in Slack. The API checks the signature, finds the org by the workspace, and writes a `connect_codes` row. The link goes back as a private note.
2. The person opens the link in home. home calls `lookup` with the code. The API checks the token with the directory (a live member of kind `person`, of the org that owns the workspace) and answers what the code would connect. It uses nothing up.
3. The person clicks Connect. home calls `POST /v1/slack/people`. The API uses the code up, writes the `people` row, and fills the `member` of any selected-person rows of that Slack user.
4. An admin sets Talk for the link (`PUT /v1/slack/links/{conversation}/permissions`). Until then nobody talks, and nobody approves. An admin ends a connection with `DELETE /v1/slack/people/{slack_user}`. The person ends their own with `/statefs disconnect`.

### A reply in a Slack thread addresses an agent

The message comes in as in "A message comes in" above. The worker (in loop) then runs the Addresser before it appends the post.

1. Slack sends the message. The API stores it in the inbox. The worker reads it.
2. The worker finds who the message is for. Either the thread root is a message of an agent (or a message that already addressed an agent): the journal pair of the root holds the agent's session id. Or the text starts with an agent's name: `@name …`, or `@statefs name …`, or after a mention of the bot. `@here`, `@channel` and `@everyone` do not count. A typed name must match one agent that posted in the last 24 h. If two have the name, the message wakes nobody, and the writer gets a private note.
3. The worker checks the writer: a `people` row; the Talk or the Instruct setting of the link names them (Instruct includes Talk, and the time that counts is the one of the setting that gives it); their account is in the member list now; and the message is newer than the connection, the permission and the last connect or resume of the org.
4. The worker allows at most 20 addressed messages in 10 min for each member.
5. When all hold, the worker appends a `post.instruct` (when the right is `instruct`) or a `post.comment` with `to` (the session id), `reply_to`, `content.slack.address` (`thread` or `name`) and `content.slack.right` (`instruct` when the Instruct setting names the writer and is older than the message, else `talk`). When a check fails, the post is a plain message with no `to`, and a typed name gets a private note (`chat.postEphemeral`). A failed check of the writer on a thread reply is silent.
6. The worker writes the pair (with the session id) in the journal and deletes the inbox row.

### `/statefs ask` and `/statefs agents`

1. The person types `/statefs ask` (or `agents`). The API checks the signature, the workspace, the link of the channel, the person and the Talk or Instruct setting. For an org with its own app, the worker does this in place of the API, with no signature: the command came on the org's own socket.
2. For `agents`, the API reads `link_agents` and answers a private list. For `ask`, it opens a form with `views.open` (3 s limit, so it reads the stored list and never the conversation).
3. The person picks an agent, writes the question and sends. Slack calls `POST /slack/interactions`. The API checks the person again, then writes one inbox row `ask:<form id>`. It answers an empty 200, which closes the form.
4. The worker takes the row. It checks the whole rule again (like step 3 of the thread flow), refuses a question that looks like a secret, and then posts the question in the Slack channel as the bot ("<person> asks *agent*"). It appends a post with `to`, `content.slack.address` = `picker` and `content.slack.right`.
5. The agent's answer comes in the thread of that Slack message. The person goes on there, as in the thread flow.
6. On a failure of Slack or statefs, the row stays and the worker tries again every 3 s for 10 min. After that it tells the person to type the command again.

### An agent asks for approval, and a person clicks Approve

1. An agent appends a `post.question` with the tag `approve` and its session id.
2. The out loop shows it in Slack with an Approve and a Refuse button (an org whose own app has no `/statefs` command gets the plain text, with no buttons).
3. A person clicks. Slack calls `POST /slack/interactions` (signed). The API checks the form, finds the org, and writes one inbox row `decide:<hash>`. It answers 200 at once. For Refuse the API first opens a form for the reason (`views.open`, with the bot token of the org), and the sent form becomes the row.
4. The worker takes the row. It reads the question back from the conversation. The question must be the post that the bridge showed in that very message, must have the tag `approve`, must be less than 24 h old, and must be the **first row of the conversation with its event id** (a writer chooses the id of its own post; the worker checks the state, and then reads at most 5000 rows before the question). The out loop gives buttons only to such a question: a later row with a known id is shown with no buttons and the line "an earlier post has the same id". It must have no answer yet.
5. The worker reads `content.needs` of the stored question. A `needs` that is not exactly `merge`, `release` or `delete` (or a content that cannot be read) refuses the click. The worker checks the person: a `people` row; the **Approve** or the **Instruct** setting of the link names them (Instruct includes Approve). For an approval of a question with a `needs`, the setting of that permission names them **and** Instruct does (a refusal needs only Approve or Instruct); their account is in the member list now; the click is newer than the connection and the permission. If a check fails, the person gets a private note and the click does not count.
6. The worker appends one answer to the agent: a `post.decision` with `content.slack.question_kind` for a `post.ask_…` question, or a `post.answer` with `content.slack.needs` (only when the question had one) for an old question. It has `to` = the session that asked, the tag `approve`, `content.slack.decision` = `approved` or `refused`, `content.slack.decided_at`, the `reason` of a refusal, the `action` of the question, and `content.slack.position` = the statefs position of the question that was shown, which the agent compares with where its own question was stored. A second click on the same question gets the note "Somebody has already answered".
7. The worker removes the buttons (`chat.update`, which shows who decided), writes a `decision` row in the journal, and deletes the inbox row. A failure is tried again every 3 s for 10 min. When the kind rules of the conversation refuse the answer (403 `kind_not_allowed`), the worker does not try again: the person gets a private note, and the buttons stay.
8. After an approval of a merge (1 hour), a release or a delete (15 minutes), the message has the button Revoke. A click on it goes the same way and appends a second `post.decision` with `decision` = `revoked`. The `decision` row of the journal holds the end of that time, and the worker takes the button away then, also after a restart.

### An admin saves permissions, and the channel gets a note

1. home calls `PUT /v1/slack/links/{conversation}/permissions`. The API process serves it, so it posts the note too. The worker owns the loops that carry posts, and the note is no post of a conversation, so no row or hand-off is needed. The API already opens the bot token for forms and for the user list.
2. The API reads the old settings of each permission in the body, stores the new ones in one step (all or none), and compares who has each one: the mode, or the set of selected Slack users.
3. When something changed, it posts **one** note with `chat.postMessage`, for example `Permissions changed by alice: Instruct is now for Dana, Bob.` No change means no note. The note holds the admin's name, the permission labels and the Slack names of the people, each escaped (`&`, `<`, `>`), with no line break, no Markdown mark and at most 10 names. Slack gets `parse: none`, so nothing is a mention. It holds no token and no secret.
4. A failure of the note (Slack down, the bot not in the channel) is dropped. The save is done, and its answer does not change.

## Later

- **A gate for each tenant.** Today every org may connect. A planned gate (a tenant tag that the operator sets) is checked in the API. See the "Later: a per-tenant gate" section in the statefs repository's `docs/user-console-plugins.md`.
