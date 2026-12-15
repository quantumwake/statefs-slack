# SPEC-0004: every replica works, one lease per link

| | |
|---|---|
| Status | Draft. Not built. Kept for the design; before any build, revise it against [SPEC-0005](SPEC-0005-agents-in-slack.md) and [SPEC-0006](SPEC-0006-approval-gates.md), which changed the inbound path (people, `/statefs ask`, Approve, the inbox rows they use). |
| Builds on | [SPEC-0002](SPEC-0002-hosted.md) (the gateway), [SPEC-0003](SPEC-0003-add-to-slack.md) (Add to Slack), [services-and-data.md](services-and-data.md) (the gateway as built) |

## Summary

Today the gateway has two kinds of process: the API (2 copies) and one worker. Slack events go from the API to the worker through a Postgres table (the inbox) and a Postgres `NOTIFY`. The worker runs every link of every organization.

This spec changes three things:

1. **Every replica is the same.** Each replica serves the API and runs bridge work. There is no separate worker.
2. **One lease per link.** A link is one statefs namespace paired with one Slack channel. A replica works a link only while it holds the link's lease. A large organization's links spread over all the replicas.
3. **A Slack message goes straight into the linked namespace.** The replica that gets the Slack event writes the post into the linked statefs conversation, then answers Slack. There is no inbox: not in Postgres, not in statefs. Each org has one journal namespace that holds only the out pairs (§4). The cursors are on the link row in the store. Postgres (or later etcd or DynamoDB) keeps only the configuration and the leases. It is not a message bus.

What does not change: the API routes, the page in home, Add to Slack, the mirror rules (SPEC.md §4), the sealing of secrets, and slack-bridge's key and sign-in.

## 1. Why

- **The worker is a single point of failure.** It is one copy, deployed with `Recreate`. While it restarts, no link runs.
- **One worker runs everything.** A large organization, or many organizations, cannot spread over more processes.
- **Postgres carries messages.** The inbox and `NOTIFY` make the database part of the message path. A store such as etcd or DynamoDB has no `NOTIFY`, so the design would not move to one.

## 2. Shape

### C0: in one picture

```mermaid
flowchart LR
  SL["Slack"] <-- "messages, both ways" --> GW["statefs Slack gateway<br/>N replicas, all the same"]
  GW <-- "posts, both ways" --> SF["statefs"]
  GW -- "config and leases only" --> ST[("store")]
```

### C1: the systems

```mermaid
flowchart LR
  ADM["admin (home)"] -- "HTTPS + admin token" --> R
  SEV["Slack Events"] -- "signed POST /slack/events" --> R
  subgraph GW["gateway: replicas 1..N"]
    R["replica<br/>API + bridge work"]
  end
  R -- "orgs, links, installs, leases" --> ST[("store<br/>Postgres now;<br/>etcd or DynamoDB later")]
  R -- "slack-bridge's key → token → ticket → route" --> DIR["statefs directory"]
  R -- "append and live tail:<br/>conversations, journals" --> MEM["statefs member nodes"]
  R -- "bot token: post, history, join" --> SAPI["Slack Web API"]
```

### C2: inside one replica

```mermaid
flowchart TB
  API["API<br/>home routes, Add to Slack,<br/>Slack events"]
  LM["lease manager<br/>takes free links, renews its own,<br/>gives them back on stop"]
  subgraph links["one bridge per link that this replica holds"]
    OUT["out loop<br/>conversation → Slack"]
    CU["catch-up loop<br/>Slack history → conversation"]
  end
  CACHE["per-org cache<br/>unsealed bot token,<br/>slack-bridge's token and tickets"]
  API -- "a Slack event: append the post" --> CONV[("statefs: the linked conversation")]
  LM -- "start / stop" --> links
  links --> CACHE
  API --> CACHE
```

## 3. Leases

A lease is a record in the store: `(tenant, conversation) → owner, epoch, expires_at`. There is one lease for each link.

| Setting | Default | Rule |
|---|---|---|
| Lease time | 120 s | |
| Renew every | 30 s | At most a third of the lease time, so one or two failed renewals (a short store outage) do not lose the lease. |
| Self-stop | 100 s | A replica that could not renew stops the link before the lease ends. |
| Look for free links | every 30 s | And at once when the replica starts. |

- **The store's clock decides.** `expires_at` is set and compared with the store's own time (Postgres `now()`, etcd's lease TTL, a DynamoDB condition). A replica's clock is never used, so clock skew between replicas does not matter.
- **Take.** A replica takes a link with one conditional write: the lease is free, or it has expired. The write adds 1 to `epoch`.
- **Renew.** A replica renews **all** of its leases in one write every 30 s. It does not write once per lease.
- **Give back.** On a clean stop (a deploy, a scale-down), the replica stops its links, then deletes its leases. Another replica takes them at its next look, within 30 s.
- **Crash.** The leases of a replica that crashed expire after at most 120 s. Then another replica takes them. Nothing is lost: Slack messages still go in through any live replica (they do not need the lease), and statefs posts wait after `out_position` on the link row.
- **Fair share.** A replica takes at most `ceil(links / replicas) + 1` links, so a new replica gets work. The count of replicas is the count of live renewers in the store.
- **A link that changes.** When an admin removes a link, the store deletes its lease, and the owner stops the link at its next renewal. When the org is paused or disconnected, each owner stops its links at the next renewal.

### A replica that froze

A replica can freeze (a long pause, a network split) and then wake up after its lease has expired. Another replica may own the link by then.

- Each replica stops a link at 100 s without a renewal, so after a normal freeze it does not write.
- A freeze that starts in the middle of a write can still let one late write through. The effect is a message posted twice, or a journal row written twice. It is not a loss.
- The full fix is a fencing check in statefs: "append only if the lease epoch is still N". statefs does not have it (its leases are internal to the member nodes). This spec does not need it. If it is ever needed, it is an engine feature with an RFC of its own.

## 4. Messages

### Who writes what

| Namespace | Who writes | What |
|---|---|---|
| the linked conversation | **any replica** (a post from Slack); statefs users | the posts |
| `slack-gateway/<team id>/message-links` | the owner of each link (any replica) | **only the out pairs**: this post went out as that Slack message. Indexed by `slack_key` and `event_id` (see "Threads"). |

### Message links (the journal)

- **Name and tags.** Display name `slack-gateway/<team id>/message-links`. Scope `{"source": "slack-gateway", "kind": "message-links", "tags": ["slack", "slack-gateway", "message-links"]}`. slack-bridge owns it. (The member name `slack-bridge` stays; a rename to `slack-gateway` is a separate change.)
- **One row per message that went out to Slack**, written when Slack answers with the `ts`. The row links the Slack `ts` to **the row that was sent** (its `event_id` and position), not to its parent. Fields: `event_id`, `position`, `conversation`, `channel`, `ts`, `slack_key = "<channel>/<ts>"`.
- **Two hash indexes:**
  - `slack_key`: a Slack reply to a message that went out finds its statefs row (Threads, case B).
  - `event_id`: a statefs reply finds the Slack thread of its parent, and the out loop checks "did this row already go out?" before it posts.
- **No reads at start.** A replica looks up one row for each request that needs it. The journal can grow to tens of millions of rows; the start time and the memory do not change.
- **One journal per org.** Its rows do not depend on each other, so the owners of different links (different replicas) append to it at the same time.
- **No row for a message that came in.** Its `event_id` is made from team, channel and ts (`core.EventID`), and `content.slack` holds the channel and the ts. **No cursor rows, no floor or hidden rows**: they are on the link row in the store (§5).
- **Retention:** keep all rows for now. Later, rows older than N months can go; a reply to a message that old then goes in without `in_reply_to`.
- The v1 bridge (one workspace, no gateway) keeps today's journal (SPEC.md §4.4). No organization uses the gateway yet, so there is nothing to move.

**The conversation is the record of what came in.** So nothing else has to say "this Slack message is in".

### Loops

The tags stop a loop both ways, as today:

- **Out.** A post that slack-bridge wrote (a Slack message that came in) never goes to Slack (`core.IsOwnRow`).
- **In.** Slack sends our own `chat.postMessage` back as an event with a `bot_id`. An event with a bot id, or from our bot user, is dropped (`core.Inbound`).

### A Slack message comes in

```mermaid
sequenceDiagram
  participant S as Slack
  participant R as any replica
  participant C as the linked conversation (statefs)
  S->>R: POST /slack/events (signed)
  R->>R: check the signature and the time; find the org by team_id and the link by channel
  R->>R: per-user limit; author's name; thread parent
  R->>C: is this event id in the recent rows? (from the link's in position)
  R->>C: no: append the post (event id from team/channel/ts)
  R-->>S: 200
```

- **Any replica writes.** The receiving replica does not need the link's lease. It needs the org's tokens, which it keeps warm (§6).
- **Answer Slack in time.** The replica answers Slack when the append is done, or after 2 s, whichever comes first. If it answered first, it still finishes the append. If it crashes before that, catch-up brings the message in (below). We measure the append time (§9 step 5); a warm append is expected to be far below 2 s.
- **A message written twice.** parley readers do **not** drop a repeated event id (SPEC.md S2), so a repeat shows twice. Each writer checks first: it reads the conversation's rows from a recent position (the newest Slack post it knows, at most the last 10 min) and does not append an event id that is already there. Two writes of one message can still pass that check only when they run at the same moment. That needs a Slack retry while the first write is still in progress, and Slack retries only when it gets no answer in 3 s; the replica answers in at most 2 s (above). So a repeat is rare, and it is visible, not lost. The full fix is an "append only if this event id is new" check in statefs, the same kind of engine feature as the fencing check of §3.
- **A delete.** The withdrawal names the deleted post by the same computed event id. Any replica can write it.
- **A thread reply.** Its parent is found by Slack's `thread_ts`. See "Threads" below.
- **The per-user limit** is counted in each replica. With N replicas, a user can send up to N times the limit in a minute in the worst case. This is a guard against floods, not a quota, so this is enough.
- **No link.** An event for a channel with no running link, or for an unknown team, is dropped, as today.

### Threads

A reply in a Slack thread names its parent only by Slack's timestamp, `thread_ts`. The post of the reply must carry the parent's **statefs event id** in `content.slack.in_reply_to`. There are two cases.

**Case A: the parent was written in Slack.**

1. Alice posts in `#support` (channel C1, team T1). Slack gives it ts `1734051000.000100`.
2. Its post has event id `EventID(T1, C1, 1734051000.000100)` (§4, "Who writes what").
3. Bob replies in the thread. His event carries T1, C1 and `thread_ts 1734051000.000100`.
4. Any replica computes the same id from these three values. There is no lookup.

C0, case A:

```mermaid
flowchart LR
  B["Bob replies in Slack<br/>(thread_ts = Alice's ts)"] --> R["any replica<br/>computes the parent id"]
  R --> C["statefs conversation<br/>the reply, in_reply_to = Alice's post"]
```

C1, case A:

```mermaid
flowchart LR
  SL["Slack"] -- "1 signed event: team T1, channel C1,<br/>ts of the reply, thread_ts = 1734051000.000100" --> R["any replica"]
  R -- "2 parent id = EventID(T1, C1, thread_ts)<br/>(no call)" --> R
  R -- "3 append the reply<br/>in_reply_to = parent id" --> CONV[("linked conversation")]
```

C2, case A (inside the replica):

```mermaid
flowchart LR
  EV["events handler<br/>signature, time, team → org,<br/>channel → link"] --> TR["translate<br/>(core.Inbound)"]
  TR -- "thread_ts" --> ID["core.EventID<br/>(team, channel, thread_ts)"]
  ID -- "parent id" --> TR
  TR --> DUP["duplicate check<br/>(recent rows)"]
  DUP --> APP["statefs append<br/>(warm token and ticket)"]
```

**Case B: the parent was written in statefs.**

1. An agent posts in statefs. Its event id is a ULID, for example `01M9Q0…`. It has no relation to Slack.
2. The out loop posts it to Slack. Slack answers with a new ts, `1734051234.000200`.
3. Bob replies in the thread. His event carries `thread_ts 1734051234.000200`.
4. No formula gives `01M9Q0…` from that ts. The link "C1 ts `1734051234.000200` is post `01M9Q0…`" exists only after step 2, and a post cannot be changed. So the out loop writes it as a row of its own: the **out pair**, in the org's message links.

C0, case B:

```mermaid
flowchart LR
  A["an agent posts in statefs"] --> O["the link's owner<br/>posts it to Slack, records the pair"]
  O --> S["Slack message<br/>ts 1734051234.000200"]
  S --> B["Bob replies in Slack"]
  B --> R["any replica<br/>finds the parent by the pair"]
  R --> C["statefs conversation<br/>the reply, in_reply_to = the agent's post"]
```

C1, case B:

```mermaid
flowchart LR
  CONV[("linked conversation")] -- "1 the agent's post 01M9Q0…<br/>(live tail)" --> OWN["the link's owner<br/>(holds the lease)"]
  OWN -- "2 chat.postMessage" --> SL["Slack"]
  SL -- "3 ts 1734051234.000200" --> OWN
  OWN -- "4 out pair: event_id 01M9Q0…,<br/>slack_key C1/1734051234.000200" --> J[("org's message links<br/>index: slack_key")]
  SL -- "5 signed event: Bob's reply,<br/>thread_ts 1734051234.000200" --> R["any replica"]
  R -- "6 Lookup slack_key = C1/1734051234.000200" --> J
  J -- "7 event_id 01M9Q0…" --> R
  R -- "8 append the reply<br/>in_reply_to = 01M9Q0…" --> CONV
```

C2, case B (inside the replicas):

```mermaid
flowchart TB
  subgraph owner["the link's owner"]
    OUT["out loop<br/>(core.Outbound)"] --> POST["Slack client<br/>chat.postMessage"]
    POST -- "ts" --> PAIR["journal writer<br/>out pair"]
  end
  subgraph any["any replica"]
    EV["events handler"] --> TR["translate<br/>(core.Inbound)"]
    TR -- "thread_ts not from Slack-made id" --> LK["pair lookup<br/>Lookup(journal, slack_key)"]
    LK -- "event_id, or none after one retry" --> TR
    TR --> DUP["duplicate check"] --> APP["statefs append"]
  end
  PAIR --> J[("journal + index slack_key")]
  LK --> J
```

How does a replica know which case it is? It first looks up `slack_key`. A hit is case B. A miss is case A, or a case-B pair that is not written yet. For a miss, it checks whether the conversation holds the computed id (case A). If it does not, it is the race below.

The race, case B:

```mermaid
sequenceDiagram
  participant O as owner (out loop)
  participant S as Slack
  participant R as any replica
  participant J as journal (index)
  O->>S: chat.postMessage
  S-->>O: ts
  S->>R: Bob's reply (very fast)
  R->>J: Lookup slack_key
  J-->>R: nothing yet
  O->>J: out pair
  R->>R: wait 1 s
  R->>J: Lookup slack_key
  J-->>R: event_id 01M9Q0…
  R->>R: in_reply_to = 01M9Q0…
```

**How a replica finds an out pair: a statefs index.** Decision (2026-12-13): the index lookup, not a copy of the journals in each replica's memory. Reason: the index answers the same question with one call, and only when a reply needs it (see the two rejected options below).

- An out pair is a journal row with the top-level fields `event_id` and `slack_key = "<channel>/<ts>"` (for example `C1/1734051234.000200`).
- The journal namespace declares a hash index `slack_key` on that column. slack-bridge owns the journal, so it declares the index itself. (statefs indexes only top-level fields; `slack_key` is top-level.)
- A replica that gets a reply makes the key from the channel and `thread_ts`, calls `Lookup(journal, "slack_key", key)`, reads that one row, and takes its `event_id`.
- Only case B needs the lookup: one call for each reply to a post that went out. No replica follows the journals.
- The index is fed after each durable append, so a pair can be found as soon as its row is written.

**The race of case B.** Bob can reply before the out loop has written the pair (the pair is written just after Slack answers step 2). Then the lookup finds nothing. The replica waits 1 s and looks up once more. If the pair is still not there, it writes the reply without `in_reply_to` and keeps `content.slack.thread_ts`, so the thread is still known from Slack's side.

**The other way.** When a statefs post replies to a post that came from Slack, the out loop needs the parent's Slack ts. The parent post holds it (`content.slack.ts`). There is no lookup.

**Rejected: each replica follows every journal and keeps the pairs in memory.** Each replica would read every journal of every link it may get an event for, and hold all the pairs. The index answers the same question with one call, only when a reply needs it.

**Rejected: Slack message metadata.** `chat.postMessage` can carry `metadata` with the statefs id. But a reply event does not carry its parent's metadata, so each reply needs one more Slack read of the parent. Those reads have Slack's lowest rate limit. The index lookup is cheaper.

**Defaults, to check in the build (§9):**

- **The race:** one wait of 1 s, then one more lookup. The e2e measures how often a fast reply misses its pair. If it is more than rare, the replica waits for a pair of a post that is in flight (the owner marks the post as in flight before it calls Slack).
- **The duplicate check** scans the conversation's recent rows (at most 10 min). No index is declared on the user's namespace. An index on `event_id` there would make it one lookup, but it changes a namespace that slack-bridge does not own; that needs a ruling first.
- **A statefs withdrawal does not change the Slack message** (as today). The `event_id` index would make that possible later.

### A post goes out

The out loop does not change (services-and-data.md, "A post goes out"). It runs only in the replica that holds the link's lease, because it moves `out_position`. Before it posts a row, it checks the `event_id` index; after Slack answers, it writes the out pair.

### Catch-up

Catch-up runs in the link's owner. It reads Slack's history after the newest Slack post that the conversation holds. It writes only the messages whose event id is not in the conversation yet. It skips the last 60 s of history, so it does not race a live write in progress.

Slack limits history reads for the whole app in one workspace, so many owners of one workspace's links can get more `429` answers. Each owner already waits as Slack asks. Each owner starts its 5-min catch-up at a random point in the first 5 min, so the reads of one workspace spread out.

## 5. The store

The store keeps only:

| Record | As today | New |
|---|---|---|
| `orgs` | yes (sealed tokens, sealed identity file, state) | |
| `links` | yes | plus the cursors and the private-window state of the link: `out_position` (the next statefs position to send), `in_ts` (the last Slack ts carried in), `floor_ts` and `hidden_ts` (SPEC.md §4.1) |
| `installs` | yes | |
| `inbox` | **removed** | |
| `leases` | | `(tenant, conversation) → owner, epoch, expires_at` |
| `replicas` | | `replica id → last renewal`, for the fair share |

- **The cursors.** The owner of a link writes `out_position` after each batch, not after each message, and `in_ts` after each catch-up. After a crash the new owner reads a few posts again; the `event_id` index tells it which ones already went out, so nothing goes out twice.
- No inbox, no `NOTIFY` and no `LISTEN`. A replica learns about a new or removed link at its next look (30 s), or at once when the change was made by its own API. The admin sees the link go from `pending` to `running` within about 30 s.
- The store is behind the ports that exist (`Orgs`, `Installs`), plus a new `Leases` port. Each port has a Fake and a conformance suite, run against the Fake and each real adapter. Postgres is the first adapter. etcd (native leases) and DynamoDB (conditional writes with a TTL) are later adapters, with no change to the core.
- **When the store is down:** running links keep running until their self-stop time (100 s), and new installs and link changes wait. A store outage longer than that stops the links until it is back. A highly available store (etcd, DynamoDB, or Postgres with a standby) removes this limit.

## 6. Per-org cache

Each replica keeps, for each org that it serves:

- the bot token, unsealed in memory;
- slack-bridge's acting token (from its key) and its tickets;
- the route of each namespace.

The cache is filled when a replica first needs the org: for a link that it takes, or for a Slack event that it receives. It stays warm while the org has activity (for example, 10 min after the last event), so the next append needs no sign-in, ticket or route. It is never written to disk.

## 7. Deploy

- One Deployment, `slack-gateway`, with N replicas (2 by default) and `RollingUpdate`. The worker Deployment is removed.
- A replica's readiness: the API answers and the store answers. A replica with no links is ready.
- On a rolling update, each old replica gives back its leases as it stops, so links move in less than 30 s.

## 8. Security

No change to the trust model (SPEC-0002 §7, SPEC-0003 §6):

- Slack events are still checked by signature and time before anything is written.
- slack-bridge's identity file is still sealed in the store. Now each replica can unseal it, not only the worker. Each replica already has the seal key (the API seals during installs).
- Message text no longer sits in the gateway's store (the Postgres inbox is removed). It is only in the linked conversation, where it belongs.

## 9. Build order

1. The `Leases` port, its Fake, the conformance suite, and the Postgres adapter.
2. The journal of out pairs with its two indexes, and the cursor columns on `links` (migration 004), with conformance. Catch-up finds what came in from the conversation itself. A load test: 50M out pairs, the 99th-percentile lookup time.
3. The lease manager in `app`, which replaces the Supervisor's per-org Runners with per-link bridges.
4. The API writes the post of a Slack event straight into the linked conversation. Remove the Postgres inbox and the `NOTIFY` triggers (migration 004).
5. One Deployment. The e2e: kill a replica, and check that its links move and that no message is lost (a repeat, if any, has the same event id); a rolling update; two replicas share one org's links. Measure the append time of an event, warm and cold, and report the 99th percentile.

## 10. Open questions

1. **The default replica count.** 2 or 3?
2. **The warm time of the per-org cache.** 10 min after the last event, or as long as the org has a running link?
3. **A statefs conditional append** ("only if the lease epoch is N", "only if this event id is new"). Not needed for this spec (§3, §4). Revisit if repeated posts are seen in practice.
