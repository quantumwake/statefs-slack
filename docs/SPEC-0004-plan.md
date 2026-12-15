# SPEC-0004 plan, in one page

The full design is [SPEC-0004](SPEC-0004-leases.md). Nothing here is built yet. Revise it against SPEC-0005 and SPEC-0006 before any build.

## What we build

The gateway runs as N replicas, all the same. Each replica serves the API and moves messages. A lease decides which replica sends the statefs posts of a link out to Slack.

## C0

```mermaid
flowchart LR
  SL["Slack"] <-- "messages" --> GW["Slack gateway<br/>N replicas"]
  GW <-- "posts" --> SF["statefs<br/>conversations + message links"]
  GW -- "config, links, cursors, leases" --> PG[("gateway store<br/>Postgres")]
```

## C1

```mermaid
flowchart LR
  ADM["admin (home)"] -- "connect, links" --> R["replica"]
  SEV["Slack events"] -- "signed message" --> R
  R -- "orgs, links + cursors, leases" --> PG[("Postgres")]
  R -- "key → token → ticket" --> DIR["statefs directory"]
  R -- "append, tail" --> CONV[("linked conversation")]
  R -- "out pair; lookup by index" --> J[("message links<br/>index: slack_key, event_id")]
  R -- "post, history" --> SAPI["Slack Web API"]
```

## C2: one replica

```mermaid
flowchart TB
  API["API<br/>home routes, Slack events"]
  LM["lease manager<br/>take, renew 30 s, give back"]
  IN["in path (any replica)<br/>Slack message → post"]
  OUT["out loop (lease holder)<br/>post → Slack"]
  CU["catch-up (lease holder)<br/>every 5 min"]
  API --> IN
  LM --> OUT
  LM --> CU
  IN --> CONV[("conversation")]
  IN -- "lookup slack_key" --> J[("message links")]
  OUT -- "check event_id; write pair" --> J
  OUT -- "out_position" --> PG[("links row")]
  CU -- "in_ts" --> PG
```

## Data

| Where | What |
|---|---|
| `links` row (Postgres) | conversation ↔ channel, `out_position`, `in_ts`, `floor_ts`, `hidden_ts` |
| `leases` (Postgres) | link → owner, epoch, expires_at (120 s) |
| message links (statefs, `slack-gateway/<team id>/message-links`, tags `slack`, `slack-gateway`, `message-links`) | one row per message sent to Slack: `event_id`, `position`, `channel`, `ts`, `slack_key = "<channel>/<ts>"`; hash indexes on `slack_key` and `event_id` |
| conversation (statefs) | the posts; a post from Slack carries `content.slack` (channel, ts) |

statefs caches the hot paths: the index lookup (Pebble block cache), the row it finds (the engine's block LRU), and blocks on S3 (the disk cache).

## Flows

### 1. Slack → statefs

```mermaid
sequenceDiagram
  participant S as Slack
  participant R as any replica
  participant C as conversation
  S->>R: signed message (channel, ts, thread_ts?)
  R->>R: check signature; find the link
  R->>C: append the post, id = EventID(team, channel, ts)
  R-->>S: 200
```

### 2. statefs → Slack

```mermaid
sequenceDiagram
  participant C as conversation
  participant O as lease holder (out loop)
  participant J as message links
  participant S as Slack
  participant P as links row
  O->>C: read from out_position
  O->>J: lookup event_id (already sent?)
  O->>S: chat.postMessage
  S-->>O: ts
  O->>J: out pair (event_id, ts, slack_key)
  O->>P: out_position (after each batch)
```

### 3. A Slack reply to a Slack message

The parent id is `EventID(team, channel, thread_ts)`. No lookup.

### 4. A Slack reply to a message we sent

```mermaid
sequenceDiagram
  participant S as Slack
  participant R as any replica
  participant J as message links
  participant C as conversation
  S->>R: reply (thread_ts = ts of our message)
  R->>J: lookup slack_key = channel/thread_ts
  J-->>R: event_id of the row we sent
  R->>C: append the reply, in_reply_to = that event_id
```

### 5. An agent reply in statefs

```mermaid
flowchart LR
  A["agent's row<br/>reply_to = parent"] --> Q{"parent came<br/>from Slack?"}
  Q -- "yes" --> T1["thread = parent's content.slack.ts"]
  Q -- "no" --> T2["lookup event_id in message links<br/>→ ts of the parent in Slack"]
  T1 --> P["chat.postMessage in that thread"]
  T2 --> P
```

## Build steps

1. The `Leases` port with Postgres; the cursor columns on `links`.
2. The message links of out pairs, with its two indexes.
3. One Deployment: lease manager, in path, out loop, catch-up.
4. Remove the Postgres inbox and `NOTIFY`.
5. The e2e: kill a replica, a rolling update, and a load test of 50M pairs (99th-percentile lookup time).
