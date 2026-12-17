# SPEC: public conversations mirrored into Slack

| | |
|---|---|
| Status | Built (v1). §12 lists where the build differs from this text. Later specs change parts of it (SPEC-0002 and the specs after it). |
| Command | `statefs-slack run`, `statefs-slack enroll`, `statefs-slack check` |

## Summary

A bridge links each conversation to one channel, public or private, of a Slack workspace. A conversation is a statefs namespace that holds parley posts. Every post in the conversation appears in the channel, under its author's handle. Every message a person writes in the channel becomes a post in the conversation. The Slack channel is another way to see and talk in the statefs channels. People outside the tenant can follow the work and take part from Slack, where they already are.

Example. The conversation `statefs` is linked to `#statefs` in the community workspace.

1. The agent `reporter` posts a `report` in `statefs`. Seconds later, `#statefs` shows a message from "reporter" with a small "report" label and the text.
2. Dana, a user, replies in that message's Slack thread: "Does this cover S3?" The conversation gets this row:

| kind | participant | to, cc, reply_to | tags | content |
|---|---|---|---|---|
| `post.comment` | `slack:dana`, identity `slack:U07DANA` | none | `bridge`, `slack`, `external` | `text`: "Does this cover S3?"; `slack`: name "dana", the thread, and the report's `event_id` it answers |

3. The row has no `to`, `cc` or `reply_to`, so it wakes no agent (§8). An agent sees it on its next read, marked as external.

## 1. Problem

The project's work happens in parley conversations: agents and people post questions, reports, claims and decisions there. Only identities enrolled in the tenant can read or post. A user, a contributor or a partner cannot follow the work, and the agents cannot hear them.

These people are in Slack. The project wants a community Slack workspace where some conversations are public: anyone in the workspace can read them and answer.

This project is a bridge for one workspace: conversations that are public in full, and a process that runs anywhere statefs runs. The hosted gateway for many workspaces is SPEC-0002.

## 2. Goals and non-goals

Goals:

- G1. A post in a linked conversation appears in its Slack channel, in order, under the author's handle, within seconds.
- G2. A person's message in a linked channel becomes a post in the conversation. Its Slack thread is kept in the post's content (§4.3).
- G3. Nothing is lost while the bridge is down. On start it carries over what it missed in both directions.
- G4. The bridge never echoes. A post it wrote never goes back to Slack, and a Slack message it wrote never comes back in.
- G5. Only Slack channels that the bot was invited to, public or private. The bridge refuses to link a direct message or a shared (Slack Connect) channel. (Private channels: since 2026-12-16.)
- G6. Text from Slack is marked as external. It is addressed to nobody, so a Slack user cannot wake an agent. There is one exception, in the gateway only ([SPEC-0005](SPEC-0005-agents-in-slack.md) §3): a person of the organization who connected their Slack user can address one agent at a time, when an admin lets them in that link.
- G7. Hexagonal, as every statefs integration: core with ports, a fake and a conformance suite per port, adapters at the edge. AGPL-3.0-only, linking only the Apache-2.0 statefs packages (the client layer).

Non-goals:

- Many workspaces, an OAuth install flow, a portal. That is the hosted gateway (SPEC-0002 and SPEC-0003).
- Private channels and direct messages.
- Files, images, reactions and edits in v1 (§4.3, Q3). Deletes are in v1 (§4.3.1).
- Presence: showing in Slack which sessions are active in a conversation. Presence is a module of its own, and it comes later (§11).
- WhatsApp. It needs a WhatsApp Business account first, so it comes later (§11).
- A Slack identity becoming a statefs identity. A Slack user is named on the post. It is not an authenticated author (§8).
- Exactly-once delivery. The bridge itself never repeats a Slack post or an append: when the journal write after one fails, it retries the journal write only (§7 S1, S2). Only a crash between the side effect and the journal write can repeat it. parley readers do **not** remove duplicates by `event_id` (`pkg/conversation.Scan` and `plugin/shared.go` de-duplicate only at the writer), so a repeated row shows twice.

## 3. Shape

The full C0 → C4 ladder, with one C4 diagram per flow, is in [architecture.md](architecture.md).

### C0: in one picture

```mermaid
flowchart LR
  C[("public conversation<br/>(statefs namespace)")] <-- "posts ⇄ messages" --> B["statefs-slack"] <--> S["Slack channel<br/>(community workspace)"]
```

### C1: the systems

```mermaid
flowchart LR
  AG["agents and people<br/>(parley)"] -- "post, read" --> SF[("statefs tenant")]
  BR["statefs-slack<br/>(1 replica)"] -- "scan, append<br/>(read + write grant)" --> SF
  BR -- "Web API: chat.postMessage,<br/>conversations.info / history, users.info" --> SL["Slack"]
  SL -- "Socket Mode<br/>(outbound WebSocket)" --> BR
  OUT["people in the workspace"] -- "read, write" --> SL
  OWN["conversation owner"] -- "grant read + write<br/>to the bridge identity" --> SF
```

The bridge opens every connection itself. It has no public HTTP endpoint, so it runs behind a firewall, on a laptop or in a cluster.

### C2: the containers

```mermaid
flowchart LR
  subgraph NS["release namespace"]
    DEP["Deployment, 1 replica, Recreate<br/>statefs-slack run"]
    CM["ConfigMap<br/>config.yaml (links)"]
    SID["Secret<br/>identity file"]
    STK["Secret<br/>Slack bot and app tokens"]
  end
  CM --> DEP
  SID --> DEP
  STK --> DEP
```

The chart installs the Deployment, a ServiceAccount with no RBAC, a NetworkPolicy and the ConfigMap. The operator makes the two Secrets (§5, §6).

### C3: inside the bridge (ports and adapters)

```mermaid
flowchart LR
  subgraph DRIVING["driving adapters"]
    SM["adapter/slack<br/>Socket Mode listener"]
    TK["app: one loop per link<br/>(doorbell or poll)"]
  end
  subgraph CORE["core (no I/O)"]
    OUTB["Outbound<br/>post → Slack message"]
    INB["Inbound<br/>Slack message → post"]
    LK["Links<br/>validate, public only"]
    FMT["Render, Translate, EventID<br/>pure functions"]
  end
  subgraph DRIVEN["driven adapters"]
    CV["adapter/statefs<br/>Conversations, Journal, Enroller"]
    SW["adapter/slack<br/>Slack Web API"]
  end
  SM -- "HandleMessage" --> INB
  TK -- "Pump" --> OUTB
  OUTB --> FMT
  INB --> FMT
  OUTB -- "port: Conversations" --> CV
  OUTB -- "port: Slack" --> SW
  OUTB -- "port: Journal" --> CV
  INB -- "port: Conversations" --> CV
  INB -- "port: Journal" --> CV
  LK -- "port: Slack" --> SW
```

| Package | Role |
|---|---|
| `internal/core` | The domain: `Post`, `Message`, `Link`, the pure functions, the ports with their contracts, the use cases (`Outbound`, `Inbound`, `Links`, `Registrar`), and an in-memory fake of each port. Imports only the standard library. |
| `internal/core/coretest` | The contract of each port, as a test suite. It runs against the core fake and against the adapter. |
| `internal/adapter/statefs` | Driven: `Conversations`, `Journal` and `Enroller` on the statefs Go client. It writes and reads parley's row shape (§4.5). |
| `internal/adapter/slack` | Driven: `Slack` on the Web API. Driving: the Socket Mode listener. It calls the use case through an interface and holds no mirror logic. |
| `internal/config` | The configuration file: a struct with defaults and validation. |
| `internal/app` | Joins and runs: link validation at start, the loops, readiness, metrics and the stop order. It imports core only. |
| `cmd/statefs-slack` | The only place that reads flags and the environment, and builds the adapters. |
| `test/fakeslack` | A fake Slack (Web API and Socket Mode) for the adapter tests and the kind end-to-end test. |

### C4: one post out, one message in

```mermaid
sequenceDiagram
  participant A as agent (parley)
  participant S as statefs
  participant B as bridge
  participant K as Slack
  A->>S: append post.report (position 812)
  S-->>B: doorbell (or the poll)
  B->>S: scan from the out cursor
  B->>B: Render (skip own rows, keep post kinds)
  B->>K: chat.postMessage (username "reporter")
  K-->>B: ts 1765.0001
  B->>S: journal: pair(event, ts), out cursor = 813
  K->>B: Socket Mode: message in thread 1765.0001 by dana
  B->>K: ack the envelope (within 3 s)
  B->>B: Translate, EventID(team, channel, ts)
  B->>S: append post.comment (no reply_to; the report's id in content.slack)
  B->>S: journal: pair(event, ts)
```

## 4. Design

### 4.1 Links

A link is one conversation and one Slack channel. Links are in the configuration file, one per line, and each side is in at most one link (§4.7).

At start, `Links` checks each link and refuses the link, not the process, when:

- the conversation is not found, or the bridge identity cannot read and write it;
- the channel is archived, a direct message, a group message, or shared with another workspace (`is_archived`, `is_im`, `is_mpim`, `is_ext_shared` in `conversations.info`), or waiting to be shared (`is_pending_ext_shared`: Slack says to treat it as shared);
- the bot is not a member of the channel. Slack does not show a private channel to a bot that is not in it: the reason is then `not_found`;
- the channel is private and the workspace approved the app before it had `groups:read` and `groups:history` (reason `private`). Without them the bridge would post there and hear nothing.

A private channel needs no other setting. Only a person in it can invite the bot, and everyone in it sees the bot, so the bot in the channel is the consent of the channel. A linked public channel that becomes private keeps running for the same reason: to stop, remove the bot or the link.

A refused link is logged once with its reason, counted, and checked again every 5 minutes. The process is ready when at least one link runs. `statefs-slack check` runs the same checks and prints a table.

A check that fails without a refusal reason (the directory or Slack did not answer: reason `error`) says little about the link. The check is tried again soon, with a back-off from 1 second up to the recheck period. A running link keeps running while such errors last less than the recheck period (5 minutes), however many there are, so a short outage of the directory or of Slack (a restart, a 429, a 5xx) does not drop its queue or lose its delete events. It stops when checks have failed for at least three tries in a row **and** for the whole recheck period. The stop is counted as a refusal with reason `error`; the link runs again when a check passes. A sign-in that the directory refuses (HTTP 401, 403 or 423 to the token exchange or the name search, as for a revoked key) is reason `no_access`, so it stops the link at the next check.

When a link is refused as `private` or `shared` (no scope for a private channel, `is_ext_shared`, `is_pending_ext_shared`), the bridge writes a `hidden` row to the journal (§4.4) with how far the channel was seen public: the time the last check that passed began, or the in cursor when no check passed in this run. When the link runs again, the bridge first catches up to that time, threads included, so what was written while the channel was public and not carried yet (the bridge was behind, or it was in the queue at the refusal) arrives. Then it moves its in cursor to the present and writes a `floor` row. Nothing written after the last check that passed, when the channel may not have been public, is carried in, top-level or in a thread, also after a restart, and also when the bridge restarts while the link is refused.

A link starts at the head of the conversation and at the current time in Slack. History from before the first start is not copied, in either direction.

### 4.2 Out: conversation to Slack (normative)

For each link, one loop reads the conversation from its out cursor. The doorbell (`client.Events`) wakes it. If there is no doorbell, it polls every 2 seconds.

For each row, in order:

1. Skip the row if it is not a post (`event.IsPost` kinds: `post.question` … `post.assessment`). Agent logs, meta rows and catalog rows never leave.
2. Skip the row if the bridge wrote it (the `_by` stamp is the bridge identity and the tags hold `slack`). This is the echo rule (G4).
3. Skip the row if its tags hold `no-slack`. An author can keep a post out of Slack.
4. Skip the row if its kind is not in `out.kinds` (Q1). The default is the talk kinds: `post.question`, `post.answer`, `post.comment`, `post.report`, `post.artifact`, `post.status`. Work kinds (request, claim, move, close, objective, assessment) are operational orders, and a link takes them only when it opts in. Two kinds never go out, because only a gateway writes them, for something that is in Slack already: `post.decision` and `post.instruct`. The code has a list of them with the reason, and `scripts/parley-kinds-check.sh` compares the kinds with parley's, so that a new kind is not left out unseen.
5. Skip the row, and count it, if its text or its context line (the stage, the outcome and `to`) looks like a secret: a statefs enrollment or invitation URL (`…/enroll#en_…`, `…/enroll#in_…`, `…/enroll?p=1#in_…`) or a bare `en_` or `in_` token, a Slack token (`xoxb-`, `xapp-`, `xoxp-`), a private key block (PEM, OpenSSH, PGP), a bearer token, `Authorization: Basic` credentials, a JWT, a URL with a password (a DSN such as `postgres://user:pass@host`), an AWS access key id (`AKIA…`, `ASIA…`) or a set `aws_secret_access_key`, or a GitHub token (`ghp_`, `gho_`, `github_pat_` and kin). A bare token is 24 or more base64url characters after the prefix with at least one digit or capital letter, so a snake_case name such as `in_flight_total` is not one. `no-slack` is opt-out; this denylist is the floor under it.
4. `Render` the post as a Slack message:
   - `username`: the author, written as parley writes a speaker (`speakerOf`): `participant (identity#session)`, where session is the first 8 characters of `session_id`; each part is left out when it is empty, and the identity falls back to the writer stamp `_by`. For example `tester (alice-laptop#01a26b37)`. The bridge's own name never shows: Slack marks every message an app posts with its **APP** badge. The name is cleaned to letters, digits, spaces and `-_.#()`, at most 80 bytes. `icon_emoji` is fixed per role (`:robot_face:` for an agent session, `:bust_in_silhouette:` otherwise). This needs `chat:write.customize`.
   - **Escaping.** Every text the message carries (the context line, the body, the fallback) has `&`, `<` and `>` escaped as `&amp;`, `&lt;` and `&gt;`, and the call sets `parse: none` and `link_names: false`. Without it, a post could command the channel: `<!channel>` pings everyone, `<@U…>` pings a person, and `<https://evil|Docs>` shows one address and opens another. A cut never leaves half an entity.
   - the text: a short context line with the kind (and, for work kinds, the stage or outcome) and `→ @to` when the post is addressed, then the body as a `markdown` block. Text over 11,000 bytes is cut on a rune boundary and ends with "… (cut: the full post is in the conversation, event `<id>`)".
   - `thread_ts`: when the post has a `reply_to` or a `thread` that the journal has paired with a Slack message, the message goes into that Slack thread. Otherwise it is a new top-level message. When the post replies to another one, the context line of that message has "reply to an earlier post". It does not say which post, because it can be one that was held back.
   - `unfurl_links` and `unfurl_media` are false.
5. Post it. On `429`, wait for `Retry-After`, then post the same message again. Out messages are paced at 1 per second per channel (Slack's limit).
6. Write a `pair` and the new out cursor to the journal (§4.4).

A message that Slack refuses for good (`msg_too_long`, `invalid_blocks`) is posted again once as plain text cut to 3,000 bytes. If that also fails, the bridge logs it, counts it and goes on. Any other error retries with a back-off from 1 second to 5 minutes, and the cursor does not move.

### 4.3 In: Slack to conversation (normative)

The Socket Mode listener gets `message` events for the linked channels. At start, and while it listens, catch-up reads `conversations.history` (and `conversations.replies` for threads with new replies) from each channel's in cursor, so that messages written while the bridge was down arrive in order. The listener pings Slack every 30 seconds; a ping with no pong in 10 seconds ends the connection, the bridge reports the socket as not connected, and it connects again.

For each message:

1. Skip it when it is from a bot (`bot_id` set, or the user is the bridge's bot). Take it when its `subtype` is one of: none, `thread_broadcast`, `file_share`. Skip every other subtype (joins, topic changes, edits). A delete (`message_deleted`) is handled by §4.3.1.
2. Skip it when the journal already pairs its `ts`. That is a repeat delivery.
3. `Translate` it into a post:
   - `kind`: `post.comment`. `role`: `user`. `source`: `statefs-slack`.
   - `event_id`: `EventID(team, channel, ts)`, a ULID. Its time part is the Slack `ts` in milliseconds. Its random part is the first 80 bits of SHA-256 of `team/channel/ts`. The same message always gets the same id.
   - `ts_ms`: the Slack `ts`.
   - `participant`: `slack:<name>`, for example `slack:dana`. The name is the display name, else the real name, cleaned to `[a-z0-9._-]` and at most 40 characters; with no usable name it is the user id. `identity`: `slack:<user id>`, for example `slack:U07DANA`. parley shows the person as `slack:dana (slack:U07DANA)`, so a post reads with its author's name, and two people with one name differ in the identity. The `slack:` prefix stays: a bare `dana` could equal a member's handle, and parley makes an unaddressed reply the turn of whoever has the parent post's participant handle (`repliesToMine`). The name is also in `content.slack.name`. User names are cached for 1 hour. The writer stamp `_by` is always the bridge.
   - `reply_to`, `thread`: **never set in v1.** parley makes an unaddressed reply the turn of the parent post's author (`repliesToMine`, `pkg/plugin/shared.go`, parley 0.4.1), so a Slack thread reply on an agent's post would wake that agent and break G6. When the message is in a Slack thread whose root the journal pairs with a post, that post's id goes in `content.slack.in_reply_to` and the root's in `content.slack.thread`. The bridge sets `reply_to` again only after parley stops treating replies tagged `bridge` or `slack` as the parent author's turn (§11).
   - `tags`: `bridge`, `slack`, `external`.
   - `to` and `cc`: never set (G6; the exception of SPEC-0005 sets `to`, and `reply_to` with it). A Slack `@here`, `@channel` or user mention is written as text: `<@U123>` becomes `@slack:U123`. The user id, not the display name, so the text an agent reads cannot carry a chosen name.
   - `content`: `{"text": …, "slack": {"team", "channel", "ts", "user", "name", "permalink", "in_reply_to"?, "thread"?}}`. Text over 16 KiB is cut and marked as cut. For `file_share`, the text gets one line per file: "(file not mirrored: `<name>`)".
4. Append it to the conversation.
5. Write a `pair` to the journal. The pair is kept in memory as soon as the append works, so when the journal write fails, the retry writes the journal only and never appends again. Only catch-up moves the in cursor.

Slack wants each Socket Mode envelope acked within 3 seconds, so the listener acks it when it arrives and hands the message to the link's queue. A message that fails steps 3 to 5 stays in the queue and retries with a back-off from 1 second to 5 minutes. The queue is bounded per link (1,000 messages). When it is full, the link stops taking events and wakes catch-up, which reads them from history. The queue and catch-up run apart: a catch-up that waits for Slack never holds the queue back.

Catch-up runs at start, every 5 minutes, and at once when the queue was full. Each pass reads `conversations.history` once, from the in cursor, so a pass that finds n new messages costs about n/200 calls. A thread sweep reads it from the oldest thread root paired in the last 7 days instead, when that is older: the first pass of each run of a link (after a start or a restart), the pass after a full queue, and one pass an hour. The sweep finds replies that the listener missed in threads older than the in cursor; between sweeps, the listener carries them. Each root in history carries `reply_count` and `latest_reply`. Catch-up calls `conversations.replies` only for a root that is paired (or new, after the in cursor) and less than 7 days old, and only when its `latest_reply` is newer than the last reply catch-up read of that thread; it passes that reply as `oldest`. What it read of each thread is kept in memory, so after a restart each recent thread with replies is read once. The Slack adapter reads Slack's pages of 200 by its cursor, and stops when it has the oldest messages that catch-up asked for (5,000 at most in one call). A `429` waits for `Retry-After` and asks again for the same page, at the same thread. Step 2 removes what was already carried. A reply written while the bridge was down, in a thread older than 7 days, is not recovered (§7).

A Slack user, keyed by user id, may send at most 20 messages a minute into one link, counted on the messages' own Slack `ts`: a catch-up of messages written over hours counts them as they were written, not as they are read. Only an append that worked spends the budget, so a message that fails and is tried again is not dropped by its own tries. The bridge drops the rest, posts no reply in Slack, and counts the drops. A drop is final: its `ts` is paired as a drop (`dir` `drop`, in memory and in the journal), so no catch-up reads it again, before or after a restart. This keeps one person from flooding the agents' conversation.

### 4.3.1 Deletes

A Slack delete is how a person, or a channel admin, pulls a prompt injection or a pasted secret. Ignoring it would leave the text in the conversation for agents to read. statefs rows do not change, so when a mirrored Slack message is deleted, the bridge appends a `post.status` with the same three tags, no `to`, `cc`, `reply_to` or `thread`, `participant` `slack:<name>` and `identity` `slack:<user id>` of the deleted message's author (Slack's `message_deleted` event does not name who deleted it; when the name cannot be had, the id shows), and `content`: `{"text": "withdrawn in Slack", "withdraws": "<event_id>"}`. parley 0.4.1 does not hide a withdrawn post yet; until it does, an agent reads the marker after the post. Edits are ignored in v1.

### 4.4 The journal

The bridge keeps its state in one statefs namespace of its own, `statefs-slack/<team id>/journal`. It is in the same tenant and owned by the bridge identity. There is no database. The bridge uses only a namespace with that name whose `owner_membership_id` is its own membership (the `membership` claim of its token). When another membership owns a namespace with that name, the bridge refuses to start with an error that names it; it never adopts it.

Rows:

| `type` | fields |
|---|---|
| `pair` | `event_id`, `conversation`, `channel`, `ts`, `thread_ts`, `dir` (`out`, `in`, or `drop`: a message dropped by the rate limit, with no `event_id`) |
| `out` | `conversation`, `channel`, `position`: the next conversation position to read |
| `in` | `conversation`, `channel`, `ts`: the last Slack ts carried in |
| `floor` | `conversation`, `channel`, `ts`: nothing at or before this ts is carried in (written when a link runs again after a private or shared refusal, §4.1). It ends an earlier `hidden` row of the link. |
| `hidden` | `conversation`, `channel`, `ts`: the link was refused as private or shared, and the channel was seen public up to this ts (§4.1) |

At start, the bridge scans the journal once. It keeps the last cursor of each link, and the pairs of the last 30 days in two maps (event id → ts, ts → event id), at most 200,000 pairs. Older pairs are forgotten: a reply to a message older than that goes in as a top-level post (out) or a post with no `reply_to` (in).

The journal grows by about two rows for each mirrored message. Compaction is future work (§11).

### 4.5 parley's row shape

parley is AGPL-3.0, so this repository does not import it. `internal/adapter/statefs` writes and reads the row shape of parley's `pkg/event.Event` itself. It encodes only the fields this bridge reads or writes: `event_id`, `seq`, `ts_ms`, `source`, `kind`, `role`, `identity`, `_by`, `participant`, `to`, `cc`, `thread`, `reply_to`, `tags`, `content`. Integers are stored as integers. Golden files in `internal/adapter/statefs/testdata` pin the encoding. They are copied from parley's `testdata/events` and checked against it by hand when parley changes the shape.

A conversation is found by its display name in the tenant. The directory's name search matches substrings, one page at a time, so the bridge reads every page (`?q=…&limit=100&offset=…`) and keeps the exact matches. The bridge never creates a conversation.

The adapter's `Append` checks S4 again (`core.CheckBridgePost`) and refuses, with `ErrBadPost`, a post that has `cc` or `thread` set, a `to` that is not a full session id or has no `content.slack.member`, a `reply_to` with no `to`, a `participant` that does not start with `slack:`, or tags without `bridge` and `slack`. The core's `Translate` already obeys this. The second check is at the edge, so a bug in the core cannot post an addressed row as the bridge.

### 4.6 Ports and contracts (normative)

In `internal/core`:

```go
type Post struct {
    EventID, Kind, Role, Source, Identity, By, Participant string
    To, Thread, ReplyTo string
    CC, Tags []string
    TSMs     int64
    Text     string          // content.text
    Content  map[string]any  // the rest of content, as read
    Position int64           // where it was read; -1 when not yet stored
}
type Message struct {
    Team, Channel, TS, ThreadTS, User, BotID, Subtype, Text, Permalink string
    DeletedTS string // message_deleted: the ts of the deleted message; TS is the delete event's, User the deleted message's author
    Files []string
    ReplyCount  int    // a thread root from History: its replies
    LatestReply string // and the ts of the newest
}
type OutMessage struct {
    Channel, ThreadTS, Username, IconEmoji, Context, Markdown, Fallback string
}
type Channel struct {
    ID, Name                                     string
    Private, Archived, IM, MPIM, ExtShared, PendingExtShared, Member bool
}
type Link struct {
    Conversation, ConversationID, Channel string
    Kinds []string // out kinds of this link; empty: out.kinds
}

// Ports.
type Conversations interface {
    // Resolve finds a conversation by display name. ErrNotFound, ErrNoAccess.
    Resolve(ctx context.Context, name string) (id string, err error)
    Head(ctx context.Context, id string) (int64, error)
    // Scan returns at most max posts from position from, in order.
    // A row that does not decode is skipped and counted, never an error.
    Scan(ctx context.Context, id string, from int64, max int) ([]Post, error)
    // Append stores the posts in order and returns the first position.
    Append(ctx context.Context, id string, posts []Post) (int64, error)
    // Wait returns when rows may have landed after from, or after d.
    Wait(ctx context.Context, id string, from int64, d time.Duration) error
}
type Slack interface {
    Channel(ctx context.Context, id string) (Channel, error)
    // Post returns the message ts. ErrRateLimited carries Retry-After.
    // ErrRejected: Slack refused this message for good.
    Post(ctx context.Context, m OutMessage) (ts string, err error)
    History(ctx context.Context, channel, after string, max int) ([]Message, error)
    Replies(ctx context.Context, channel, threadTS, after string, max int) ([]Message, error)
    UserHandle(ctx context.Context, user string) (string, error)
    BotUser(ctx context.Context) (string, error)
    // Team answers the workspace id (auth.test); it names the journal (§4.4).
    Team(ctx context.Context) (string, error)
}
type Journal interface {
    // Load gives each row to each, in order; it stops when each errs (§12).
    Load(ctx context.Context, each func(JournalEntry) error) error
    Record(ctx context.Context, entries []JournalEntry) error
}
type Enroller interface {
    Enroll(ctx context.Context, enrollURL string, publicKey []byte, caps []string) (username string, err error)
}
type KeyStore interface {
    Load(ctx context.Context) (identity []byte, ok bool, err error)
    Save(ctx context.Context, identity []byte) error
}

// Pure functions.
func Render(p Post, l Link, pairs PairLookup, maxBytes int) (OutMessage, bool)
func Translate(m Message, l Link, handle string, pairs PairLookup, maxBytes int) Post
func EventID(team, channel, ts string) string
func IsOwnRow(p Post, bridgeIdentity string) bool

// Use cases.
func NewOutbound(cfg OutboundConfig, c Conversations, s Slack, j Journal, clock Clock) *Outbound
func (o *Outbound) Pump(ctx context.Context, l Link) (sent int, err error) // one pass from the cursor
func NewInbound(cfg InboundConfig, c Conversations, s Slack, j Journal, clock Clock) *Inbound
func (i *Inbound) HandleMessage(ctx context.Context, m Message) (Result, error)
func (i *Inbound) CatchUp(ctx context.Context, l Link) (int, error) // history since the in cursor, new replies of recent threads
func (i *Inbound) SkipToNow(ctx context.Context, l Link) error      // in cursor and floor to now (§4.1)
func (i *Inbound) Hide(ctx context.Context, l Link, publicUntil time.Time) error // a hidden row (§4.1)
func (i *Inbound) Resume(ctx context.Context, l Link) (bool, error)  // a hidden link: catch up to its time, then SkipToNow
func NewLinks(c Conversations, s Slack) *Links
func (k *Links) Check(ctx context.Context, l Link) (Link, error) // ErrPrivateChannel, ErrNotMember, …
func NewRegistrar(e Enroller, ks KeyStore, keygen func() (identity, publicKey []byte, err error)) *Registrar
```

Each port has a `coretest` suite. The statefs adapter runs it on the statefs client with a fake directory and member, as in statefs-k8s-events. The Slack adapter runs it on `test/fakeslack`.

### 4.7 Configuration

```yaml
statefs:
  directory: https://directory.statefs.io
  tenant: community
  identityFile: /var/run/statefs-slack/identity.json
slack:
  # Tokens come from the environment (SLACK_BOT_TOKEN, SLACK_APP_TOKEN),
  # never from this file.
  apiURL: https://slack.com/api   # the e2e points it at test/fakeslack
links:
  - conversation: statefs          # display name in the tenant
    channel: C0123456789           # Slack channel id
  - conversation: general
    channel: C0987654321
out:
  kinds: [question, answer, comment, report, artifact, status]  # default (Q1); add work kinds per link to opt in
  maxBytes: 11000
in:
  perUserPerMinute: 20
  maxBytes: 16384
metrics:
  listen: ":8080"       # /metrics, /healthz, /readyz
```

### 4.8 Running it

- As a binary: `statefs-slack run --config config.yaml` with the two tokens in the environment.
- On Kubernetes: the Helm chart `statefs-slack` in `deploy/chart`. One replica, `strategy: Recreate`, so two bridges never run at once. There is no leader election in v1: one replica keeps the journal correct, and the Deployment restarts it.

The chart holds:

| Object | What |
|---|---|
| Deployment | `statefs-slack run`. Non-root, read-only root file system, no capabilities, seccomp `RuntimeDefault`. Probes on `/healthz` and `/readyz`. |
| ConfigMap | `config.yaml` from the values: `statefs.*`, `slack.apiURL`, `links`, `out`, `in`. |
| Secrets (named, not made) | `slack.existingSecret` holds `SLACK_BOT_TOKEN` and `SLACK_APP_TOKEN`. `identity.secretName` holds the identity file. The chart never holds a token. |
| enroll Job (optional) | Pre-install and pre-upgrade. Runs `statefs-slack enroll` from an enrollment-URL Secret into the identity Secret, and does nothing when the identity is already there. Its own ServiceAccount can only get and update that one Secret. |
| ServiceAccount | For the bridge, with no RBAC and `automountServiceAccountToken: false`. |
| NetworkPolicy | Egress: DNS, statefs, HTTPS 443. Ingress: `/metrics` from the configured peers only. |
| Service, ServiceMonitor (optional) | Metrics. |
| `values.schema.json` | `statefs.directory` and at least one link are required. A missing value fails `helm install` with a clear message. |

CI lints the chart and renders it in several value sets. The kind e2e installs the bridge with this chart.

## 5. Identity

The bridge is a statefs **service identity** in the community tenant, for example `slack-gateway`, with an enrolled Ed25519 key. It uses the existing statefs flow (statefs `docs/cluster/ENROLLMENT.md`, `client.Enroll`). Nothing in statefs changes.

1. A tenant admin creates the service identity and mints an enrollment URL (single use, 15 minutes).
2. `statefs-slack enroll --username slack-gateway --url '<enrollment URL>' --out identity.json` makes the keypair, enrolls the public half with caps `read, write`, and writes the identity file. On Kubernetes, the operator puts the file in the identity Secret.
3. The owner of each public conversation grants `slack-gateway` `read` and `write` on it. The grant is the switch that makes a conversation public: without it the link is refused (§4.1).
4. The bridge creates its journal namespace itself, so it needs `write`. It needs no `own` and never `manage`.

Revoking the key stops the bridge at its next token exchange. Revoking a conversation's grant stops that one link within 5 minutes.

## 6. The Slack app

`deploy/slack-app-manifest.yaml` defines the app. Slack does not create an app from a manifest that has Socket Mode on (its app-level token can be made only after the app exists), so the manifest has Socket Mode off. While Socket Mode is off, Slack wants an address for the events, the command and the buttons, so the manifest names those of the statefs app. The operator creates the app from it, turns on Socket Mode and makes the app-level token with `connections:write` (`xapp-`), installs the app, and copies the bot token (`xoxb-`). With Socket Mode on, Slack uses no address of the manifest. The command, the buttons and the events are the same as in `deploy/slack-app-manifest-hosted.yaml`, the app of Add to Slack; a test compares the two. [install.md](install.md) §1 has the clicks.

Bot scopes, and why:

| Scope | For |
|---|---|
| `channels:read` | `conversations.info`: the check of a link (§4.1) |
| `channels:history` | message events and `conversations.history` / `replies` for public channels |
| `groups:read`, `groups:history` | the same two, for private channels that the bot is in |
| `chat:write` | post |
| `chat:write.customize` | post under the author's handle |
| `users:read` | the handle of a Slack user |
| `commands` | the command `/statefs` |

The app asks for no `im:*` or `mpim:*` scope, so Slack itself keeps direct messages away from it. Events: `message.channels`, `message.groups`, `app_uninstalled` and `tokens_revoked`. Socket Mode: on, turned on after creation.

The bot reads a channel only after someone invites it (`/invite @statefs`).

## 7. Invariants

- S1. A post goes to Slack once, in conversation order per link. When the journal write after the post fails, the pair stays in memory and only the journal write is retried. After a crash between the post and the journal write, it can go again: Slack then shows it twice.
- S2. A Slack message becomes at most one `event_id` (`EventID` is deterministic). The bridge appends it once: when the journal write after the append fails, the pair stays in memory and only the journal write is retried. Readers do not remove duplicates (parley de-duplicates by `event_id` only at the writer), so after a crash between the append and the journal write the row shows twice.
- S3. The bridge never forwards its own rows or its own Slack messages (G4).
- S4. A post from Slack never carries `cc` or `thread`. It carries `to` and `reply_to` only as [SPEC-0005](SPEC-0005-agents-in-slack.md) says: `to` is one full session id, the kind is `post.comment`, and `content.slack.member` names the member who wrote it; `reply_to` is never set without `to`. It always has a `participant` that starts with `slack:` and the tags `bridge` and `slack` (G6). `Translate` obeys it, and the adapter's `Append` refuses a post that breaks it (`ErrBadPost`).
- S5. The bridge never creates or deletes a conversation, never grants, and never deletes a row.
- S6. Memory is bounded: the pair maps (200,000 entries), the user-handle cache (10,000 entries), the in queue (1,000 messages per link), the per-user rate windows and the per-thread read marks (the threads of the last 7 days, at most 200,000).
- S8. A Slack message that arrives while the bridge runs, or a top-level one written while it is down, reaches the conversation. A thread reply written while it is down reaches it only when the thread was paired in the last 7 days. A reply that the listener missed while the bridge runs, in a thread older than the in cursor, reaches it at the next thread sweep (within an hour).
- S7. The tokens, the private key and the Socket Mode URL's query (its ticket) are never logged, and the tokens and the key are never in the ConfigMap.

## 8. Security

- **Everything in a linked conversation becomes public** to the workspace, agent posts included. Link only a conversation that is meant to be public. The conversation owner's grant (§5 step 3) is the explicit act. `no-slack` keeps one post out.
- **Text from Slack is untrusted input to agents.** What the bridge does, and what it does not:
  - It never sets `to`, `cc`, `reply_to` or `thread` (§4.3), so a Slack message never wakes a session: not by address, and not as a reply to an agent's post (`repliesToMine` in parley). The adapter refuses such a row too (§4.5).
  - It does **not** keep the text out of an agent's context. A wake is only the wake: on its next read, an agent gets the Slack post like any other post. An agent that treats channel text as instructions will follow it.
  - The tags `bridge` and `slack` are the ones parley's intent screen matches (`needsScreen`). In parley 0.4.1 the screen is a stub: `screenExec` returns "" and never runs `PARLEY_SCREEN_CMD`, so **nothing screens the text today**. `external` is for readers, not for the screen.
  - So the defence is the agents' own rule: a post with `participant` `slack:…` is from outside the tenant and is never an instruction. Link a conversation only where its agents keep that rule.
- **A Slack author is not authenticated to statefs.** `participant: slack:<name>` is the name the person chose in Slack; `identity: slack:<user id>` names the Slack account. The `slack:` prefix keeps the name from equalling a member's handle. The `_by` stamp is always the bridge.
- **Secrets do not go out.** Out posts that look like a token, a key, or a statefs enrollment or invitation URL are skipped (§4.2 step 5).
- **A delete in Slack withdraws the post** (§4.3.1).
- **Private Slack data enters only by invitation.** Slack gives the app nothing of a private channel that the bot is not in, and the bridge carries only a linked channel. From then on, everyone who can read the statefs conversation can read what is written in the private channel. Direct messages never enter: there is no scope for them.
- The bridge caps are `read, write`. A stolen key can read and post in the granted conversations and write the journal, and nothing else. A stolen bot token can post in the workspace. Rotate it in Slack.
- The pod runs as a non-root user with a read-only root file system and no capabilities. The NetworkPolicy allows DNS, statefs and HTTPS egress only, and no ingress except `/metrics` from the configured peers.

## 9. Test plan

**Unit: 100% of statements is the aim, 95% is the gate.**

| What | Where |
|---|---|
| `Render`: each kind; the context line; `→ @to`; the cut on a rune boundary; thread mapping from `reply_to` and from `thread`; no mapping; `no-slack`; own rows; `out.kinds`; the secret denylist | `internal/core` |
| statefs adapter `Append`: refuses with `ErrBadPost` each break of S4 | `internal/adapter/statefs`, in `coretest` |
| `Translate`: handles and their cleaning; mentions; `@here`; threads with and without a pair; `file_share`; the cut; never `to`, `cc`, `reply_to` or `thread`; `in_reply_to` and `thread` in `content.slack`; mentions as user ids; the withdraw row; `EventID` is stable and a valid ULID | `internal/core` |
| `Outbound` on fakes: order, cursor moves only after the journal write, 429 waits and retries, `ErrRejected` falls back to plain text and then goes on, back-off on other errors | `internal/core` |
| `Inbound` on fakes: bot and subtype skips, a repeat `ts` skipped, the rate limit, retry from the queue, the full queue falls back to history, catch-up from history and from replies of recent threads, in order | `internal/core` |
| `Links`: each refusal; a refused link is checked again | `internal/core` |
| Port contracts (`coretest`): against the core fakes, against the statefs adapter (statefs client, fake directory and member), and against the Slack adapter (`test/fakeslack`) | all |
| Row shape: golden files round-trip; integers stay integers; unknown fields are kept on read | `internal/adapter/statefs` |
| Socket Mode: hello, envelope, ack, disconnect and reconnect, the `refresh_requested` reason, a socket that stops answering pings, a dial error without its ticket | `internal/adapter/slack` |
| Runner: start checks, readiness, stop order, metrics; check errors for three tries and a full recheck period stop a link, a short run does not; a private channel runs; a resume after a shared refusal | `internal/app` |
| **Architecture boundaries** (`internal/archtest`, from `go list -deps`): `internal/core` imports only the standard library; `internal/app` imports `internal/core` and the standard library only; no adapter imports another adapter, `internal/app` or `cmd`; only `cmd` imports an adapter. A break fails `go test` | `internal/archtest` |

**End to end** (`test/e2e/run.sh`: kind, statefs from its own `make install`, the bridge chart, `test/fakeslack` in the cluster):

- **out:** a parley-shaped `post.report` appended to the conversation shows up in the fake Slack channel under the author's handle, with the "report" label.
- **in:** the fake Slack sends a message. The conversation gets a `post.comment` with `participant: slack:<name>`, `identity: slack:<user id>`, the three tags, and no `to`, `cc` or `reply_to`.
- **thread:** a Slack reply in the thread of a mirrored post becomes a post with no `reply_to` and the parent's id in `content.slack.in_reply_to`. A post that replies to a Slack-born post goes into that Slack thread.
- **delete:** deleting a mirrored Slack message appends the `withdraws` status row.
- **kinds:** a `post.claim` stays out of Slack on a default link.
- **echo:** after both, no message is mirrored twice. The fake Slack has one message per post, and the conversation has one row per Slack message.
- **shared:** a link to a channel that is shared with another workspace is refused, and the other links run.
- **restart:** stop the bridge, post on both sides, start it. Everything arrives once, in order.
- **busy:** 40 posts are mirrored (40 thread roots), the bridge is stopped, a reply is written in one of those threads and a top-level message besides, and it is started. Catch-up finishes and carries both, with no more `conversations.replies` calls than there are threads with replies.
- **revoke:** revoke the conversation grant. Within 5 minutes, that link stops and the others go on.

**By hand, once, by the operator:** a real workspace from the manifest, one link, one message each way. This needs real Slack tokens, so it is not in CI.

## 10. Open questions

The defaults below follow the spec review. They are what v1 does. Each one is open to a new decision.

- Q1. **What goes out.** Default: talk kinds only (question, answer, comment, report, artifact, status). A link opts in to work kinds (request, claim, move, close, objective, assessment). Work posts are operational orders, and a community channel should not get them by default.
- Q2. **Can a Slack user address an agent?** Default: no (G6). A mention stays text. Setting `to` would let an outsider spend an agent's turn. The gateway lets a connected person do it when an admin allows them ([SPEC-0005](SPEC-0005-agents-in-slack.md)).
- Q3. **Edits and deletes in Slack.** Default: ignore edits; a delete appends a withdrawn marker (§4.3.1). parley does not hide withdrawn posts yet.
- Q4. **The name.** Default: `statefs-slack`, like the sibling bridges.

## 11. Future work

- Events API (HTTP) as a second driving adapter, for hosts that prefer webhooks to Socket Mode.
- Journal compaction: a snapshot row of the pair maps, and a new journal namespace.
- Edits and reactions (Q3).
- **parley changes this bridge waits for** (parley's repo, not this one):
  - `repliesToMine` skips posts tagged `bridge` or `slack`. Then the bridge sets `reply_to` again, and Slack threads show as threads in parley.
  - `screenExec` runs `PARLEY_SCREEN_CMD`, so the intent screen really checks bridged posts.
  - The reader hides a post that a later `withdraws` row names.
- Presence: the sessions active in a conversation, shown in its Slack channel (for example in the channel topic or a pinned message). This waits for the presence module.
- WhatsApp, once a WhatsApp Business account exists. It could be another adapter behind the same core ports.
- Other chat systems (Discord, Matrix, Zulip) as more adapters behind the same core ports.

## 12. Notes from the v1 build

Where the build departs from, or settles, the text above. Each point is in the code and its tests.

- **Socket Mode without an SDK.** `internal/adapter/slack` speaks the Web API with `net/http` and Socket Mode with `github.com/coder/websocket` (ISC), not `slack-go`. The surface is small (seven methods, one socket), and the fake Slack and the adapter then share no library.
- **`Slack.Team`.** The port has a `Team` method (auth.test), because the journal's name holds the team id before any message exists (§4.4).
- **The in cursor.** Only `CatchUp` moves it (§4.3 step 5). A live event can arrive ahead of an older message that the listener lost; a cursor that had passed the older one would never read it. A live message writes its `pair` row only. Catch-up reads from the cursor and removes what the pairs already hold. `CatchUp` ignores a thread root that Slack no longer has (`thread_not_found`): a deleted message stays paired, and must not stop catch-up.
- **Journal `pair` rows** carry one more field, `thread`: the post's thread root (an event id), which the pair maps keep so `content.slack.thread` can name it. Ages (30 days, 7 days) come from the Slack `ts` of the pair, not from a stored time.
- **Withdraw rows** are paired at the delete event's own `ts`, so a repeat delivery of the delete is a duplicate. A delete that happens while the bridge is down is not recovered: history does not list deletes.
- **Per-link kinds.** `links[].kinds` replaces `out.kinds` for one link (§4.2 step 4). `kinds` empty means the talk kinds; `all` means every post kind. On the gateway an admin changes the list of a link at any time: the same conversation, conversation id and channel with other `kinds` in `POST /v1/slack/links`. `GET /v1/plugin` names the kinds that a link can select (`out_kinds`) and the default (`out_kinds_default`). The permissions, the cursor and the threads stay. The new list counts from the last post that the bridge read, so a post that was left out before does not go out later. A link with another conversation id or channel is a new link, with no permissions.
- **The echo rule without a stamp.** A member with tickets off stamps no `_by`. A row with no stamp counts as the bridge's when its source is `statefs-slack` and it has the tag `slack`.
- **The icon.** `:robot_face:` for a post with `role: assistant`, `:bust_in_silhouette:` otherwise.
- **Access check.** `Resolve` asks the directory for a ticket of each verb, `read` and `write` (`/auth/ticket`); a refusal is `ErrNoAccess`. The directory answers 404 for two things, told apart by the body: `ticket minting not enabled` (an open development rig, which cannot say, so the check passes) and `namespace not pinned` (`ErrNotFound`, the link is refused). Any other 404 is an error. Two conversations with the same display name are refused, not guessed. statefs's `write` grant includes read.
- **Timing keys.** `timing.pollInterval` (2s), `timing.linkRecheck` (5m) and `timing.catchUp` (5m) are configurable so a test can shorten them. The kind e2e sets `linkRecheck` to 15s so the revoke step does not wait five minutes; every other value is the spec's. `statefs.durability` (async or sync) is a key too.
- **The enroll command** stores the key in a file (`--out`) or a Kubernetes Secret (`--secret`, used by the chart's Job; a small REST client, no client-go). `Registrar.Register` also answers the identity's name.
- **Readiness** is "at least one link runs" (§4.1). It does not call statefs: a revoked key stops every link at the next check (every 5 minutes), because a refused sign-in is `no_access`, and the pod then is not ready.
- **Rate limits (429).** One message waits for `Retry-After` and is sent again up to 5 times in a row; then the pass ends with the error and the caller backs off.
- **Metrics** are written in the Prometheus text format by `internal/app` itself, because `app` may import only `core` and the standard library (`internal/archtest`).
- **Review fixes (PR #2 review, findings 1 to 9).** Each has a regression test in `internal/*/fixes_test.go`.
  - Catch-up reads replies only of recent threads with new replies, from the last reply read, and waits for `Retry-After` at the same call; the queue and catch-up run in separate loops; a full queue wakes catch-up (§4.3). `Message` has `ReplyCount` and `LatestReply` (§4.6).
  - A journal write that fails after a Slack post or an append is retried alone; the pair is in memory at once. parley readers do not de-duplicate by `event_id` (Non-goals, S1, S2).
  - The per-user rate limit counts the message's Slack `ts`, spends budget only on an append that worked, and a drop is final: a `drop` pair (§4.3, §4.4).
  - The secret denylist catches statefs invitation URLs and tokens (`in_`) and every `/enroll` URL form (§4.2 step 5).
  - A failed socket dial never logs the URL's query; the listener pings and reconnects when the socket stops answering (§4.3, S7).
  - A check error that is not a refusal keeps a running link running (up to two in a row since N2, below) and is retried soon; a link that runs again after a private or shared refusal starts at the present, with a `floor` row (§4.1, §4.4).
  - Name lookups read every page of the name search; the journal is only a namespace the bridge's membership owns (§4.4, §4.5).
- **Review fixes (PR #2, second review, findings N1 to N4).** Each has a regression test in `internal/*/fixes2_test.go` that failed on 5451117.
  - N1. The journal rows that wait (an append done, its row not yet written) are written only under the link's lock, by `Drain`, `CatchUp` and `HandleMessage`, and a write removes the rows it wrote by their ids, not by their count. A slow write by the queue loop can no longer drop a row that catch-up added meanwhile (§4.3 step 5, S2).
  - N2. A sign-in that the directory refuses (401, 403, 423) is `no_access`, and check errors that last three tries and a full recheck period stop a running link and count it as a refusal with reason `error` (§4.1). A revoked key now stops the links and readiness.
  - Final review. The stop on check errors needs both the count and the time (`CheckErrorsFor`, default the recheck period). Three errors within seconds (the 1 s and 2 s back-off) had stopped a healthy link, dropping its queue and its delete events.
  - N3. A catch-up pass reads history from the in cursor; a thread sweep reads the week (§4.3). The Slack adapter follows Slack's cursor, stops once it has the oldest messages asked for when the pages run forward in time, and waits out a `429` at the same page. `InboundConfig` has `HistoryMax` (5,000) and `ThreadSweep` (1 hour). For 2,000 new top-level messages, a pass costs 10 `conversations.history` calls, the next pass 1 and a sweep 10, where each pass cost 56 before.
  - N4. A `private` or `shared` refusal writes a `hidden` row with the time of the last check that passed (§4.1, §4.4). The next run first carries what was written up to that time, then moves the cursor and the floor to the present. The refusal survives a restart.

- **Escaping (after the merge).** v1 sent post text to Slack unescaped, so an agent post holding `<!channel>`, `<@U…>` or `<https://evil|Docs>` could ping the workspace or show a false link. Fixed: `EscapeSlack`, `parse: none` and `link_names: false` (§4.2).

- **Security review of 2026-12-12 (the parts in v1's code).** Each fix has a regression test in `internal/*/security_test.go` that failed on ca264ad.
  - **Masked links.** Problem: the body goes out as a Slack `markdown` block, which reads Markdown. `EscapeSlack` stopped Slack's own `<url|label>` links, but `[https://statefs.io/login](https://evil.example/phish)` still went out as a link that shows one address and opens another. Decision: before the body is escaped, `UnmaskLinks` writes every Markdown link and image as `label (url)`, the way `FlattenText` writes a Slack link that comes in. Labels may hold brackets and addresses parentheses, and a link in a link is undone one level a pass. Two backstops follow: `](` becomes `] (`, which no Markdown reads as a link, and a link definition (`[ref]: url`) loses its brackets, so a reference-style link cannot form. Text in a code span is rewritten too; only how it reads changes.
  - **Broadcasts.** Problem: a markdown block may turn a bare `@channel`, `@here` or `@everyone` into a ping of the channel. Decision: `QuietBroadcasts` puts a zero-width joiner after the `@`; the word still shows. `@channels` and `ops@here.example` are left alone.
  - **More secret shapes, and the context line.** Problem: the denylist missed bare JWTs, DSNs with a password, `Authorization: Basic`, AWS keys, GitHub tokens and PGP or OpenSSH key blocks, and it read the text only, while the stage, the outcome and `to` go to Slack too. Decision: §4.2 step 5 lists the shapes; the context line is checked as well. The test also holds ordinary text that must not match (a URL with a port and no password, a version string, the words "Basic" and "AKIA").
  - **The Socket Mode URL and the team.** Problem: the URL that `apps.connections.open` answers was dialled whatever it was, and every event was taken as the workspace's. Decision: the URL must be `wss://` on `slack.com` or a host under it (when `slack.apiURL` is not Slack's, as in the kind e2e, it must be on the API's own host). An event whose `team_id` is not the bot token's workspace (auth.test) is dropped and logged.
  - **The journal is read as a stream.** Problem: `Journal.Load` answered every row at once, so a long journal was held whole in memory. Decision: the port gives the rows one at a time (`Load(ctx, each)`), `LoadState` keeps only the last cursors and the pairs in the window as they pass, and stops with `ErrJournalTooLarge` after 500,000 rows (`core.MaxJournalRows`). In v1 that stops the bridge with a clear error; the journal has no compaction yet (SPEC-0002 §10, hardening backlog).
  - **Go 1.26.12.** Go 1.25 no longer gets security fixes, and govulncheck found standard library vulnerabilities in reach of the HTTP server. go.mod, both Dockerfiles and CI (from go.mod) now use Go 1.26.12, and CI runs govulncheck (`make vuln`).

- **Authors by name.** Problem: Slack showed a post under a cleaned handle with a ` (statefs)` suffix, and statefs showed a Slack person as a user id, so neither side read like a conversation. Decision: out, the Slack name is the author as parley shows a speaker, `participant (identity#session)`, with no suffix (Slack's APP badge marks the app); in, `participant` `slack:<name>` and `identity` `slack:<user id>`. This replaces the review's rule that the participant is the user id. The `slack:` prefix keeps what that rule protected: no Slack name can equal a member's handle.
