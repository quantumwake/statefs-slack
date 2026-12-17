# SPEC-0002: the statefs Slack gateway

| | |
|---|---|
| Status | Decided shape (2026-12-12): home → Plugins → Slack, one gateway for every organization, secrets in Postgres. Built (steps 1 to 5 of §9; §10 lists what the build changed). |
| Builds on | [SPEC.md](SPEC.md) (v1: one workspace, run by the operator) |

## Summary

The short version, with the C0 to C2 diagrams, is [gateway-overview.md](gateway-overview.md).

An organization's admin connects Slack from **home**, the statefs.io console, under **Plugins → Slack**. They paste two tokens from their own Slack app, then choose which statefs channels show in which Slack channels. Nothing else: no terminal, no enrollment URL, no Kubernetes Secret. The organization's members do nothing; for them, the Slack channel simply works.

statefs.io runs one **gateway** for every organization. It keeps each organization's secrets in its own Postgres database, sealed, and keeps one Slack connection per organization.

Example. Dana is an admin of `acme`.

1. In home, Dana opens **Plugins → Slack** and clicks **Create the Slack app**. Slack opens with the app already described. Dana clicks **Create**, turns on Socket Mode and the command `/statefs`, and installs it (the steps are on the page).
2. Dana pastes the two tokens into the page and clicks **Connect**. The page says "Connected to acme.slack.com".
3. Dana clicks **Show a channel**, picks the statefs channel `support` and the Slack channel `#support`, and clicks **Show**.
4. `#support` shows one notice. From then on, posts in `support` appear in `#support` under their authors' names, and replies in Slack come back under the repliers' names (SPEC §4.2, §4.3).

Two words, used with care here:

- **connector**: v1. It opens its own connections and nothing connects to it. One install serves one workspace, with its secrets in one Kubernetes Secret.
- **gateway**: this spec. One service for many organizations. home talks to it, and it keeps each organization's secrets in its own store.

## 1. Why v1 is not enough

v1 holds one workspace's secrets (two Slack tokens and one `slack-gateway` key) in one Kubernetes Secret. Each organization would need its own deployment, made by someone with cluster access. The admin's steps are spread over Slack, the statefs console, a terminal and the cluster.

The gateway changes three things and keeps the rest:

| | v1 connector | Gateway |
|---|---|---|
| Who sets it up | an operator, with cluster access | an organization admin, in home |
| Secrets | one Kubernetes Secret per install | one sealed record per organization, in Postgres |
| Organizations | one | many |
| Slack connection | Socket Mode | Socket Mode, one per organization |
| `slack-gateway` | enrolled by hand | made by home with the admin's session; the gateway holds its key |
| Links | config file | made in home, stored in Postgres, changed while running |
| Mirror rules | SPEC §4 | the same code, unchanged |

Socket Mode stays: each organization uses its own Slack app, so the gateway needs no public Slack endpoint, no Slack Marketplace listing and no Slack review.

## 2. Shape

### C0: in one picture

```mermaid
flowchart LR
  A["admin, in home<br/>Plugins → Slack"] -- "tokens, channels" --> G["statefs Slack gateway<br/>(statefs.io)"]
  G <--> C["the organization's<br/>statefs channels"]
  G <--> S["the organization's<br/>Slack workspace"]
```

### C1: the systems

```mermaid
flowchart LR
  ADM["org admin (browser)"] --> HOME["home (user-ui)"]
  HOME -- "acting token:<br/>add member, mint enrollment, grant" --> DIR["statefs directory"]
  HOME -- "acting token:<br/>connect, links (HTTPS)" --> API["gateway API<br/>slack-gw.statefs.io"]
  API --> DB[("gateway Postgres<br/>sealed secrets, links")]
  WRK["gateway worker"] --> DB
  WRK -- "as each org's slack-gateway:<br/>tail, append, journal" --> SF[("statefs.io tenants")]
  WRK -- "Socket Mode + Web API<br/>(the org's own tokens)" --> SL["Slack workspaces"]
  ADM -- "create app, install" --> SL
```

- home is a single-page app. It holds the admin's acting token and calls the directory and the gateway API with it.
- The gateway API is reachable from browsers at one host. It accepts only requests that carry a valid acting token of an admin of the organization they name.
- The worker has no ingress. It is the only part that opens a sealed secret.

### C2: what runs

```mermaid
flowchart LR
  subgraph NS["statefs.io cluster, namespace statefs-slack"]
    API["gateway API<br/>statefs-slack gateway api<br/>(2 replicas)"]
    WRK["gateway worker<br/>statefs-slack gateway worker<br/>(1 replica, Recreate)"]
    PG[("Postgres<br/>statefs_slack")]
    SEAL["Secret: sealing key"]
  end
  ING["ingress slack-gw.statefs.io<br/>(CORS: home only)"] --> API
  API -- "writes sealed records" --> PG
  WRK -- "reads, opens" --> PG
  SEAL --> API
  SEAL --> WRK
  WRK --> SF[("statefs.io")]
  WRK --> SL["Slack"]
```

- **API** checks the admin, checks the Slack tokens, enrolls the org's `slack-gateway` key, seals, and stores. It writes secrets but never sends anything to Slack's chat or to a statefs channel.
- **Worker** runs the v1 connector code once per organization: one Socket Mode listener, one runner with its links, one statefs client acting as that organization's `slack-gateway`. It notices new, changed and removed records within seconds (Postgres `LISTEN/NOTIFY`, with a 30 s poll as the fallback).
- **Postgres**: a database of the gateway's own. A disconnect deletes the organization's rows for good.
- **Sealing**: the secrets live in the gateway's Postgres, encrypted with AES-256-GCM under one key held in a Kubernetes Secret. Every sealed value carries a key id, so the key can rotate. A database dump or backup alone holds no usable token or key. No external key service.

### C3: ports and adapters

```mermaid
flowchart LR
  subgraph DRIVING["driving"]
    HTTP["adapter/gatewayhttp<br/>the API routes, CORS, the admin check"]
    SUP["app Supervisor<br/>one runner per organization"]
  end
  subgraph CORE["internal/core"]
    V1["v1 use cases (unchanged):<br/>Outbound, Inbound, Links, Render, Translate"]
    CON["Connect (new)<br/>check tokens and member, enroll, seal, store"]
    LNK["LinkAdmin (new)<br/>add, list, remove links"]
    P{{"v1 ports + Orgs, Sealer,<br/>Admins, SlackCheck, Enroller, BridgeKey"}}
  end
  subgraph DRIVEN["driven"]
    PGA["adapter/postgres<br/>Orgs"]
    SEA["adapter/seal<br/>AES-GCM Sealer"]
    DIRA["adapter/statefs<br/>Admins (verify a token, list members),<br/>Enroller, BridgeKey,<br/>Conversations and Journal per org"]
    SLA["adapter/slack<br/>SlackCheck, Slack, Listener<br/>per org"]
  end
  HTTP --> CON
  HTTP --> LNK
  SUP --> V1
  SUP -- "Orgs.Watch" --> P
  CON --> P
  LNK --> P
  V1 --> P
  PGA -.-> P
  SEA -.-> P
  DIRA -.-> P
  SLA -.-> P
```

New ports, each with a Fake and a conformance suite (run against the Fake and the real adapter; the Postgres suite runs against a real Postgres in a container):

```go
type Org struct {
    Tenant, TenantSlug, TeamID, TeamName, BotUserID string
    SealedBotToken, SealedAppToken, SealedIdentity []byte
    State     string // connected, disconnected
    CreatedBy string
    CreatedAt, UpdatedAt time.Time
}
type LinkRecord struct {
    Tenant, Conversation, ConversationID, Channel, ChannelName string
    Kinds     []string
    CreatedBy string
    CreatedAt time.Time
}
type Orgs interface {
    Put(ctx, Org) error                  // insert or replace one org
    Get(ctx, tenant string) (Org, error)  // ErrNotFound
    ByTeam(ctx, teamID string) (Org, error)
    Delete(ctx, tenant string) error      // the org and its links, for good
    PutLink(ctx, LinkRecord) error
    DeleteLink(ctx, tenant, conversation string) error
    Links(ctx, tenant string) ([]LinkRecord, error)
    All(ctx) ([]Org, error)
    Watch(ctx) (<-chan string, error)     // tenant ids that changed
}
type Sealer interface {
    // bound to the tenant and the field (§10, Secrets)
    Seal(tenant, field string, plain []byte) ([]byte, error)
    Open(tenant, field string, sealed []byte) ([]byte, error)
}
type Admins interface {
    // Verify answers the tenant and username of an acting token, and
    // ErrNotAdmin unless it is an admin seat with the manage cap.
    Verify(ctx, bearer string) (tenant, username string, err error)
    // Members answers the members of the token's own tenant (§10).
    Members(ctx, bearer string) ([]Member, error)
}
type SlackCheck interface {
    // Check answers the team and bot of a bot token, and whether the app
    // token can open Socket Mode. It never logs or returns a token.
    Check(ctx, botToken, appToken string) (TeamInfo, error)
    BotChannels(ctx, botToken string) ([]Channel, error)
    Channel(ctx, botToken, id string) (Channel, error)
}
```

The arch test rules stay: core stays stdlib only, app imports core only, only cmd builds adapters.

## 3. The API (home ↔ gateway)

Every request carries `Authorization: Bearer <acting token>`. The gateway verifies it with the directory (`Admins.Verify`) and serves only the tenant in the token. CORS allows only home's origin. Bodies are JSON; errors are `{"error": "<plain words>", "code": "<code>"}`.

| Method and path | Does | Answers |
|---|---|---|
| `GET /v1/slack` | the org's state | `{connected, team_name, bot, state, reason, sponsor, links: [...]}` or `{connected: false}`. `state` is `connected`, `paused` or `disconnected`; `reason` says why (see "Paused, and Reconnect" in §10) |
| `POST /v1/slack/connect` `{bot_token, app_token, enroll_url, username}` | checks the tokens with Slack; refuses a team already joined to another org; checks that the org has the plugin's member (a `service` named `slack-gateway-<slug>` or `<slug>.slack-gateway-<slug>`); takes only the token from `enroll_url` and enrolls a new key at the gateway's own directory (a URL of another host is refused); takes the name the enrollment answers, which must be that member (and `username`, when given); seals and stores all three | `{connected: true, team_name, bot}`; `400 token_invalid`, `400 socket_mode_off`, `409 team_taken`, `400 bridge_member`, `400 bad_request` |
| `POST /v1/slack/reconnect` `{enroll_url, username}` | lets any admin take over a connection that is connected, paused or disconnected. It keeps the Slack tokens and the links. It checks the stored tokens with Slack, checks the plugin's member, enrolls a new key from the caller's fresh enrollment URL (pinned to the gateway's directory, as for `connect`), replaces the sealed identity, and tries to revoke the old key | `{connected: true, state, team_name, bot, old_key_revoked}`; `409 not_connected`, `409 token_invalid`, `400 enroll_failed`, `400 bridge_member`, `400 bad_request` |
| `GET /v1/slack/channels` | the Slack channels, public and private, that the bot is in, and no others | `[{id, name, member, private}]` (`member` is always true) |
| `POST /v1/slack/links` `{conversation, channel}` | stores the link (home has already granted `slack-gateway` write); the worker checks it and starts it, or reports why not | `{state: "running" \| "refused", reason}` |
| `DELETE /v1/slack/links/{conversation}` | ends a link (home also revokes the grant) | `204` |
| `DELETE /v1/slack` | disconnect: ends every link, deletes the org's record and sealed secrets | `204` |

The tokens and the enrollment URL travel only in the `connect` body, over HTTPS, and are never logged, echoed or stored unsealed.

## 4. The page (home → Plugins → Slack)

A new admin-only section in home (`user-ui/src/org/sections.js`: `plugins`), with one card per plugin; Slack is the first.

**Not connected:**

1. **Create the Slack app.** A link opens `https://api.slack.com/apps?new_app=1&manifest_yaml=<the manifest, URL-encoded>`, so Slack opens with the app described. The page lists the steps after it: Create; Socket Mode → Enable, Generate the token; Install to Workspace. The events, the command `/statefs` and the buttons come with the manifest.
2. **Paste the two tokens** (`xoxb-…`, `xapp-…`), password fields. **Connect.**

On **Connect**, the page:

1. looks for the plugin's member in the organization's members: a `service` named `slack-gateway-<tenant slug>` or `<tenant slug>.slack-gateway-<tenant slug>` (§10 says why the name has the slug, and why it can have two forms). If there is none, it adds `slack-gateway-<tenant slug>` (kind `service`) with the admin's session and **`create_only: true`** (`api.addMember`). On `409 identity_exists` it stops and says: "the name slack-gateway-<tenant slug> is already used by another identity; remove it or ask an operator". It never seats an identity that exists elsewhere.
2. takes the member's name from the directory's answer (`username`): in a self-service organization (one an account made, as every statefs.io organization is) the directory names it `<tenant slug>.slack-gateway-<tenant slug>`. It mints the enrollment URL for that name (`api.enrollToken(username, ['read','write'])`).
3. sends the two tokens, the URL and that `username` to `POST /v1/slack/connect`.

`GET /v1/plugin` says all of this in `member` (`names`, `create_only`, `on_exists`, `help`) and lists `username` in the body of `connect`.

The page shows each step in plain words, and a failure says what to do ("Socket Mode is off: turn it on in Settings → Socket Mode").

**Connected:** "Connected to acme.slack.com". A list of links (statefs channel → Slack channel, state), **Show a channel**, and **Disconnect**.

**Show a channel:** two lists, the org's statefs channels and the Slack channels that the bot is in (from `GET /v1/slack/channels`), and one line: "Everything in this channel will be visible to everyone in your Slack workspace." On **Show**, the page grants `slack-gateway` write on the channel (`api.addGrant`), then calls `POST /v1/slack/links`. If the bot is not in the Slack channel, the page says "In Slack, type /invite @statefs in #support" and offers **Check again**.

**Stop showing** revokes the grant and deletes the link.

## 5. The worker

- At start, and on every `Watch` event, it reads the changed org and brings its runner in line: start, restart with new tokens, add or remove links, or stop.
- One org's runner is v1's runner (SPEC §4), with its Socket Mode listener, its statefs client acting as that org's `slack-gateway`, and its journal in that org's tenant. One org's failure (revoked tokens, a refused key) stops that org only, and the state shows in `GET /v1/slack`.
- A Slack `app_uninstalled` or `tokens_revoked` event marks the org disconnected.
- If the directory refuses the bridge's seat with `403 sponsor_inactive`, the worker marks the org `paused` and asks again every 5 minutes. When the directory accepts the seat, the org is `connected` again. If the seat is gone (`403 seat_retired`), the org is `disconnected` with the reason `bridge_removed`. §10 says more.

## 6. Postgres

```sql
CREATE TABLE orgs (
  tenant        text PRIMARY KEY,
  tenant_slug   text NOT NULL,
  team_id       text NOT NULL UNIQUE,   -- one workspace, one org
  team_name     text NOT NULL,
  bot_user_id   text NOT NULL,
  bot_token     bytea NOT NULL,         -- sealed
  app_token     bytea NOT NULL,         -- sealed
  identity      bytea NOT NULL,         -- sealed: slack-gateway's identity file
  state         text NOT NULL,
  created_by    text NOT NULL,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE links (
  tenant          text NOT NULL REFERENCES orgs ON DELETE CASCADE,
  conversation    text NOT NULL,
  conversation_id text NOT NULL,
  channel         text NOT NULL,
  channel_name    text NOT NULL,
  kinds           text[] NOT NULL DEFAULT '{}',
  created_by      text NOT NULL,
  created_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant, conversation),
  UNIQUE (tenant, channel)
);
```

A trigger sends `NOTIFY statefs_slack, '<tenant>'` on every change. Migrations are embedded and run by the API at start.

## 7. Security

Everything in SPEC §8 stays (no wakes from Slack, escaping, the secret denylist, no direct messages or shared channels). The gateway adds:

- **Only an admin of the org changes the org.** Every API call is verified with the directory: the directory must accept the token, and the token must be the directory's own kind of JWT whose claims say an admin seat with `manage`, of the tenant in the token. A member gets `403`. One org can never read or change another's record (§10, "How the directory is asked").
- **One Slack workspace, one org.** `team_id` is unique.
- **Secrets are sealed at rest** with AES-256-GCM and a key id, and are opened only in the worker's memory (the API seals; it opens nothing). Each sealed value is bound to its organization and its field, so a value copied to another organization's row, or to another field, does not open. They never appear in a log, an error, a metric or an answer.
- **One organization cannot take down the shared worker.** An organization has at most 50 links; changes are limited to 30 a minute for each organization; a journal is read as a stream with a cap of 500,000 rows, past which only that organization's bridge stops; and a bridge that is slow to stop never holds back another organization (§10, "Security review of 2026-12-12").
- **Slack is Slack.** The Socket Mode URL must be `wss://` on `slack.com`; an event of another workspace is dropped; the two tokens of a connect must be of the same Slack app, where Slack lets the gateway tell.
- **TLS on the ingress.** The chart refuses an ingress without `ingress.tlsSecretName` (`ingress.plainHTTP: true` is for a local test cluster only).
- **The org's `slack-gateway` key is made in the gateway** and never leaves it. home only mints the enrollment URL, which is single use and lives 15 minutes.
- **`slack-gateway` starts with no access.** Only a grant, given by home when the admin shows a channel, lets it read and write that one channel.
- **The enrollment URL never picks a host.** The gateway takes only the token from `enroll_url` (its fragment, or its `token` parameter) and always enrolls at its configured directory (`--directory`). A URL of another scheme or host is refused (`400 bad_request`) before any request, so an admin can neither make the gateway call an internal host nor get "connected" with a key that no real directory saw.
- **The key goes only to the plugin's member.** Before the URL is spent, the gateway lists the organization's members with the admin's token and needs a `service` member with one of the plugin's names; after the enrollment, the name the directory answers must be that member. A URL minted for anyone else is refused (`400 bridge_member`, which says to revoke the new key).
- **A foreign identity is never the plugin's member.** home adds the member with `create_only`, so a name another identity holds is refused (`identity_exists`), never seated; in a self-service organization the directory forces this and prefixes the name. The directory also refuses to mint credentials for an identity that holds a seat in another tenant, so an identity seated elsewhere never gets an enrollment URL here. The directory does not show a tenant admin the other seats of an identity, so the gateway itself cannot check for them; it relies on those two directory rules (§10).
- **Egress is narrow.** The chart's NetworkPolicies let the API and the worker reach DNS, Postgres (the in-release service, or the peer the operator names for the DSN's host; there is no default), and, for Slack and the directory, the public internet on 443 without the private, link-local (cloud metadata) and loopback ranges. The worker takes ingress only from the peers in `metrics.from` (none by default).
- **One organization's bug stays in that organization.** A panic in any goroutine of one organization's bridge ends that bridge with an error; the worker starts it again later and the other organizations keep running.
- **Disconnect deletes for good**: the rows, the sealed secrets. The admin can then remove `slack-gateway` in home's Members page, which revokes its key.

## 8. Open questions

- **Q1. The gateway's host.** `slack-gw.statefs.io`, or a path under the directory's host. A separate host keeps the CORS and the ingress rules small.
- **Q2. Plugins page in OSS home.** home is in the open-source statefs repo. The page talks to a gateway URL from home's config; with none set, the Plugins section is hidden.
- **Q3. "Add to Slack" (OAuth) later.** It would replace step 1 and the pasting with two clicks, and needs a public Slack endpoint and, to be found, the Marketplace. Not now.

## 9. Build order

1. Core: `Connect`, `LinkAdmin`, the new ports, their Fakes and conformance suites.
2. Adapters: Postgres (with migrations, `LISTEN/NOTIFY`, conformance against a real Postgres container), AES-GCM sealer, `Admins.Verify` against the directory, `SlackCheck`.
3. `gateway api` and `gateway worker` (the Supervisor: one v1 runner per org, live changes).
4. Chart: API, worker, Postgres (a StatefulSet for the e2e; an external DSN in production), the sealing Secret, ingress with CORS, NetworkPolicy.
5. kind e2e: two orgs, each with its own fake Slack workspace; connect both through the API with real admin tokens from the kind statefs; show a channel in each; v1's mirror steps for each; one org's revoked token stops only that org; disconnect deletes the rows.
6. home: the Plugins section and the Slack page (statefs repo, `user-ui`), with tests, against the kind gateway.
7. A real Slack workspace, by hand, then deploy to statefs.io.

v1 (`statefs-slack run`) stays as the self-hosted connector for one workspace.

## 10. Notes from the build

The gateway is built (SPEC-0002 §9 steps 1 to 5; step 6, home's page, is another change). This section lists every place where the build differs from §1 to §9, and why. Where the text above and this section disagree, this section is what the code does.

### The API (§3)

The routes, bodies and answers are §3's. These are additions and refinements:

- **`GET /v1/slack`** also answers `state` (`connected`, `paused` or `disconnected`) and, for a disconnected organization, `reason`, with `connected: false` and the team name. Each link in `links` is `{conversation, channel, channel_name, kinds, state, reason}`, where `state` is `pending` (the worker has not said), `running` or `refused`, and `reason` is the refusal's word (`not_member`, `private`, `no_access`, `not_found`, …).
- **`POST /v1/slack/links`** also takes an optional `kinds` list (a link's opt-in to work kinds, as in SPEC §4.2). It answers `{state, reason}` after waiting up to `--link-wait` (10 s) for the worker; a worker that has not answered by then gives `{state: "pending"}`, and the page reads the state from `GET /v1/slack`. Adding the same link again, with the same channel and kinds, changes nothing.
- **Errors.** `{"error", "code"}` as in §3. The codes: `unauthorized` (401), `forbidden` (403), `token_invalid`, `socket_mode_off`, `enroll_failed` and `bad_request` (400), `channel_not_found` (400: the app cannot see the channel, or it cannot be linked), `private` (409: a private channel, and the workspace approved the app before it had the scopes for one), `team_taken`, `channel_taken`, `not_connected` and `token_invalid` for stored tokens that Slack no longer takes (409), `too_large` (413), `directory_unavailable` (502), `internal` (500). Since the security review of 2026-12-12 also `too_many_links` (409: the organization has its 50 links) and `rate_limited` (429, with `Retry-After`: the organization made 30 changes in the last minute, or the gateway checks too many tokens at once). `enroll_failed` is new: the enrollment URL was refused (spent, expired or not valid). `bridge_member` (400) is new: the organization has no plugin's member, or the URL was minted for another identity; its text says which and what to do. `bad_request` also covers a `username` that is not one of the plugin's names and an `enroll_url` that is not a URL of the gateway's directory.
- **`?tenant=`.** Every route that needs a token accepts an optional `tenant` query parameter, by id or by slug. A value other than the token's own tenant is a `403`. The token alone already fixes the tenant, so this adds no power; it makes "an admin of one organization acts on another" a request that can be tried, and refused, and tested.
- **`GET /v1/plugin`** is new (decided 2026-12-12, so that a page can render the plugin without its own copy of the text). It needs no token, holds nothing of any organization, and describes the Slack plugin so that a page can render it from the description: `name`, `title`, `description`, `version`; `create_app` (the label, the `api.slack.com` link with the manifest, and the clicks after it); `member` (the statefs identity the plugin acts as: `username_template` `slack-gateway-{tenant}`, the `names` it may have, `slack-gateway-{tenant}` and `{tenant}.slack-gateway-{tenant}`, a service, `read` and `write`, `create_only: true`, the `on_exists` message to show on `identity_exists`, and `help`, the steps of §4 in one paragraph); `settings` (`bot_token` and `app_token`, both `secret`, each with `label`, `pattern`, `help` and `required`); `state`, `connect` and `disconnect` (method, path, the body's fields, a confirmation question; `connect` sends `username`, the name addMember answered); `choices` (the Slack channels list); and `link_actions` (`add` and `remove`: method, path, the body's fields with where their values come from, the notice to show, and the grant to give or revoke first). The routes of §3 stay exactly as they are; the description only names them, so a plugin framework in the directory can replace the hand-written page later without changing the API. The manifest in the description is `deploy/slack-app-manifest.yaml`, embedded in the binary; a test keeps the two equal.
- **CORS** answers the configured origins only (`--origins`, `api.origins`), with `Authorization` and `Content-Type` allowed, no credentials, and a refused preflight (`403`) for any other origin. Bodies are limited to 64 KiB (`--max-body`).
- **`/healthz` and `/readyz`** (the database answers) are on the API; `/healthz`, `/readyz` (the worker watches the store) and `/metrics` on the worker.

### The name of `slack-gateway` (§1, §4, §7)

**Each organization's member is `slack-gateway-<tenant slug>`, not `slack-gateway`.** A statefs username is global, and the directory refuses to mint credentials for an identity that holds a seat in another tenant ("this identity holds a seat in another tenant; its credentials are its own, or the operator's, to change"). With one name for all organizations, the second organization's admin could not mint the enrollment URL. The e2e found this with two real tenants.

**In a self-service organization the directory names it `<slug>.slack-gateway-<slug>`.** In a tenant an account made (every statefs.io organization), or from an account's session, the directory renames a new member to `<tenant slug>.<name>` and forces `create_only` (statefs `cluster/pkg/api/identity.go`, the self-service naming rule), so that no global name can be squatted. A gateway that insisted on `slack-gateway-<slug>` could never connect such an organization: each try spent the URL and left a live key behind. So:

- `GET /v1/plugin` says `member.username_template: "slack-gateway-{tenant}"` (what home asks for, `{tenant}` the organization's slug: the `tenant` claim of the acting token) and `member.names` (both forms). home adds the member with `create_only`, and sends the name the directory answered as `username` with connect (§4).
- `Connect` does not derive the name. It lists the organization's members with the admin's token (`Admins.Members`), and needs a `service` member with one of `core.BridgeNames(slug)` before it spends the URL. It makes the key without a name (`core.BridgeKey`), enrolls it, and takes the name the directory answers, which must be one of those members (and `username`, when given). Only then does it write the identity file, with that name. The v1 name `slack-gateway` stays what v1 uses.
- **The limit.** The directory lists the members of the admin's own tenant only and does not say whether an identity also holds a seat elsewhere. The gateway therefore cannot refuse "an identity seated elsewhere" itself. Two directory rules close that path instead: `create_only` (home's, and forced in a self-service tenant) never seats an existing identity, and the directory never mints an enrollment URL for an identity seated in another tenant.
- A journal of the bridge (`statefs-slack/<team id>/journal`) belongs to the identity that made it. If an admin removes the member and adds one with another name, the new identity cannot make the journal of the same workspace (the name is taken); the worker logs it and retries. Keep the member, or let the same name be used again.
- In a self-service organization the enrollment URL is minted from an account's session: the directory allows that only for a new (or the same admin's) non-admin `service` or `agent` seat, never with `manage`, and the seat is sponsored by that admin (statefs `cluster/pkg/api/sponsors.go`, RFC-0031 phase 2). The directory's sponsor rules then apply to `slack-gateway`, as to every seat an account enrolls.

### Paused, and Reconnect (§3, §5)

**The rule.** In an organization that a person made by sign-up, the seat of `slack-gateway` has a sponsor: the admin whose enrollment made it. The directory answers `403 sponsor_inactive` to the token exchange and to the ticket of that seat while the sponsor has not signed in for `sponsor_max_idle` (7 days by default). Nothing is revoked. The seat works again after the sponsor signs in. If the sponsor's seat is removed, the bridge's seat goes with it (`403 seat_retired`). The owner decided to accept this rule, to show it plainly, and to let any admin take the connection over.

**Pause is a state.**

- The directory's refusal is read from the text of the client's error (the client gives the status and the body as text). The statefs adapter maps `sponsor_inactive` to `core.ErrSponsorInactive` and `seat_retired` to `core.ErrBridgeRemoved`, with `errors.Is`, as the Slack adapter maps a revoked token to `core.ErrAuthRevoked`. Core uses only the two errors. A 403 with any other code is `no_access` as before. The mapping is in the worker's sign-in (a new bridge) and in the link check (a running bridge: the token exchange, the route and the ticket).
- A new bridge that meets `ErrSponsorInactive` does not start. A running bridge stops with it at its next link check (5 minutes by default). In both cases the Supervisor sets the org to `paused` with the reason `sponsor_inactive`, and starts the bridge again after `--paused-retry` (5 minutes). A paused org keeps its tokens and its links. It is written once, not at each retry.
- When a new bridge is built for a paused org, the sign-in has worked. The Supervisor then sets the org to `connected` and clears the reason.
- `ErrBridgeRemoved` sets the org to `disconnected` with the reason `bridge_removed`. The worker does not ask again, because the seat does not come back. Reconnect is the way out.
- `GET /v1/slack` shows `state` and `reason`. For a paused org it also shows `sponsor`: the name of the admin who connected Slack (the record's `created_by`; the directory does not say the sponsor's name), or "the admin who connected Slack" when the record has none. A paused org is still `connected: true`, because it is still joined to Slack: the admin can list channels and add links, and they start when the bridge starts. A `disconnected` org is `connected: false`.
- `Orgs.SetStateIf` now holds on the sealed identity too, not only on the two tokens. A Reconnect keeps the tokens and changes the identity. Without this, a bridge with the old identity could write `paused` over the new record.

**Reconnect.** `POST /v1/slack/reconnect {enroll_url, username}`.

- The admin check is the one of `connect`: the directory lists the members only to an admin seat with the manage capability. The tenant is the token's own, so an admin of another organization has no connection to take over (`409 not_connected`; `?tenant=` for another organization is `403`). An org that never connected gets `409 not_connected`: use `connect`.
- Home does the same as for `connect`: it finds the member, or adds it with `create_only`, and mints a new enrollment URL as the calling admin. In a self-service organization this makes the calling admin the new sponsor.
- The order is the order of `connect`: the stored tokens are checked with Slack (revoked tokens give `409 token_invalid` and spend nothing: connect again), then the member, then the enrollment. The record is replaced last, so a failure leaves it as it was. Both tokens are sealed again.
- The new record: the same tokens and workspace, the new sealed identity, `state` `connected`, no reason, `created_by` the caller. The links stay. The Supervisor sees the new identity and restarts that org at once.
- **The old key.** After the store, the gateway asks the directory to revoke the old key with the admin's own token: it lists the member's keys (`GET /api/v1/tenant/authenticators?username=…`), finds the key whose fingerprint (the first 8 hex characters of SHA-256 over the public key) is the old key's, and deletes it (`DELETE /api/v1/tenant/authenticators/{id}?username=…`). The directory lets an admin with manage do this for a key that the organization minted. If the call fails, or two keys have the same fingerprint, the key stays until the member is removed or an admin revokes it in the console, and the answer says `old_key_revoked: false`. A failure here never undoes the reconnect.

**A limit of the directory (found by the kind e2e).** In a self-service organization, the directory does not let a second admin mint an enrollment for a seat that another admin sponsors: it answers `403 identity_provider_session`, "this seat is sponsored by another member" (`refuseSponsoredTarget`, statefs `cluster/pkg/api/sponsors.go`). It also does not let an admin remove the bridge's seat while the seat owns a namespace (`409 seat_owns_namespaces`; the journal is one). So, in such an organization, only the sponsor can mint a new enrollment for the member, and Reconnect by another admin cannot get its enrollment URL. What works there: the sponsor signs in again (the org is connected again by itself), or the sponsor's seat is removed (`bridge_removed`, and then a new member is needed). Reconnect works as written where the calling admin may mint the enrollment: an organization that an operator made (no sponsor rule), or the sponsor. To let any admin take over a self-service organization, statefs must change: for example, let an admin with manage take over the sponsorship of a seat. This is a decision for the owner. The gateway needs no change for it.

`GET /v1/plugin` adds `reconnect` (the action, with `help`), `state.subject` (`team_name`), `states` (`{label, tone, text}`; tone is `ok`, `warn`, `error` or `info`), `reasons` (text by reason, with `{channel_name}` and `{sponsor}`) and `errors` (text by error code). The page uses the words of `reasons.sponsor_inactive`: "Slack is paused: {sponsor} has not signed in to statefs for 7 days. Ask them to sign in, or click Reconnect to take it over." (`{sponsor}` is the `sponsor` field.) The 7 days is the directory's default; an operator can set another `sponsor_max_idle`.

### Ports (§2)

- **`KeyRevoker`** is a new port (a Fake and a conformance suite): `Revoke(ctx, bearer, identity)` revokes the key of an old identity file. The statefs adapter's is `NewRevoker`. `Connect.WithRevoker` sets it; without it, Reconnect leaves the old key.
- **`Admins.Members`** is new: the members of the token's own tenant (`Member{Username, Kind, IsAdmin}`), read from the same route as `Verify`, whose answer to an admin seat with `manage` is the full rows; a retired seat is left out. `Connect` uses it to find the plugin's member.
- **`BridgeKey`** is a new port (a Fake and a conformance suite): a key made before its identity is named (`PublicKey`), and the identity file written for the name the directory answers (`Identity(username)`). The statefs adapter's is `NewBridgeKey`.
- **`Admins.Verify` answers a `Principal`**, not `(tenant, username)`: `Tenant` (the tenant id), `TenantSlug`, `Username`, `IsAdmin` and `Caps`. The tenant id is the key of every record; the slug is what the worker signs in to. It answers `ErrUnauthorized` for a token the directory does not take, and `ErrNotAdmin` for a valid token that is not an admin seat with `manage` (or is an application, or is of the reserved tenant `_cluster`).
- **How the directory is asked, as corrected by the security review of 2026-12-12 (B1).** This point replaces the next one, which said that the members route answers an admin seat with `manage` only. The OSS directory has no route that answers "who is this token" to a caller that has only the token: `/auth/introspect` is for the service token, and `/auth/token` takes a credential. So `Admins` calls `GET /api/v1/tenant/members` with the bearer. That route answers `200` to any seat that holds `read`, not only to an admin with `manage`: its `200` says only that the directory accepted the credential, and `401` that it did not. The admin gate is the gateway's own: it reads `is_admin` and the `manage` capability from the claims (`sub`, `tenant`, `tenant_id`, `is_admin`, `caps`) of that same token, and answers `403` without both. The claims are read without checking the signature, so the gateway takes them only from a bearer that is exactly the directory's own kind of JWT: three base64url parts, no colon, a header with `alg` `HS256` (the directory's minter, statefs `cluster/pkg/auth/jwt.go`) and `typ` `JWT` when set, and a 32-byte signature. This matters because the directory's validator chain also takes a static `user:password` credential (`auth.Chain{Static, JWT}`): a bearer `ops:x.<forged claims>.y` was a valid static login to the directory and looked like a JWT to the gateway, which then read the forged claims (security review of 2026-12-12, B1). A token the directory accepts and that has that shape is the JWT the directory signed, so its claims are its own words. The gateway holds no secret of the directory. **The proper fix is a directory route that answers the claims it validated** (for example `GET /auth/whoami`); the gateway should move to it when the directory has one.
- **How the directory is asked.** The OSS directory has no route that answers "who is this token" to a caller that has only the token: `/auth/introspect` is for the service token, and `/auth/token` takes a credential. So `Admins` calls `GET /api/v1/tenant/members` with the bearer. The directory serves that route to an admin seat with `manage` only (docs/cluster/PERMISSIONS.md §2: "`/api/v1/tenant/members` … admin seat + cap `manage`"), so `200` means the directory itself has checked the signature, the expiry, the seat and the capability, `401` means it does not take the token, and `403` means a valid token that is not an admin's. The claims (`sub`, `tenant`, `tenant_id`, `is_admin`, `caps`) are then read from the payload of that same token. They are used only after the directory has accepted the token, and a token the directory accepts is one the directory signed, so they are its own words. The gateway holds no secret of the directory.
- **`Orgs` gained `SetStateIf` and `SetLinkState`**, and the records gained fields: `Org.Reason`, `LinkRecord.State` and `LinkRecord.Reason`; the schema (§6) gained `orgs.reason`, `links.state` (default `pending`) and `links.reason`. The worker writes the state of each link, so that the API can answer §3's `{state, reason}`; the worker marks an organization `disconnected`, with a reason, when Slack revokes its tokens. `SetStateIf` changes the state only while the record still holds the sealed tokens and the sealed identity the bridge ran with, in one conditional write (Postgres: one `UPDATE … WHERE tenant = $1 AND bot_token = $4 AND app_token = $5 AND identity = $6`), so an admin who connects again while an old bridge's revocation is recorded is never disconnected by it.
- **`Orgs.Put` answers `ErrTeamTaken`** when the workspace is another organization's (the unique `team_id`), and keeps the links of a replaced record: connecting again, with new tokens, after a revocation does not lose the links. `PutLink` answers `ErrChannelTaken` for a channel that is in another link of the organization.
- **`SlackCheck.BotChannels`** reads `users.conversations`, which lists only the channels that the bot is in. `conversations.list` reads every channel of the workspace: in a large one that is many calls for each open page, and Slack answers 429. And `Check` answers `TeamInfo{TeamID, TeamName, BotUserID}`. `ErrSocketModeOff` is any error code of `apps.connections.open` other than an auth failure, because Slack has no code that says "Socket Mode is off" by itself.
- **`Connect` makes the key itself** (`BridgeKey`), not with v1's `Registrar`: the Registrar writes the identity file before the enrollment, with a name it must know, and in a self-service organization only the enrollment says the name. The identity is sealed and stored instead of written to a file. The enrollment URL is used last, after the tokens, the workspace and the plugin's member are checked, so a typo or a missing member does not spend it.
- **The gateway's `Enroller` is pinned to the directory** (`EnrollerConfig.Directory`, always set by `gateway api` to `--directory`): it takes only the token from the URL, refuses a URL of another scheme or host as bad input before any request, and has no configured username (the directory names the identity). v1's `enroll` keeps its `--username` and the URL's own host: the operator runs it with the operator's URL.
- **`LinkRecord.ConversationID` is empty** in the stored record: the API cannot resolve a conversation (it holds no identity), and the worker resolves it by name at every check, as v1 does. `ChannelName` is filled by the API from the channel list.

### Secrets (§2, §7)

- **The API opens the bot token** for two routes: `GET /v1/slack/channels`, and `POST /v1/slack/links` (one `conversations.info`, to check that the channel can be linked and to store its name). §7 says the API "opens nothing" and §3 lists a route that needs the bot token, so one of the two had to give. The alternative, a route inside the worker that the API calls, adds a second internal protocol and a second network path for a call that happens when an admin clicks. The bot token stays in the API's memory for the length of one call. The app-level token and the `slack-gateway` identity are opened by the worker only. Both processes hold the sealing key.
- **The sealing key ring** comes from a Kubernetes Secret as two environment variables: `STATEFS_SLACK_SEALING_KEYS` (`<id>=<base64 of 32 bytes>`, one per line) and `STATEFS_SLACK_SEALING_KEY_ID` (the key that seals). A sealed value is `2 | len(id) | id | nonce | ciphertext+tag`. Its additional data is the key id, the tenant id and the field (`bot_token`, `app_token` or `identity`), each after its length, so a value cannot be made to look as if another key sealed it, and a value copied to another organization's row, or to another field of the same row, does not open (`Sealer.Seal(tenant, field, plain)`, `Sealer.Open(tenant, field, sealed)`). The tenant and the field are not stored in the value: the caller names them from the row it read. Version 1 (the key id alone as additional data) is refused with an error that says to connect the organization again; no production row was sealed that way, so no reader for it was kept. The chart never makes this Secret.
- **No secret reaches a log, an error or an answer.** The Slack adapter scrubs a token from a transport error as v1 does; the Postgres adapter and `Admins` scrub the DSN and the bearer. The API answers fixed words for each failure and logs the cause only for a 500.

### The worker (§5)

- **A change of links restarts the organization's bridge.** §5 says "start, restart with new tokens, add or remove links, or stop". The v1 runner takes its links at construction, so adding or removing a link stops that organization's bridge and starts a new one with the new links. The journal is in statefs and a start catches up from it and from Slack's history, as after any restart (SPEC §4.3), so nothing is lost; the cost is a few seconds in which that organization's mirror pauses. The other organizations are not touched. A change of a link's *state* (the worker's own word) never restarts anything.
- **How a revocation is found.** A link check that finds Slack no longer takes the bot token (`invalid_auth`, `token_revoked`, `token_expired`, `account_inactive`, `not_authed`), a Socket Mode listener that gets the same from `apps.connections.open`, and the events `app_uninstalled` and `tokens_revoked` all end that organization's bridge with `core.ErrAuthRevoked`, and the Supervisor marks the organization `disconnected`, with a reason, only if the record still holds the tokens the bridge ran with (an admin who connected again in the meantime is not disconnected by the old bridge's failure). The bot token is checked at each link check (every 5 minutes by default), so a revoked bot token is found within a recheck period; the two events and a refused app-level token are found at once. The app must subscribe to `app_uninstalled` and `tokens_revoked`; the manifest comment and the page's steps say so. This is an addition to §4's list of events (`message.channels` only).
- **v1 is unchanged in behavior.** `run` and `check` are as before. The shared code gained opt-in switches that the gateway sets and v1 leaves off: `Runner.Work` (the runner without its HTTP server), `Config.OnLinkState`, `Config.StopOnRevoked`, and `ListenerConfig.StopOnRevoked`. One visible change: a Slack error with an auth code now wraps `core.ErrAuthRevoked`, so v1's log line for it ends with ": the Slack tokens were revoked".
- **A panic is the bridge's error.** Every goroutine of a runner (the listener, each link's manager, each link's out, in and catch-up loops) runs under a recover that logs the panic with its stack and ends `Work` with it, so a bug in one organization's bridge never ends the worker; the Supervisor retries that organization as after any failure. In v1, `run` stops with the error instead of crashing.
- **A link removed and added again** (the same conversation, channel and kinds) before the Supervisor looked again does not change the bridge, so the bridge does not report it again. The Supervisor writes the bridge's last word for that link onto the stored `pending` row at its next look.
- **Failure and retry.** A bridge that stops by itself (an error, a panic, secrets that do not open, statefs down) is started again after 5 s, doubling to 5 min, at the next resync. Resync is every 30 s (`--resync`) and is also the poll that backs up `LISTEN`. An organization whose secrets do not open (a missing sealing key) is not marked disconnected: that is the gateway's problem, not the organization's.
- **One slow organization does not hold the others back:** each bridge is built and run in a goroutine of its own.

### Postgres (§6)

- `pgx/v5` (MIT) with `pgxpool`; migrations are embedded SQL files applied under an advisory lock, each in a transaction, and recorded in `schema_migrations`. The trigger sends `NOTIFY statefs_slack, '<tenant>'` for every insert, update and delete of both tables. `Watch` `LISTEN`s on a connection of its own, reads every tenant again every 30 s and after each reconnect, and reports a tenant that has gone, so a NOTIFY lost while the connection was down is found. Events are merged per tenant and none is dropped when the reader is slow.

### The chart (§2, C2)

- `deploy/gateway-chart` is a separate chart from v1's `deploy/chart`. The API has 2 replicas and runs the migrations at start; the worker has 1 replica and the Recreate strategy. Postgres is an in-release StatefulSet (`postgres.mode: internal`, a throwaway password, for the e2e and trials) or an external DSN in a Secret (`external`, the default). The sealing Secret and the DSN Secret are named and never made by the chart. The ingress has a host and the CORS origins are the API's `--origins`. The security context is v1's, and `values.schema.json` refuses a chart with no directory, an ingress with no host and an in-release Postgres with no password (the last by a template check).
- **NetworkPolicies.** A NetworkPolicy matches addresses, not host names. The default egress to Slack and to the directory is `0.0.0.0/0` on 443 without `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `100.64.0.0/10`, `169.254.0.0/16` and `127.0.0.0/8`; point `networkPolicy.egress.statefs.to` at the directory's pods when it runs in the cluster. An external Postgres needs `networkPolicy.egress.postgres.to` (the DSN host's peer): the chart refuses to render without it rather than allow `0.0.0.0/0:5432`. The worker takes ingress on its port only from `metrics.from` (none by default), and its pod asks to be scraped (`prometheus.io/scrape`) only when someone may reach it: a `metrics.from` peer, or no NetworkPolicy. `scripts/gateway-chart-check.sh` (in `make lint-gateway`) checks all of this on the rendered chart.

### The end to end (§9 step 5)

`test/e2e/gateway.sh` runs on a kind cluster `gw-e2e` of its own. It makes the second tenant `globex` with the operator token in the rig's state directory, so there are two organizations, each with an admin whose acting token comes from the directory. Each has its own fake Slack workspace (`test/fakeslack` gained `Hub`, which serves several workspaces from one address by the token's slug, `users.conversations`, and controls for a revoked token, Socket Mode off and `app_uninstalled`). The steps, with their PASS lines, are in the script's header. They cover everything §9 step 5 lists, and also the refusals (`team_taken`, `token_invalid`, `socket_mode_off`, `enroll_failed`, and `bad_request` for an enrollment URL of another host), CORS, the sealed values in Postgres, the absence of any token in the logs, and `app_uninstalled`. The step `selfservice` adds a third organization, `initech`, made the way statefs.io makes one: a person signs up at the rig's mock identity provider (the console's code flow), gets an account (`POST /api/v1/account`) and creates the organization (`POST /api/v1/account/tenants`). Its admin is an account session; home's steps (§4) get the member `initech.slack-gateway-initech` from the directory, and the organization connects, links, mirrors both ways and disconnects.

### Security review of 2026-12-12

A deep review before production found the points below. Each fix has a regression test in `internal/*/security_test.go` (and `internal/adapter/seal/seal_test.go`) that failed on ca264ad, or, where the fix changed a port, that cannot be written against ca264ad's port.

- **A1. Go.** Go 1.25 no longer gets security fixes, and govulncheck found 64 standard library vulnerabilities on it, some in the HTTP/1 server that serves the API (`http.MaxBytesReader`, request parsing) and in x509. The module, both Dockerfiles and CI now use Go 1.26.12, CI reads the version from go.mod and runs govulncheck (`make vuln`); it finds no vulnerability.
- **B1. Forged claims through a static credential.** See "How the directory is asked" under Ports: the gateway now takes claims only from a bearer that is exactly the directory's JWT, and refuses any bearer with a colon. The directory's `200` on the members route is no longer described as an admin check: the admin gate is the gateway's own claims check.
- **B2. Masked links and broadcasts in Slack.** The body goes out as a Slack `markdown` block. A Markdown link `[shown](opened)` now goes out as `shown (opened)`, and a bare `@channel`, `@here` or `@everyone` with a zero-width joiner after the `@`, so it pings nobody (SPEC §12).
- **B3. One organization can take down the shared worker.**
  - (a) An organization has at most 50 links (`--max-links`); one more is `409 too_many_links`. Changing a link that exists is not a new link.
  - (b) The journal is read as a stream: the bridge keeps only the last cursors and the pairs in the 30-day window as the rows pass, and stops after 500,000 rows with `ErrJournalTooLarge`. Only that organization's bridge stops (the Supervisor retries it with its back-off); the others are not touched.
  - (c) A bridge that is slow to stop no longer holds back the others. The Supervisor cancels a bridge and waits for it in a goroutine of its own; a new bridge of the same organization is built only after the old one stopped (or its 30 s passed), so two bridges of one organization never run at once. Shutdown still waits for every bridge.
  - (d) Connect, adding and removing a link, and disconnect are limited to 30 a minute for each organization, together (`--changes-per-minute`), answered `429 rate_limited` with `Retry-After`. Each API replica counts on its own, so with two replicas an organization gets up to 60.
  - (e) `Admins.Verify` remembers an admin's verified bearer for 30 seconds, never past the token's `exp`, keyed by the SHA-256 of the bearer; a refused bearer is not remembered. Every call to the directory, of all requests together, takes a token of one limiter (20 a second); past it the API answers `429 rate_limited`. A bearer that is not the directory's JWT shape never reaches the directory at all.
- **B4. Sealed values were not bound to their organization.** A value is now bound to its tenant and its field (see Secrets). Version 1 values are refused with a clear error; production holds none.
- **C2. More secret shapes.** The secret denylist also catches bare JWTs, DSNs with a password, `Authorization: Basic`, AWS keys, GitHub tokens and PGP and OpenSSH key blocks, and reads the context line (stage, outcome, `to`) as well as the text (SPEC §4.2 step 5).
- **C3. Slack's identity.**
  - The Socket Mode URL must be `wss://` on `slack.com` or a host under it. When `slack.apiURL` is not Slack's (the kind e2e's fake), it must be on the API's own host.
  - Each Socket Mode event's `team_id` must be the organization's workspace (auth.test of its bot token); another workspace's event is dropped and logged, `app_uninstalled` and `tokens_revoked` included.
  - At connect, the bot token and the app-level token must be of the same Slack app. Slack has no API that answers an app-level token's app (auth.test refuses one), but Slack writes the app id into the token (`xapp-<n>-<app id>-…`). The gateway compares that id with the bot's app (`bots.info` of the bot that auth.test names; the `users:read` scope covers it) and refuses a mismatch as `token_invalid`. An app-level token that does not have that shape is not compared, because its text is not a documented contract; the team check above still keeps another workspace's events out.
- **C7 (part). TLS on the ingress.** The gateway chart refuses to render an ingress without `ingress.tlsSecretName`. `ingress.plainHTTP: true` lets a local test cluster (the kind e2e) render one without TLS.

#### Hardening backlog

These review findings are recorded, not fixed, in this change. None of them is a way in today; each makes a later mistake less costly.

- **C1.** The Slack display name of an out post is built from the row's self-declared `identity`, not from the writer stamp `_by` that statefs sets. A member can make a post show under another member's name in Slack (the APP badge still marks it as the app's). Show the stamp, or both.
- **C5.** Disconnect does not revoke the key that the gateway enrolled for `slack-gateway`, and the links survive a reconnect to another workspace.
- **C6.** The sealing key is in an environment variable, not a file. There is no command to seal every value again with a new key. The plain tokens are not zeroed in memory after use.
- **C7 (the rest).** There is no PodDisruptionBudget and there are no rate-limit annotations on the ingress. The health and plugin routes are public. The API runs the migrations, so it needs the right to change the schema (DDL). The DSN example uses `sslmode=require`, not `verify-full`. The images are named by tag, not by digest.
- **C8.** The egress of the v1 chart is `0.0.0.0/0` on port 443, without the private ranges left out (the gateway chart does leave them out).
- **C9.** `release.yml` now has `permissions: contents: read` at the top (checked on 2026-12-12; the review found none). There is still no cosign signature and no SBOM, the base images are named by tag, and the end to end test downloads its tools with no checksum.
- **C10.** A bearer that has the right shape but is not a token of the directory costs one call to the directory. That call is now cached (30 seconds) and limited.
- **C11.** Inside one organization, a name of a journal or of a conversation can be taken by someone else first (squatting).
- **C12.** Two bridges on one conversation relay a post one hop: from one bridge's Slack channel to the other's.
- **C13.** An organization's record stays after its tenant is deleted in the directory.
- **Journal compaction.** The journal is append-only; an organization whose journal passes 500,000 rows stops (B3 b). A compaction (write the live cursors and the pairs of the window to a new journal, then switch) removes that ceiling.
- **A route that answers the claims.** A directory `GET /auth/whoami` that answers the claims it validated would replace the shape check of B1.
- **Concurrent link adds** can pass the 50-link cap by the number of adds in flight at once; the per-organization rate limit keeps that small. A database constraint would make it exact.

### Add to Slack

[SPEC-0003](SPEC-0003-add-to-slack.md) adds a second way to connect: the statefs Slack app, installed with two clicks. The gateway, the worker and the mirror rules stay as above. Two things differ: an installed organization has no app-level token (its record has no `app_token`), and its Slack events come over HTTPS to the inbox instead of over Socket Mode.

### Not done

- **home's page** (§9 step 6) is in the statefs repository (`user-ui`), not here. A test in **a real Slack workspace** (§9 step 7) is by hand; CI does not run it.
- **A way to hand a journal to a new `slack-gateway`** (see "The name of `slack-gateway`"): the journal of a workspace is owned by the identity that made it.
- **Metrics per organization.** The worker's `/metrics` has three gauges and counters for the Supervisor; each organization's bridge keeps v1's counters in memory, and they are not exposed.
