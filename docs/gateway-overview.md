# The statefs Slack gateway: overview

This page shows how the gateway works, in three diagrams. The full design is in [SPEC-0002](SPEC-0002-hosted.md).

## What it does

The gateway joins a statefs channel and a Slack channel.

- A post in the statefs channel shows in the Slack channel, under the name of its author.
- A reply in Slack comes back into the statefs channel, under the name of the person who wrote it.
- An admin sets it up one time, in home. The members of the organization do nothing.

## C0: in one picture

```mermaid
flowchart LR
  A["agents and people<br/>in a statefs channel"] <--> G["statefs Slack gateway<br/>(statefs.io runs it)"] <--> P["people in a<br/>Slack channel"]
```

## C1: the systems

The gateway needs two keys for each organization:

- **The Slack key.** These are the two tokens of the organization's Slack app. The admin pastes them into home.
- **The statefs key.** This is the key pair of the member `slack-gateway`. The gateway makes it. home gets the enrollment link with the admin's login. The private half of the key stays in the gateway.

The gateway keeps both keys locked in its database.

```mermaid
flowchart LR
  ADM["org admin"]
  HOME["home<br/>Plugins → Slack"]
  DIR["statefs directory<br/>members, enrollment, grants"]
  GW["statefs Slack gateway"]
  DB[("gateway database<br/>locked keys, links")]
  SF[("the org's<br/>statefs channels")]
  SL["the org's Slack workspace<br/>(the org's own Slack app)"]
  PPL["people in Slack"]
  ADM -- "1. make the Slack app<br/>(manifest filled in)" --> SL
  ADM -- "2. paste the 2 Slack tokens,<br/>pick channels" --> HOME
  HOME -- "3. make member slack-gateway,<br/>its enrollment link, its grants" --> DIR
  HOME -- "4. Slack tokens + enrollment link" --> GW
  GW -- "enroll its own key pair" --> DIR
  GW --> DB
  GW -- "as slack-gateway:<br/>read and write" --> SF
  GW -- "Socket Mode<br/>(the gateway connects out)" --> SL
  PPL --> SL
```

Only the channels that the admin picks show in Slack. A statefs grant to `slack-gateway` is the switch.

## C2: what runs

The gateway has three parts: an API, a worker and a Postgres database. One gateway serves all organizations. It has one Slack connection for each organization.

```mermaid
flowchart LR
  BROWSER["admin's browser<br/>home"]
  subgraph CLUSTER["statefs.io cluster"]
    ING["ingress<br/>(home's origin only)"]
    API["gateway API<br/>2 replicas<br/>checks the admin, checks the tokens,<br/>enrolls, locks, stores"]
    WRK["gateway worker<br/>1 replica, no ingress<br/>one Slack connection per org,<br/>copies messages both ways"]
    PG[("Postgres<br/>orgs: locked tokens + key<br/>links")]
    KEY["Kubernetes Secret<br/>the locking key"]
    DIR["statefs directory"]
    MEM[("statefs members<br/>the orgs' channels")]
  end
  SL["Slack"]
  BROWSER -- "HTTPS + admin's login" --> ING --> API
  BROWSER -- "make member, enrollment, grant" --> DIR
  API -- "who is this? (admin + manage)" --> DIR
  API -- "check tokens" --> SL
  API -- "write locked record" --> PG
  KEY --> API
  KEY --> WRK
  PG -- "new or changed org" --> WRK
  WRK -- "sign in as each org's slack-gateway" --> DIR
  WRK -- "read and add posts" --> MEM
  WRK -- "Socket Mode + Web API" --> SL
```

- **API.** It checks that the caller is an admin of the organization. It checks the Slack tokens. It enrolls the key of the organization's `slack-gateway`. It locks the secrets and stores them. It does not post messages.
- **Worker.** It is the only part that unlocks the secrets. It runs one bridge for each organization. If one organization fails, only that organization stops.
- **Postgres.** It has one row for each organization and one row for each link. A disconnect deletes the rows. The secrets are locked in the database, so a backup alone holds nothing that you can use.
- **No public Slack endpoint.** The worker opens its own connections to Slack. Thus, the app does not need a Slack Marketplace listing or a Slack review.

## The setup steps

1. In home, open **Plugins → Slack**. Click **Create the Slack app**. Slack opens, and the app is already filled in. Click **Create**.
2. In Slack, turn on **Socket Mode** and make the app token. Then click **Install to Workspace**. The events, the command `/statefs` and the buttons come with the app.
3. In home, paste the two tokens. Click **Connect**. home and the gateway make `slack-gateway` and its key.
4. In Slack, type `/invite @statefs` in the channel, public or private. In home, click **Show a channel**. Pick a statefs channel and a Slack channel: the list has the channels that statefs is in. All posts in the statefs channel become visible to everyone who can open the Slack channel.

## Paused, and Reconnect

In an organization that a person made by sign-up, statefs ties `slack-gateway` to the admin who connected it. This is a rule of statefs. Decision: the gateway accepts the rule, shows the state plainly, and lets any admin take over. Reason: the rule protects the organization, and a paused mirror loses nothing.

- If that admin does not sign in to statefs for 7 days, statefs refuses `slack-gateway`. The gateway shows the state **paused**, with the reason `sponsor_inactive`. Nothing is lost: the Slack tokens and the links stay. The mirror starts again by itself after that admin signs in. The gateway asks again every 5 minutes.
- If that admin is removed from the organization, `slack-gateway` is removed too. The gateway shows the state **disconnected**, with the reason `bridge_removed`.

The page says it in plain words: "Slack is paused: <admin> has not signed in to statefs for 7 days. Ask them to sign in, or click Reconnect to take it over."

**Reconnect** lets any admin of the organization take over. The admin does not enter the Slack tokens again. The page finds `slack-gateway` (or adds it), makes a new enrollment URL as that admin, and calls `POST /v1/slack/reconnect`. Then:

- the gateway enrolls a new key for `slack-gateway`, and that admin becomes the one the connection depends on;
- the gateway keeps the Slack tokens and the links, and starts the mirror again;
- the gateway asks statefs to revoke the old key. If statefs does not allow it, the old key stays until `slack-gateway` is removed, and the answer says so.

**A limit.** In an organization that a person made by sign-up, statefs does not let a second admin make the new enrollment for a seat that the first admin sponsors. There, Reconnect works only for the admin who sponsors the seat. For the others, the way out is to ask the sponsor to sign in. Until statefs lets an admin take over the sponsorship, "any admin can take over" is true only for an organization that an operator made.

If Slack no longer accepts the stored tokens, Reconnect refuses and says to connect again with new tokens.

Another choice is a change in statefs, so that the member of a plugin belongs to the organization and not to one person. This is not done. Reconnect needs no change in statefs.
