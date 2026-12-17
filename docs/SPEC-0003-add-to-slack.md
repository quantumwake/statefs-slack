# SPEC-0003: Add to Slack

| | |
|---|---|
| Status | Built (step 2 of §8; §9 lists every place where the build differs from this text). Whoever runs the gateway makes the Slack app once, from the manifest (§5). Step 4 of §8 is a test by hand in a real workspace; CI does not run it. |
| Builds on | [SPEC-0002](SPEC-0002-hosted.md), the gateway |

## Summary

The flow in plain words, with the diagrams, is [add-to-slack-overview.md](add-to-slack-overview.md).

An admin connects Slack with two clicks. statefs owns one Slack app. The admin clicks **Add to Slack** in home, and then **Allow** in Slack. Slack gives the bot token of that workspace to the gateway. Nobody makes a Slack app. Nobody copies a token.

The gateway, the worker, the mirror rules and the statefs side (the member `slack-gateway` and its key) do not change. Two things change:

- **The install.** Slack's OAuth flow replaces "paste two tokens".
- **How Slack messages arrive.** Slack sends events to a public HTTPS address of the gateway. Slack does not list an app that uses Socket Mode in the Slack Marketplace, and an app that many workspaces install must receive its events over HTTPS.

"Use your own Slack app" (SPEC-0002, Socket Mode) stays as an advanced option. home shows it under **Other ways to connect**.

## 1. What the admin does

1. In home, open **Plugins → Slack**. Click **Add to Slack**.
2. Slack asks: "statefs wants to join your workspace". Pick the workspace and click **Allow**.
3. Slack sends the admin back to home. home finishes the install as that admin, and shows "Connected to acme.slack.com".
4. Click **Show a channel**. Pick a statefs channel and a Slack channel. The bot joins the Slack channel itself.

## 2. Shape

### C0: in one picture

```mermaid
flowchart LR
  A["admin"] -- "Add to Slack, Allow" --> SL["Slack"]
  SL -- "bot token, events" --> G["statefs Slack gateway"]
  G <--> C["the org's statefs channels"]
  G <--> SL
```

### C1: the systems

```mermaid
flowchart LR
  ADM["org admin (browser)"]
  HOME["home<br/>Plugins → Slack"]
  DIR["statefs directory"]
  API["gateway API<br/>slack-gw.statefs.io"]
  SL["Slack<br/>(the statefs app)"]
  WRK["gateway worker"]
  DB[("gateway Postgres")]
  SF[("the org's statefs channels")]
  ADM --> HOME
  HOME -- "1. make slack-gateway, its enrollment link" --> DIR
  HOME -- "2. start install (enrollment link)" --> API
  API -- "3. Slack's authorize address" --> HOME
  ADM -- "4. Allow" --> SL
  SL -- "5. browser back with a code" --> API
  API -- "6. lock the code, a finish handle" --> DB
  API -- "7. browser home with the finish handle" --> HOME
  HOME -- "8. finish (the same admin's token)" --> API
  API -- "9. code → bot token" --> SL
  API -- "10. enroll, lock, store" --> DB
  SL -- "events (HTTPS, signed)" --> API
  API -- "inbox" --> DB
  DB --> WRK
  WRK -- "as slack-gateway" --> SF
  WRK -- "Web API" --> SL
```

### C2: what runs

```mermaid
flowchart LR
  subgraph CLUSTER["statefs.io cluster, namespace statefs"]
    ING["ingress slack-gw.statefs.io<br/>TLS"]
    API["gateway API (2 replicas)<br/>/v1/* for home (install, install/finish)<br/>/slack/oauth/callback, /slack/events for Slack"]
    WRK["gateway worker (1 replica)<br/>reads the inbox, one bridge per org"]
    PG[("Postgres<br/>orgs, links, installs, inbox")]
    SEC["Secrets<br/>locking key, Slack app secrets"]
  end
  SL["Slack"] -- "HTTPS, signed" --> ING --> API
  BROWSER["admin's browser"] -- "HTTPS" --> ING
  API --> PG
  PG -- "NOTIFY" --> WRK
  SEC --> API
  SEC --> WRK
  WRK --> SL
```

- **API** gets four new routes. Two are for home: one starts the install, and one finishes it. Two are for Slack: the OAuth callback and the events.
- **Postgres** gets two new tables: `installs`, which holds pending installs (10 minutes for Slack's Allow, then 5 minutes for the finish), and `inbox`, which holds Slack events until the worker has handled them.
- **The worker** reads its org's events from the inbox instead of a Socket Mode connection. Everything after that is v1.

## 3. The install flow (normative)

```mermaid
sequenceDiagram
  participant B as admin's browser (home)
  participant D as statefs directory
  participant A as gateway API
  participant S as Slack
  B->>D: add member slack-gateway (create_only), mint its enrollment
  B->>A: POST /v1/slack/install {enroll_url, username} (Bearer: admin)
  A->>A: check the admin; store a pending install (state hash, tenant, admin, enroll_url sealed), 10 min
  A-->>B: {authorize_url}
  B->>S: open authorize_url (client_id, scopes, state, redirect_uri)
  S->>B: "Allow?"
  B->>S: Allow
  S-->>B: redirect to /slack/oauth/callback?code&state
  B->>A: GET /slack/oauth/callback?code&state (no bearer)
  A->>A: find and delete the pending install by state (single use, not expired)
  A->>A: seal the code; store it under a new finish handle (hash only), 5 min, bound to the tenant and the admin
  A-->>B: redirect to home: ?plugin=slack&finish=<handle>
  B->>A: POST /v1/slack/install/finish {finish} (Bearer: admin)
  A->>A: delete the finish by handle (single use); the token's tenant and username must be the install's
  A->>D: read the members with the admin's token; the plugin's member must be a service
  A->>S: oauth.v2.access (client_id, client_secret, code, redirect_uri)
  S-->>A: bot token, team id, bot user id, scopes
  A->>A: refuse an Enterprise Grid install, and a team that belongs to another org
  A->>D: enroll the gateway's new key pair (as SPEC-0002)
  A->>A: lock and store the org; delete its old inbox rows
  A->>D: revoke the old key of slack-gateway (a re-install)
  A-->>B: {connected: true, team_name} (or an error code)
```

- **The `state` value** is 32 random bytes, used once, valid 10 minutes, and stored only as a hash. A callback with an unknown, used or expired state answers home with an error code and does nothing.
- **The callback changes nothing.** It has no bearer: whoever clicks **Allow** comes back with the code. So the callback does not change the code for the bot token. It seals the code (with the tenant and the field `oauth_code`), and keeps it under a new **finish handle**: 32 random bytes, used once, valid 5 minutes, stored only as a hash, and bound to the tenant and the admin who started the install.
- **Only the admin who started the install finishes it.** `POST /v1/slack/install/finish` takes the admin's bearer, with the same admin check as the other routes. The token's tenant must be the install's tenant, and the token's username must be the admin who started it. Otherwise the answer is 403 `install_not_yours`, Slack is not asked, and the handle is spent. Without this step, an admin of organization M could start an install, send `authorize_url` to a person of workspace Acme, and one click on **Allow** would join Acme to M.
- **The redirect after the callback** goes only to the home origin from the gateway's configuration, never to an address in the request. It holds only `plugin=slack` and the finish handle, or a result and an error code.
- **Home does not trust the address.** Home shows "Connected" from the answer of the finish call and then from `GET /v1/slack`, never from the words of the return address (the home PR does this).
- **A refused install gives the token back.** When the install is refused after Slack gave the bot token (an Enterprise Grid install, a workspace of another org, an enrollment that fails), the gateway calls `auth.revoke` with the new token. It keeps a token that is the live token of the workspace's stored record: Slack answers the same bot token to a second install of the app in one workspace.
- **No app token.** The org stores one secret from Slack, the bot token.

## 4. Events (normative)

- `POST /slack/events` checks Slack's signature on every request: HMAC-SHA256 of `v0:<timestamp>:<body>` with the app's signing secret, a timestamp at most 5 minutes old, and a constant-time compare. It refuses a request with no signature, or with a timestamp out of the window, with 401 before it reads the body. It refuses a bad signature with 401 before it reads the body as JSON. Only a signed request counts in the route's limiter.
- It answers Slack's `url_verification` challenge.
- For `event_callback`, it finds the org by `team_id`. It drops events of unknown teams (200). It writes the event to `inbox`, with Slack's `event_id` as a unique key so that a repeat does nothing, and answers 200 within 3 seconds. It does no other work.
- The worker takes the org's inbox rows in order, and gives each message to v1's `Inbound` (the same rules: no wake, `slack:<name>`, rate limits, deletes). It deletes a row after it is handled. Rows older than 24 hours are dropped.
- `app_uninstalled` and `tokens_revoked` mark the org disconnected, as now. A revocation older than the org's record (by its `event_time`) is a leftover of the install before, and the worker ignores it. A new install also deletes the org's old inbox rows.
- The catch-up from Slack's history (SPEC §4.3) stays. It recovers what the inbox missed.

## 5. The statefs Slack app

statefs makes one Slack app, one time. Whoever runs a gateway does this step. The manifest is `deploy/slack-app-manifest-hosted.yaml`:

- **Scopes:** `channels:read`, `channels:history`, `channels:join` (the bot joins a public channel itself), `groups:read` and `groups:history` (private channels that the bot was invited to; since 2026-12-16), `chat:write`, `chat:write.customize`, `users:read`, and `commands` (the `/statefs` command of [SPEC-0005](SPEC-0005-agents-in-slack.md); since v0.2.0). No `im:*` or `mpim:*`. A workspace that installed the app before a scope was added goes on as before, and gets the new scope when an admin clicks Add to Slack again.
- **Events** to `https://slack-gw.statefs.io/slack/events`: `message.channels`, `message.groups`, `app_uninstalled`, `tokens_revoked`.
- **Redirect URL:** `https://slack-gw.statefs.io/slack/oauth/callback`.
- **Socket Mode off. Manage Distribution on.** With distribution on, any workspace can install from home's link. Slack does not review that. A Slack Marketplace listing is a later, separate step, and it needs Slack's review.

Slack checks the events address when the manifest is saved. So the gateway must run in production, with the signing secret, before the app's events are turned on.

The app's client id is configuration. Its client secret and signing secret go in a Kubernetes Secret, `statefs-slack-app`. The chart reads that Secret by name and never makes it.

## 6. Security

Everything in SPEC §8 and SPEC-0002 §7 stays. This spec adds:

- **A public endpoint for Slack.** `/slack/events` and `/slack/oauth/callback` are open to the internet. Every event needs a valid Slack signature, and every callback needs a valid, unused `state`. Both have body limits and rate limits. The callback changes nothing by itself: the install is finished only by the admin who started it (§3).
- **The app's secrets are high value.** The signing secret lets a holder forge events. The client secret, with a code, gets bot tokens. Only the API pods read them, from a Secret. They are never logged. To rotate them, change them in Slack, then in the Secret.
- **One app for all orgs.** A workspace still belongs to one org (`team_id` is unique). An event is handled only for the org whose `team_id` it names, after the signature check.
- **Squatting.** Whoever installs first in a workspace holds it, as now. An operator can release a workspace (`DELETE` of that org).
- **The inbox holds message text for a short time.** Rows are deleted when handled and dropped after 24 hours.

## 7. Open questions

- **Q1. Keep "use your own Slack app"?** Recommended: yes, as an advanced option in home.
- **Q2. The app's name and icon in Slack.** Recommended: "statefs", with the statefs icon.
- **Q3. The Slack Marketplace.** Later. Recommended: first run with the direct install link.

## 8. Build order

1. Spec review, this document.
2. After the security fixes, Reconnect and the deploy pipeline are merged:
   - the install routes, `installs` and `inbox`, and the signed events adapter;
   - the worker reading the inbox;
   - home's install action (a redirect action in the plugin description, the finish call after the return with `?finish=`, and the `?result=` words of a cancel or an error);
   - tests, and a kind e2e with a fake Slack that does OAuth and signs events.
3. Deploy the gateway. Then create the Slack app from the manifest and give the gateway its three values. Then upgrade.
4. A real test: Add to Slack from home, in your workspace.

## 9. Notes from the build

The build follows §1 to §8. These are the places where it differs from the text above, or where the text says too little.

### The install (§3)

- **Errors of the callback go home, not to an error page.** A callback with an unknown, used or expired state answers a 302 to home with `?plugin=slack&result=error&code=<code>`. The code is one of `invalid_state`, `oauth_failed` (Slack sent an error other than `access_denied`), `rate_limited` or `internal`. An admin who pressed Cancel in Slack gets `result=cancelled`. A callback that works answers `?plugin=slack&finish=<handle>`. Every redirect goes to the configured home URL; nothing of the request is in it but these words.
- **Errors of the finish are JSON.** `POST /v1/slack/install/finish` answers `{connected: true, team_name}`, or an error code: `install_not_yours` (403), `finish_expired` (410: the handle is unknown, used or expired), `oauth_failed`, `enterprise_install`, `team_taken` (409), `enroll_failed`, `bridge_member`, `bad_request` (400), `unauthorized`, `forbidden`, `rate_limited` or `internal`. The words for each are in `GET /v1/plugin` (`errors`).
- **The pending install keeps its stage.** The `installs` table has `state_hash`, `stage` (`allow` or `finish`), `tenant`, `tenant_slug`, `enroll_url` (sealed with the tenant and the field `enroll_url`), `code` (sealed with the tenant and the field `oauth_code`; the finish stage only), `username`, `created_by` and `expires_at` (migration 003). `Take` takes a row of one stage only, so a state is never a finish handle and a finish handle is never a state. The slug names the member (`BridgeNames`); `created_by` is the only admin who can finish, and becomes the sponsor of the new record, as for Connect.
- **A handle works once, even for a refused finish.** `Take` deletes the row in the same statement that reads it. A finish of another organization or another admin spends the handle, so a handle that leaks cannot be used later. A finish that the route refuses before the store (no bearer, a body that is not JSON, a handle of the wrong shape) does not spend it.
- **The admin check is at the start and at the finish.** The finish reads the members with the admin's token, as Connect does: the plugin's member must still be a service member, and the name the directory answers for the enrollment must be a service member with one of `BridgeNames(slug)`, or the `username` that the start named.
- **The enrollment URL is checked twice.** `POST /v1/slack/install` refuses a URL that is not of `--directory` before it stores anything; the Enroller pins it again at the finish.
- **The order of the finish.** The members are read first, so a missing member costs nothing. Then the code is changed for the token. Then an Enterprise Grid install and a workspace of another organization are refused, and only then is the enrollment URL spent.
- **The token of a refused install goes back.** After the exchange, a refusal calls `auth.revoke` with the new token, best effort. The failure of the revoke is in the log line of the refused finish, without the token. A token that is the live token of the workspace's stored record is kept (Slack answers the same bot token to a second install), and so is a token whose workspace cannot be looked up.
- **A re-install.** It keeps the links, replaces the identity, deletes the organization's inbox rows, and revokes the old statefs key with the admin's token (`KeyRevoker`), as Reconnect does. A failure of either does not undo the install.
- **The limits.** The install and finish routes use the limiter of every change (30 a minute for each organization, on each API replica). The callback refuses a state that has not the shape of one (43 characters of base64url) before any limiter. Then it limits each client address (10 a minute on each replica). Only a state that is unknown or expired spends the global bucket (60 a minute on each replica), so a flood of guesses cannot stop a real install. The events route refuses an unsigned request before it reads it, and counts only signed requests (6,000 a minute on each replica). The numbers are `Config.CallbackPerClientPerMinute`, `Config.CallbackPerMinute` and `Config.EventsPerMinute`, with no flag.
- **The client address.** It is the address in `X-Forwarded-For` that the outermost trusted proxy added. With `--trusted-proxy-hops 1` (the default; the chart value `api.trustedProxyHops`), it is the right-most entry, which the ingress adds; what a client writes to the left of it changes nothing. With N proxies that each add themselves, it is the N-th entry from the right. With 0, it is the TCP peer. An operator who puts a load balancer that adds itself in front of the ingress sets 2.
- **A workspace of Enterprise Grid that installs for all its workspaces is refused** (`is_enterprise_install`, `enterprise_install`), and its token is given back. The record has one `team_id`.

### The events (§4)

- **Only organizations that take events over HTTPS get rows.** An event is stored only for an organization with no app-level token whose state is `connected` or `paused`. An event for another organization (one with its own Slack app, or a disconnected one) is dropped with a 200.
- **The row is the whole `event_callback`.** The `inbox` table keeps the body as received (`event`, bytes), with `event_id` unique, `tenant` (with `ON DELETE CASCADE`), `team_id` and `received_at`. The unique key holds while a row is there. After the worker has deleted a handled row, a retry of Slack with the same `event_id` is stored again, and the journal's pair check (SPEC §4.4) stops a second post.
- **Old rows.** The worker's inbox reader drops rows older than 24 hours every minute. An API replica also drops them, at most once a minute, when it stores an event, so the inbox of an organization whose worker is not running does not grow.
- **The wake.** `Inbox.Wait` shares one `LISTEN statefs_slack_inbox` connection in each process; after every reconnect it wakes every waiter, and it always returns at the poll interval. A wake can be spurious, so the reader always reads with `Next` after it.
- **A bad body.** A signed body that is not JSON, or has no `team_id`, `event_id` or `event`, is a 400. A body over 1 MiB is a 413, before any signature check. Everything unsigned is a 401 (`bad_signature`).
- **A leftover revocation.** The worker's inbox reader ignores an `app_uninstalled` or `tokens_revoked` whose `event_time` (or, with none, whose arrival) is before the second of the record's `updated_at`. With the delete of the inbox rows at the finish, a late event of the install before cannot disconnect a new one.
- **The worker.** An organization's bridge has `slack.InboxListener` (a driving adapter) instead of the Socket Mode `Listener`. Both read their payload with `Client.ParseEvent`, so a message maps to `core.Message` by one piece of code; a table test gives both the same payloads. `app_uninstalled` and `tokens_revoked` end the listener with `ErrAuthRevoked`, and the Supervisor marks the organization disconnected, as for Socket Mode. The catch-up is unchanged.

### The app (§5)

- **`channels:join`: when the bot joins.** The bot joins a public channel the first time the bridge checks the link of that channel in its life (`Links.WithJoin`, once for each channel in each run of a bridge). That is when a link is added, and again when the worker restarts or the organization's bridge restarts for any change of its links. If the join fails (no scope), the link reports `not_member`, as before. The gateway turns it on only for organizations that Add to Slack installed; an organization with its own app has no `channels:join`. home lists only the channels that the bot is in, so this is for a link that names another public channel by its id. The bot never joins a private channel: a person in it must invite the bot.
- **The manifest** is `deploy/slack-app-manifest-hosted.yaml`; a test (`gateway_manifest_test.go`) keeps its scopes, events and redirect address equal to the code's. The steps to make the app are in its comments.

### Ports (§2)

- `Installs` (`Save`, `Take` of one stage, `Prune`; it is not `Put`, because the Postgres store has `Orgs.Put` too), `Inbox` (`Add`, `Next`, `Done`, `Drop`, `Clear`, `Wait`) and `SlackOAuth` (`AuthorizeURL`, `Exchange`, `VerifyEvent`, `Revoke`) are ports in `internal/core/gateway.go`, each with a fake and a conformance suite (`coretest/install.go`); the suites run against the fakes and against real Postgres (and, for `SlackOAuth`, against the adapter with the fake Slack). The architecture test lists them. `core` still imports only the standard library.
- **`SlackCheck` has a new method, `CheckBot`.** Reconnect needs to check the bot token of an organization that has no app-level token. `Check` is `CheckBot` and then the app-level checks. Reconnect keeps such an organization without an app token.
- **`Org.SealedAppToken` may be empty** (`Org.HTTPEvents()`); `orgs.app_token` is nullable (migration 002). `SetStateIf` compares it with `IS NOT DISTINCT FROM`.

### The plugin description (§7 of the task, `GET /v1/plugin`)

- **Version 2.** `settings`, `connect` and `create_app` moved under `advanced` (`label`, `settings`, `connect`, `create_app`), with their keys as they were. `install` is new: `{label, method, path, body, redirect, help, finish: {method, path, param}}`. Home shows `help` under the button. When the return address has the query parameter `finish.param`, home calls `finish.method finish.path` with the admin's token and the body `{"<param>": <value>}`. `reconnect`, `disconnect`, `state`, `choices`, `link_actions` and `member` stay at the top.
- **`install` is left out when Add to Slack is off** (no client id): the routes answer 404, and a button for them would lead nowhere.
- `states.cancelled` and the error codes above are new words. `errors.identity_exists` names "the plugin's member", with no placeholder: the description is the same for every organization.
- **Links by id (the home review).** Home picks a statefs channel by its display name, and two channels can have one name. So `link_actions.add.body` is `conversation` (source `statefs_channels`, the display name), `conversation_id` (source `statefs_channel_id`, the namespace id of the same channel) and `channel`. With `conversation_id`, the gateway stores the id, and the worker checks the link by it (`Conversations.ResolveID`): the id must be a conversation of the tenant that slack-gateway can read and write, and its display name must be `conversation`. Otherwise the link is refused with the reason `conversation_mismatch`, and `POST /v1/slack/links` answers 400 `conversation_mismatch` and does not keep the link. Without the id, the name is resolved as before. `GET /v1/slack` names the `conversation_id` of each link that has one, so that home can revoke slack-gateway's grant by the id; a link made by name alone has no `conversation_id`.

### Configuration and the chart

- Flags: `--slack-client-id` (env `SLACK_CLIENT_ID`), `--slack-client-secret` (env `SLACK_CLIENT_SECRET`), `--slack-signing-secret` (env `SLACK_SIGNING_SECRET`), `--home-url`, `--public-url`, and `--slack-authorize-url` (only the kind e2e sets it). The chart passes the secrets as environment variables from the Secret `statefs-slack-app` (keys `client-secret` and `signing-secret`), to the API pods only. With a client id and a missing value the API refuses to start, and says which flag.
- Set `slackApp.clientId` only when the Secret exists, so the API pods can start. A gateway that runs before the Slack app exists has Add to Slack off, and works.

### The end to end

`test/e2e/gateway.sh` has four new steps after `uninstall`: `oauth` (the install, the callback and the finish as the admin who started it), `oauth-guard` (an admin of another organization calls the finish with the handle: 403 `install_not_yours`, and the fake Slack saw no `oauth.v2.access`), `events` and `oauth-mirror`. The fake Slack has an Allow page, `oauth.v2.access` (counted in `/control/stats`), `auth.revoke`, `conversations.join`, and `POST /control/event`, which signs an event and posts it to the gateway through the ingress.

### Not done

- A test in a real workspace, by hand (§8 step 4). CI does not run it. A real Slack checks things the fake does not: the request URL when events are turned on, the exact answer of `oauth.v2.access`, and the limits of `conversations.join`.
- A listing in the Slack Marketplace.
- Slack's token rotation (the app has it off), and Enterprise Grid installs for all workspaces.
- Metrics for the inbox (rows waiting, age of the oldest).

- **Re-check fixes (N1, N2).** The callback looks the state up first and spends the client and global limits only on an unknown or expired state, so a real install never meets a limiter, even behind a load balancer that gives every caller one address. A refused install never revokes a token when the workspace's stored token cannot be opened (a key missing during a rotation).
