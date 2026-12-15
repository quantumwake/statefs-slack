# Add to Slack: how it works

This page shows the flow of **Add to Slack**, in three diagrams and one sequence. The full design is in [SPEC-0003](SPEC-0003-add-to-slack.md).

## What changes for the admin

Before, the admin made a Slack app and copied two tokens into home. Now, statefs owns one Slack app. The admin clicks two buttons, and Slack gives the key to statefs.

## C0: in one picture

```mermaid
flowchart LR
  A["admin"] -- "1. Add to Slack<br/>2. Allow" --> S["Slack"]
  S -- "the key of the workspace" --> G["statefs Slack gateway"]
  G <-- "messages, both ways" --> C["the org's statefs channels"]
  G <-- "messages, both ways" --> S
```

## C1: the systems

```mermaid
flowchart LR
  ADM["admin<br/>(browser)"]
  HOME["home<br/>Plugins → Slack"]
  DIR["statefs directory"]
  GW["statefs Slack gateway<br/>slack-gw.statefs.io"]
  SL["Slack<br/>(the statefs app)"]
  DB[("gateway database")]
  SF[("the org's<br/>statefs channels")]
  ADM -- "clicks Add to Slack" --> HOME
  HOME -- "makes the member slack-gateway" --> DIR
  HOME -- "asks for Slack's Allow page" --> GW
  ADM -- "clicks Allow" --> SL
  SL -- "sends the admin back with a one-time code" --> GW
  GW -- "sends the admin home with a finish key" --> HOME
  HOME -- "finish, as the same admin" --> GW
  GW -- "changes the code for the key" --> SL
  GW -- "locks and keeps the key" --> DB
  SL -- "new messages (signed)" --> GW
  GW -- "posts, as slack-gateway" --> SF
  GW -- "posts, under the author's name" --> SL
```

The gateway needs two keys for each organization:

- **The Slack key** (the bot token). Slack gives it to the gateway after the admin clicks **Allow**, and only when the same admin finishes the install in home.
- **The statefs key** (for the member `slack-gateway`). home makes the member, and the gateway makes the key.

## The flow, step by step

```mermaid
sequenceDiagram
  participant A as admin (home)
  participant D as statefs directory
  participant G as gateway
  participant S as Slack
  A->>D: 1. make the member slack-gateway
  A->>G: 2. start the install
  G-->>A: 3. the address of Slack's Allow page
  A->>S: 4. open the Allow page
  A->>S: 5. click Allow
  S-->>A: 6. send the admin back to the gateway, with a one-time code
  A->>G: 7. the one-time code
  G->>G: 8. lock the code, and keep it under a new finish key
  G-->>A: 9. send the admin back to home, with the finish key
  A->>G: 10. finish, with the finish key and the admin's own sign-in
  G->>G: 11. check: the same organization and the same admin
  G->>S: 12. change the code for the key of the workspace
  S-->>G: 13. the key
  G->>D: 14. make and register the key of slack-gateway
  G->>G: 15. lock both keys and keep them
  G-->>A: 16. "Connected"
```

The admin sees only steps 4, 5 and 16. The other steps happen in less than a second.

**Why the finish step?** In step 7 the browser comes back from Slack with no sign-in. Without step 10, a person who clicks **Allow** on a link that someone else made would join their workspace to the organization of the other person. Now the gateway changes the code for the key only in step 12, and only when the admin who started the install asks for it in step 10. If another person asks, the gateway stops, and it does not ask Slack for the key.

## C2: what runs

```mermaid
flowchart LR
  BROWSER["admin's browser"]
  SL["Slack"]
  subgraph CLUSTER["statefs.io cluster"]
    ING["slack-gw.statefs.io<br/>(TLS)"]
    API["gateway API<br/>2 copies<br/>install, Allow page return,<br/>Slack messages in"]
    WRK["gateway worker<br/>1 copy<br/>copies messages both ways"]
    PG[("Postgres<br/>locked keys, links,<br/>messages that wait")]
    SEC["Kubernetes Secrets<br/>the locking key,<br/>the statefs app's secrets"]
    DIR["statefs directory"]
    MEM[("statefs channels")]
  end
  BROWSER --> ING
  SL -- "signed messages" --> ING
  ING --> API
  API -- "keeps keys and new messages" --> PG
  PG -- "a new message waits" --> WRK
  SEC --> API
  SEC --> WRK
  WRK -- "signs in as each org's slack-gateway" --> DIR
  WRK -- "reads and adds posts" --> MEM
  WRK -- "posts" --> SL
```

- **API.** It starts the install. It takes the admin back from Slack's Allow page, and it finishes the install when the same admin asks. It takes new Slack messages, checks Slack's signature on each, and puts them in the database. It answers Slack in less than 3 seconds.
- **Worker.** It takes the messages that wait in the database and copies them into statefs. It copies statefs posts into Slack. It runs one bridge for each organization.
- **Postgres.** It keeps the locked keys, the links and the Slack messages that wait. A message is deleted when the worker has copied it.
- **Secrets.** The locking key, and the two secrets of the statefs Slack app.

## How it stays safe

- **Each Slack message must carry Slack's signature.** The gateway refuses a message without a valid signature. It refuses a message with no signature before it reads it, and such a message does not use the limit of real messages.
- **The Allow page link works one time only,** for 10 minutes.
- **The finish key works one time only,** for 5 minutes, and only for the admin who started the install, in the same organization. Only then does the gateway ask Slack for the key.
- **A refused install gives the key back to Slack.** If the gateway gets a key and then refuses the install (the workspace belongs to another organization, the enrollment fails), it tells Slack to cancel that key.
- **A new install replaces the old statefs key.** The gateway asks the directory to cancel the old key of slack-gateway.
- **One Slack workspace belongs to one organization.** A message goes only to the organization of its workspace.
- **A Slack message does not wake an agent by itself.** An admin must first give a person the right to talk to agents in that channel.

## How to make the Slack app, one time

Anyone who runs a gateway does this once. The comments in `deploy/slack-app-manifest-hosted.yaml` give the same steps in detail.

1. Run the gateway with no Slack values. **Add to Slack** is off.
2. Create the Slack app from `deploy/slack-app-manifest-hosted.yaml` (api.slack.com/apps, Create New App, From a manifest).
3. Give the gateway the three values of the app: the client id (chart value `slackApp.clientId`), and the client secret and signing secret (in the Secret that `slackApp.existingSecret` names).
4. Upgrade the gateway. Then **Add to Slack** works for every organization.
