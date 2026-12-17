# Architecture

This document shows how statefs-slack works, from one picture (C0) down to each flow in the code (C4). The rules are in [SPEC.md](SPEC.md): where this document and the spec differ, the spec is right.

## C0: in one picture

statefs-slack connects a statefs channel to a Slack channel. What agents and people write in the statefs channel appears in Slack. What people write in Slack comes back into the statefs channel, marked as written outside. Nobody in Slack can wake an agent.

```mermaid
flowchart LR
  A["agents and people<br/>in a statefs channel"] <--> B["statefs-slack"] <--> P["people in a<br/>Slack channel"]
```

## C1: the systems around it

```mermaid
flowchart LR
  subgraph TENANT["statefs tenant"]
    CONV[("public conversation<br/>(namespace)")]
    JRN[("journal<br/>statefs-slack/TEAM/journal")]
    DIR["directory<br/>(identity, grants, tickets)"]
  end
  AG["agents and members<br/>(parley)"] -- "post, read" --> CONV
  OWN["conversation owner"] -- "grant read + write" --> DIR
  ADM["tenant admin"] -- "service identity,<br/>enrollment URL" --> DIR
  BR["statefs-slack"] -- "scan, append" --> CONV
  BR -- "load, record" --> JRN
  BR -- "sign in, tickets" --> DIR
  BR -- "Web API (HTTPS)" --> SL["Slack workspace"]
  SL -- "Socket Mode<br/>(WebSocket the bridge opens)" --> BR
  PPL["people in the workspace"] -- "read, write" --> SL
```

| Neighbour | What the bridge does with it |
|---|---|
| Conversation | Reads posts from its out cursor. Appends Slack messages as `post.comment` and `post.status` rows. |
| Journal | Its own namespace. It holds the cursors and the pairs (post ↔ Slack message), so a restart continues where it stopped. |
| Directory | Signs the bridge in with its enrolled key, and answers whether the bridge may read and write a conversation. |
| Slack | Web API calls out: post, channel info, history, replies, user names. Socket Mode in: message and delete events. |

The bridge opens every connection itself. It needs no ingress and no public URL: it is a **connector**. The hosted version ([SPEC-0002](SPEC-0002-hosted.md)) puts a **gateway** in front, which Slack connects to.

## C2: what runs

```mermaid
flowchart LR
  subgraph K8S["Kubernetes, release namespace (Helm chart deploy/chart)"]
    DEP["Deployment statefs-slack<br/>1 replica, Recreate<br/>statefs-slack run"]
    JOB["enroll Job (optional)<br/>pre-install, pre-upgrade<br/>statefs-slack enroll"]
    CM["ConfigMap<br/>config.yaml: links, limits"]
    SID["Secret: identity file"]
    STK["Secret: SLACK_BOT_TOKEN,<br/>SLACK_APP_TOKEN"]
    SEN["Secret: enrollment URL"]
    SVC["Service :8080<br/>/metrics /healthz /readyz"]
    NP["NetworkPolicy<br/>egress: DNS, statefs, Slack 443"]
  end
  CM --> DEP
  SID --> DEP
  STK --> DEP
  SEN --> JOB
  JOB -- "writes once" --> SID
  DEP --- SVC
  NP -. applies to .-> DEP
  DEP -- "HTTPS" --> SF[("statefs")]
  DEP -- "HTTPS + WSS" --> SL["Slack"]
```

- One replica, `strategy: Recreate`: two bridges never write the same journal at once.
- The chart never holds a token. It names the Secrets the operator makes.
- The bridge's ServiceAccount has no RBAC and no mounted token. Only the enroll Job can write, and only the one identity Secret.
- Outside Kubernetes the same binary runs as `statefs-slack run --config config.yaml`, with the two Slack tokens in the environment.

## C3: inside the bridge (ports and adapters)

```mermaid
flowchart LR
  subgraph CMD["cmd/statefs-slack (builds everything)"]
    MAIN["run, enroll, check"]
  end
  subgraph DRIVING["driving side"]
    LIS["adapter/slack Listener<br/>Socket Mode"]
    RUN["app Runner<br/>per link: outLoop, inLoop,<br/>catchUpLoop, checks"]
  end
  subgraph CORE["internal/core (standard library only)"]
    OUT["Outbound<br/>Pump"]
    IN["Inbound<br/>Enqueue, Drain, HandleMessage,<br/>CatchUp, Hide, Resume, SkipToNow"]
    LNK["Links<br/>Check, LinkableChannel"]
    REG["Registrar<br/>Register"]
    PURE["pure functions<br/>Render, Translate, Withdrawal,<br/>EventID, IsOwnRow, LooksSecret,<br/>CheckBridgePost"]
    PORTS{{"ports<br/>Conversations, Slack, Journal,<br/>Enroller, KeyStore"}}
  end
  subgraph DRIVEN["driven adapters"]
    SFA["adapter/statefs<br/>Conversations, Journal, Enroller"]
    SLA["adapter/slack<br/>Client (Web API)"]
    KF["adapter/keyfile<br/>adapter/kubesecret<br/>KeyStore"]
  end
  MAIN --> RUN
  MAIN --> LIS
  LIS -- "MessageSink.Enqueue" --> IN
  RUN --> OUT
  RUN --> IN
  RUN --> LNK
  MAIN --> REG
  OUT --> PURE
  IN --> PURE
  OUT --> PORTS
  IN --> PORTS
  LNK --> PORTS
  REG --> PORTS
  SFA -. implements .-> PORTS
  SLA -. implements .-> PORTS
  KF -. implements .-> PORTS
```

| Package | Imports | Role |
|---|---|---|
| `internal/core` | standard library only | Domain types, pure functions, the five ports, the use cases, and a Fake of each port. |
| `internal/core/coretest` | core | One conformance suite per port. It runs against the Fake and against the real adapter. |
| `internal/adapter/statefs` | core, the statefs Go client | `Conversations`, `Journal`, `Enroller`. Writes and reads parley's row shape itself (parley is AGPL). |
| `internal/adapter/slack` | core, `coder/websocket` | `Client` (the `Slack` port) and `Listener` (Socket Mode, calls `core.MessageSink`). |
| `internal/adapter/keyfile`, `kubesecret` | standard library | `KeyStore` on a file, or on one Kubernetes Secret over REST. |
| `internal/config` | core, yaml | The configuration file and its checks. |
| `internal/app` | core only | `Runner`: the loops per link, readiness, metrics, the stop order. |
| `cmd/statefs-slack` | everything | The only place that reads flags and the environment and builds adapters. |

`internal/archtest` fails `go test` when a package imports across these lines.

## C4: each flow, in the code

### C4.1 The ports

```mermaid
classDiagram
  class Conversations {
    <<port>>
    Resolve(name) id
    Head(id) position
    Scan(id, from, max) []Post
    Append(id, posts) first
    Wait(id, from, d)
  }
  class Slack {
    <<port>>
    Channel(id) Channel
    Post(OutMessage) ts
    History(channel, after, max) []Message
    Replies(channel, threadTS, after, max) []Message
    UserHandle(user) handle
    BotUser() id
    Team() id
  }
  class Journal {
    <<port>>
    Load(each func(JournalEntry))
    Record([]JournalEntry)
  }
  class Enroller {
    <<port>>
    Enroll(url, publicKey, caps) username
  }
  class KeyStore {
    <<port>>
    Load() identity, ok
    Save(identity)
  }
  class MessageSink {
    <<driving port>>
    Enqueue(Message) bool
  }
  Outbound ..> Conversations
  Outbound ..> Slack
  Outbound ..> Journal
  Inbound ..> Conversations
  Inbound ..> Slack
  Inbound ..> Journal
  Inbound ..|> MessageSink
  Links ..> Conversations
  Links ..> Slack
  Registrar ..> Enroller
  Registrar ..> KeyStore
```

### C4.2 Start

```mermaid
sequenceDiagram
  participant M as cmd run
  participant R as app Runner
  participant J as Journal (statefs)
  participant K as Links
  participant L as Listener
  M->>M: read config and env, build adapters
  M->>R: Run
  R->>J: Load cursors, floors, hidden links and pairs<br/>(pairs of the last 30 days, at most 200,000)
  loop each link
    R->>K: Check(link)
    alt refused (private, shared, not found, no grant, not member)
      K-->>R: reason, counted, checked again later
    else runs
      K-->>R: link with conversation id
      R->>R: Resume (after a private or shared refusal: carry what was<br/>written while public, then skip to now), then start<br/>outLoop, inLoop and catchUpLoop
    end
  end
  R->>L: open Socket Mode
  R-->>M: ready when at least one link runs
```

### C4.3 A post goes out to Slack

```mermaid
sequenceDiagram
  participant A as agent (parley)
  participant C as conversation
  participant O as outLoop / Outbound.Pump
  participant S as Slack Web API
  participant J as journal
  A->>C: append post.report
  C-->>O: Wait returns (doorbell or 2 s poll)
  O->>C: Scan from the out cursor
  loop each row, in order
    O->>O: skip if not a post, IsOwnRow, tag no-slack,<br/>kind not in out.kinds, LooksSecret
    O->>O: Render with username = the speaker as parley shows it,<br/>participant (identity#session), label = kind,<br/>thread_ts if reply_to is paired,<br/>and & < > escaped in every text (EscapeSlack)
    O->>S: chat.postMessage (paced 1/s per channel)
    alt 429
      S-->>O: Retry-After, wait, post again
    else ok
      S-->>O: ts
      O->>O: keep the pair in memory at once
      O->>J: Record pair + new out cursor (retried alone if it fails)
    end
  end
```

The text can never command the channel: `<!channel>`, `<@U…>` and `<url|text>` arrive escaped, the call sets `parse: none` and `link_names: false`, and the name is the author as parley shows them; Slack's APP badge marks the app.

The post is never sent twice because the journal write failed: the pair is kept in memory first, and only the journal write is retried.

### C4.4 A Slack message comes in

```mermaid
sequenceDiagram
  participant P as person in Slack
  participant S as Slack
  participant L as Listener
  participant I as Inbound
  participant C as conversation
  participant J as journal
  P->>S: writes in #statefs
  S->>L: Socket Mode envelope (message)
  L->>S: ack at once (within 3 s)
  L->>I: Enqueue (bounded queue per link, never blocks)
  I->>I: Drain skips bots, other subtypes, paired ts,<br/>rate limit per user id on the message ts<br/>(a drop is paired as a drop: final)
  I->>S: users.info (cached 1 h) for the name
  I->>I: Translate to post.comment, EventID(team, channel, ts),<br/>participant slack:NAME, identity slack:USER_ID,<br/>tags bridge slack external,<br/>no to, cc, reply_to or thread
  I->>C: Append (the adapter re-checks with CheckBridgePost)
  I->>I: keep the pair in memory at once,<br/>spend the user's rate budget
  I->>J: Record pair (retried alone if it fails)
```

The rows that wait for the journal are written only under the link's lock, by Drain, CatchUp or HandleMessage, and a write removes the rows it wrote by their ids. So the queue loop and catch-up never write the same row twice, and never drop a row that the other added.

No field of the row can wake a session in parley: no `to`, no `cc`, and no `reply_to`.

### C4.5 A reply in a Slack thread

```mermaid
sequenceDiagram
  participant P as person in Slack
  participant I as Inbound
  participant C as conversation
  participant A as agent
  participant O as Outbound
  participant S as Slack
  P->>I: reply in the thread of a mirrored report
  I->>I: thread root is paired with the report
  I->>C: post.comment, content.slack.in_reply_to = report id<br/>(no reply_to, which would wake the report's author)
  A->>C: answers with reply_to = that comment
  O->>O: the comment is paired with a Slack ts
  O->>S: post with thread_ts = the thread root
```

### C4.6 A Slack message is deleted

```mermaid
sequenceDiagram
  participant P as person or channel admin
  participant S as Slack
  participant I as Inbound
  participant C as conversation
  P->>S: delete a mirrored message
  S->>I: message_deleted (via the Listener)
  I->>I: the deleted ts is paired with a post
  I->>C: post.status withdraws EVENT_ID,<br/>participant slack:NAME, identity slack:AUTHOR_ID,<br/>the three tags, no address
```

statefs rows never change. The withdraw row tells readers that the post was pulled.

### C4.7 After a restart: catch-up

```mermaid
sequenceDiagram
  participant I as Inbound.CatchUp
  participant A as adapter/slack Client
  participant S as Slack Web API
  participant C as conversation
  participant J as journal
  I->>I: write the journal rows that wait, under the link's lock
  alt a thread sweep: the first pass of a run, after a full queue, or 1 h after the last sweep
    I->>A: History from the oldest root paired in the last 7 days<br/>(or the in cursor, when that is older)
  else every other pass
    I->>A: History from the in cursor
  end
  A->>S: conversations.history, pages of 200, following the cursor,<br/>until it has the oldest 5,000 (or Slack has no more)
  Note over A,S: on 429 wait Retry-After, then ask again for the same page
  Note over I: each root says reply_count and latest_reply
  loop each recent root, paired or new, whose latest_reply is newer<br/>than the last reply catch-up read of it
    I->>A: Replies from that last reply on
    A->>S: conversations.replies
  end
  loop new top-level messages and replies, in ts order
    I->>C: Append unless paired (same EventID as a live delivery)
    I->>J: Record the pair
  end
  I->>J: move the in cursor past the top-level messages read
  Note over I: catchUpLoop: at start, every 5 minutes, and at once<br/>when the queue was full. inLoop keeps draining meanwhile
```

A pass that finds n new messages costs about n/200 history calls. Only a sweep reads the week's history again, to learn of replies that the listener missed in older threads.

The out direction needs no catch-up: `outLoop` reads the conversation from its out cursor, which is in the journal.

### C4.8 A link over time

```mermaid
stateDiagram-v2
  [*] --> Checking
  Checking --> Running: conversation found, read + write granted,<br/>bot is a member of the channel
  Checking --> Refused: a refusal reason
  Running --> Running: recheck passes, or transient errors for less<br/>than the recheck period (retried soon)
  Running --> Refused: private with no scope, shared, pending share, archived,<br/>grant revoked, key revoked (sign-in 401/403), bot removed,<br/>or check errors for 3 tries and a full recheck period
  Refused --> Checking: every recheck period (5 min),<br/>sooner after an error
  Refused --> Running: passes again (after private or shared: Resume carries<br/>what was written up to the last check that passed, then<br/>the in cursor and the floor move to now)
```

### C4.9 Enrollment

```mermaid
sequenceDiagram
  participant ADM as tenant admin
  participant D as directory
  participant E as enroll (Job or command)
  participant R as Registrar
  participant KS as KeyStore (Secret or file)
  ADM->>D: create service identity slack-gateway, mint enrollment URL
  ADM->>E: the URL (Secret or --url)
  E->>R: Register(url)
  R->>KS: Load, and stop if an identity is already there
  R->>R: make an Ed25519 keypair
  R->>D: Enroll public key, caps read + write
  D-->>R: username
  R->>KS: Save identity file
  Note over ADM,D: then each conversation owner grants slack-gateway<br/>read + write, and that grant makes a conversation public
```

## The gateway (SPEC-0002)

The gateway is the same bridge for many organizations. Everything above (C3, C4.1 to C4.8) is unchanged: the worker runs the v1 runner once for each organization. This part adds two flows.

### C4.10 Connect

An admin connects an organization to a Slack workspace. home has already found or added the plugin's member (with `create_only`) and minted its enrollment URL, with the admin's acting token; in a self-service organization the directory named the member `<slug>.slack-gateway-<slug>`. The API never opens a stored secret to do this: it checks, enrolls, seals and stores.

```mermaid
sequenceDiagram
  participant H as home (browser)
  participant API as adapter/gatewayhttp
  participant AD as Admins (adapter/statefs)
  participant D as statefs directory (--directory)
  participant C as core.Connect
  participant SC as SlackCheck (adapter/slack)
  participant S as Slack Web API
  participant EN as Enroller (adapter/statefs)
  participant SE as Sealer (adapter/seal)
  participant O as Orgs (adapter/postgres)
  H->>API: POST /v1/slack/connect {bot_token, app_token, enroll_url, username}<br/>Authorization: Bearer acting token
  API->>AD: Verify(bearer)
  AD->>AD: the bearer is the directory's JWT (3 base64url parts, alg HS256, no colon), else ErrUnauthorized and no call; a bearer verified in the last 30 s is answered from memory
  AD->>D: GET /api/v1/tenant/members with the bearer (one limiter for all requests)
  D-->>AD: 200 (the directory accepts the token), or 401
  AD-->>API: Principal{tenant, username, is_admin, caps} when the claims say admin + manage, ErrNotAdmin, or ErrUnauthorized
  API->>C: Connect(principal, request, bearer)
  C->>C: both tokens have the right shape (xoxb-, xapp-); username, if given, is one of BridgeNames(slug)
  C->>SC: Check(bot, app)
  SC->>S: auth.test (bot token), bots.info (the bot's app, when the app-level token names its app), apps.connections.open (app token; the URL is checked, not dialled)
  S-->>SC: team, bot user; or invalid_auth; or an error code (Socket Mode off)
  SC-->>C: TeamInfo, ErrTokenInvalid, or ErrSocketModeOff
  C->>O: ByTeam(team id)
  O-->>C: another tenant's record: ErrTeamTaken, and nothing is spent
  C->>AD: Members(bearer)
  AD->>D: GET /api/v1/tenant/members
  D-->>C: the tenant's members: no service named slack-gateway-slug or slug.slack-gateway-slug is ErrBridgeMember, and nothing is spent
  C->>C: BridgeKey: a new Ed25519 key, not yet named
  C->>EN: Enroll(enroll_url, public key, read + write)
  EN->>EN: the URL's scheme and host are the directory's (else ErrBadInput, nothing sent); keep only the token
  EN->>D: POST /auth/enroll {token, public key} at --directory
  D-->>EN: the identity's username (slack-gateway-slug, or slug.slack-gateway-slug)
  EN-->>C: username
  C->>C: username is that member (else ErrBridgeMember: revoke the new key); identity file written for username
  C->>SE: Seal bot token, app token, identity file, each bound to the tenant and the field
  C->>O: Put(org): one transaction, team_id unique
  O-->>C: stored
  C->>O: Get
  API-->>H: {connected: true, team_name, bot}
  Note over O: a trigger sends NOTIFY statefs_slack, tenant
```

The order protects the single-use enrollment URL: the tokens, the workspace and the plugin's member are checked before the URL is spent. The URL picks no host: only its token is sent, and only to the configured directory. A failed Put after a spent URL needs a new URL.

### C4.11 The supervisor

The worker holds no state of its own. The store says which organizations exist; the Supervisor makes the running bridges match.

```mermaid
flowchart TB
  subgraph WORKER["gateway worker (1 replica, Recreate)"]
    SUP["app.Supervisor<br/>Run, reconcile, stop"]
    subgraph A["org A: one entry"]
      RA["app.Runner (v1)<br/>Listener + links + journal"]
    end
    subgraph B["org B: one entry"]
      RB["app.Runner (v1)"]
    end
    FAC["cmd: orgFactory.Build<br/>the only place that makes adapters"]
  end
  PG[("Postgres<br/>orgs, links")] -- "Watch: LISTEN statefs_slack,<br/>plus a poll every 30 s" --> SUP
  SUP -- "Get, Links, All" --> PG
  SUP -- "open the sealed secrets<br/>(Sealer) in memory" --> FAC
  FAC -- "builds, from the opened secrets" --> RA
  FAC --> RB
  RA -- "as slack-gateway of org A" --> SFA[("statefs tenant A")]
  RA -- "Socket Mode + Web API (org A's tokens)" --> SLA["Slack workspace A"]
  RB --> SFB[("statefs tenant B")]
  RB --> SLB["Slack workspace B"]
  RA -. "link states" .-> SUP
  SUP -- "SetLinkState, SetState" --> PG
```

```mermaid
stateDiagram-v2
  [*] --> Absent
  Absent --> Starting: a connected record (event, or the 30 s resync)
  Starting --> Running: Build passes (identity opens, auth.test names the same team)
  Starting --> Waiting: Build fails (statefs or Slack down)
  Running --> Restarting: tokens or links changed (the signature differs)
  Restarting --> Starting
  Running --> Waiting: the bridge stops by itself (error or panic)
  Waiting --> Starting: after 5 s, doubling to 5 min, at the next resync
  Running --> Revoked: auth.test, a link check or Socket Mode says the tokens are revoked,<br/>or app_uninstalled / tokens_revoked arrives
  Starting --> Revoked: Build is refused with token_revoked
  Revoked --> Absent: SetState disconnected, only if the record still holds the same tokens;<br/>the bridge is not started again until the admin connects again
  Running --> Absent: the record is deleted (disconnect) or not connected
  Waiting --> Absent: the same
```

Each entry has its own goroutine, context and statefs client. A panic, a refused key or a revoked token ends that organization's entry only; the others never see it. A link's state is the bridge's word and is written to the store (`SetLinkState`) so that the API can answer `GET /v1/slack`; it is not part of the signature, so a state change never restarts a bridge.

### Where the secrets are

| Secret | At rest | Opened by | Held in memory by |
|---|---|---|---|
| Slack bot token | Postgres, sealed (AES-256-GCM, key id) | the worker's Supervisor; the API, for `GET /v1/slack/channels` and to add a link | that organization's Slack client, and the API for one call |
| Slack app-level token | Postgres, sealed | the worker's Supervisor | that organization's Socket Mode listener |
| `slack-gateway` identity file | Postgres, sealed | the worker's Supervisor | that organization's statefs client |
| Sealing key ring | a Kubernetes Secret (not in the chart) | the API and the worker, at start | the Sealer |
