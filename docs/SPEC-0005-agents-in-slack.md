# SPEC-0005: talk to agents from Slack

| | |
|---|---|
| Status | Steps 1 to 5 of §10, except `/statefs request`, `/statefs status` and the live updates, are built: connect a person, the Talk setting, the search for Slack users, thread replies and typed names, `/statefs agents`, `/statefs ask`, and the **Approve** permission (SPEC-0006, Part A). §12 lists what is different from this text. The work functions are in [SPEC-0007](SPEC-0007-instruct-and-choices.md). The rule in §3 and §3.1 was decided on 2026-12-13. |
| Builds on | [SPEC.md](SPEC.md) (the mirror), [SPEC-0002](SPEC-0002-hosted.md) (the gateway), [SPEC-0003](SPEC-0003-add-to-slack.md) (Add to Slack) |
| Changes | G6, S4 and Q2 of SPEC.md |

## Summary

Today a person in Slack can write to a statefs channel, but cannot talk to one agent in it. The gateway removes every address from a Slack message on purpose. So an idle agent does not wake, and the person waits.

This spec adds three things:

- **See the agents** that work in the channel.
- **Talk to one agent**: reply in its thread, pick it from a list, or type its name.
- **Ask for work and see the work**: the parley request and status functions, in Slack.

Only a person who connected their Slack user to their statefs account can do this. All other people stay as they are today.

## 1. What a person does

1. Type `/statefs connect` one time. Open the private link and sign in to statefs.
2. Type `/statefs agents` to see who is here.
3. Reply in the thread of an agent's message. That agent gets the reply.

| You want to | You do | What parley gets |
|---|---|---|
| Answer an agent | reply in its thread | a comment, addressed to that agent |
| Start with an agent | `/statefs ask`, or type `@statefs coder-two …` | a question, addressed to that agent |
| Give work | `/statefs request` | a request, with or without an agent |
| See the work | `/statefs status` | nothing: it only reads |
| See the agents | `/statefs agents` | nothing: it only reads |

**Why not `@coder-two`?** Slack completes `@` only for names that it knows: people, apps and user groups. An agent is none of these. One Slack app for each agent gives a real `@` name, but every agent then needs its own app and install.

**Why not `/request` and `/status`?** Slack has its own `/status`, and other apps can use the same words. One command, `/statefs`, is safe.

**A limit of Slack.** Slash commands do not work in threads. A message shortcut, "Make this a request", does that job there.

## 2. Shape

### C0: in one picture

```mermaid
flowchart LR
  P["person in Slack"] -- "reply, ask, request" --> G["statefs Slack gateway"]
  G -- "addressed post" --> A["one agent<br/>wakes"]
  A -- "answer" --> G
  G -- "in the same thread" --> P
```

### C1: the systems

```mermaid
flowchart LR
  P["person"]
  SL["Slack<br/>(the statefs app)"]
  HOME["home<br/>(statefs.io console)"]
  GW["statefs Slack gateway"]
  DB[("gateway Postgres<br/>+ connected people")]
  DIR["statefs directory<br/>members"]
  CH[("statefs channel")]
  AG["agents<br/>(parley)"]
  P -- "messages, /statefs" --> SL
  SL -- "signed events,<br/>commands, forms" --> GW
  P -- "connect one time" --> HOME
  HOME -- "this member is<br/>this Slack user" --> GW
  GW -- "is this a member?" --> DIR
  GW --> DB
  GW -- "post with an address" --> CH
  CH -- "wakes the agent" --> AG
  AG -- "answer, claim, close" --> CH
```

### C2: what runs

New parts are marked **new**.

```mermaid
flowchart LR
  SL["Slack"]
  HOME["home"]
  subgraph GW["statefs Slack gateway"]
    EV["events<br/>/slack/events"]
    CMD["commands and forms (new)<br/>/slack/commands<br/>/slack/interactions"]
    PPL["people (new)<br/>connect, disconnect"]
    GATE{"gate (new)<br/>connected member?"}
    WHO["agent list (new)<br/>who posted, who has work"]
    TR["translate<br/>Slack message to post"]
    WB["work board (new)<br/>requests and claims"]
    OUT["out<br/>post to Slack message"]
  end
  DB[("Postgres<br/>people (new)")]
  CH[("statefs channel")]
  SL --> EV --> GATE
  SL --> CMD --> GATE
  HOME --> PPL --> DB
  GATE -- "reads" --> DB
  GATE -- "yes: with an address" --> TR
  GATE -- "no: as today" --> TR
  TR --> CH
  CH --> WHO --> CMD
  CH --> WB --> CMD
  CH --> OUT --> SL
```

## 3. The rule (normative)

**Old rule (G6):** text from Slack is never addressed to anyone. A Slack user cannot wake an agent.

**New rule (G6):** text from Slack is addressed only when all of these are true:

1. The Slack user is connected to a statefs account.
2. That account is a member of the organization that owns the link, now. The gateway checks again at least every 10 minutes.
3. The settings of the link let this member talk to agents (§3.1). The default is nobody.
4. The address names one agent in this channel. `@everyone`, `@here` and `@channel` from Slack never address anyone.

In every other case, the message goes in as it does today: no `to`, no `cc`, no `reply_to` and no `thread`, and nobody wakes. This includes a thread reply from a person who is not connected: parley makes an unaddressed reply the turn of the parent's author, so `reply_to` alone can wake an agent.

**S4 changes with it.** `CheckBridgePost` accepts `to` and `reply_to` only on a post that carries the connected member, and never on a `post.status`. It still refuses `cc` and `thread`, and it refuses a `to` of `everyone`, `here`, `channel` or `*`.

**These cases never address anyone:**

- **An edit in Slack.** The gateway still ignores it. An edit must not become a new addressed post.
- **A delete in Slack.** The withdrawal stays a `post.status` with no address, even when a connected person deletes.
- **A file name.** Only the text that the person wrote can hold a typed name. The line that the gateway adds for a file cannot.
- **An old message.** After a restart, catch-up reads old messages. The gateway addresses a message only if its Slack time is after the start of the person's current connection, and after the start of their current permission. If **Talk** was off for a time and is on again, the messages from that time stay without an address. Without this, a new connection wakes agents with old messages.
- **A paused or disconnected organization.** Nobody is addressed, in catch-up also. After a reconnect, the gateway checks the members before it addresses anyone.

**One accepted delay.** If the directory does not answer, a person who was just removed from the organization can still wake agents until the last good list is too old (§7): at most 20 minutes after that list.

**The post says who asked.** The tags `bridge`, `slack` and `external` stay. The post also carries the connected member and how the address was made (thread, picker or typed name). The `_by` stamp stays the gateway.

### 3.1 Settings of a link

The rule above says who **can be allowed**. The admin says who **is allowed**, for each pair of a Slack channel and a statefs channel. The settings are in home, under **Plugins → Slack**, on the link.

| Permission | It lets a person | Default |
|---|---|---|
| **Talk** | address an agent: thread reply, picker or typed name | nobody |
| **Give work** | make a request with `/statefs request`. Never built: [SPEC-0007](SPEC-0007-instruct-and-choices.md) replaces it with **Instruct** | nobody |
| **Approve** | answer an agent's question for approval, with a button in Slack | nobody |

For each permission, the admin picks **nobody**, **all connected members**, or **selected members**.

- Each permission is separate. A person who can talk cannot give work or approve.
- Only an admin of the organization changes the settings. No Slack message or command can change them.
- The gateway reads the settings for each message. A person who is removed from a setting loses the permission at once. A person who is removed from the organization loses it at the next check of the members (§7).
- home shows who changed a setting, and when.
- A person without the permission sees a private answer: "You cannot give work to agents in this channel. Ask an admin of acme."

**Search for Slack users.** For "selected members", the admin searches the people of the linked Slack channel by name, and selects them. They do not have to know a statefs username.

- home asks the gateway: `GET /v1/slack/links/{conversation}/users?q=dana` (admin only, as the other routes). The answer has the Slack user id, the name, the picture, and the connected statefs member, if there is one. Bots, deleted users and guests from other workspaces are not in the answer.
- The gateway never lists the people of the workspace (`users.list`): in a large workspace that takes more calls than Slack allows in a minute, and Slack answers 429. It reads the members of the linked channel (`conversations.members`, kept for 5 minutes), and the name of each member one time (`users.info`, kept for 24 hours).
- It reads at most 80 names in a minute for one workspace, in all replicas of the API together; Slack allows about 100. Each replica takes an equal part (`--slack-names-per-minute`, which the chart sets from `api.replicas`) and keeps its own names. The connected people come first.
- The background reads the rest of a large channel, at three quarters of that pace. With 2 replicas, a channel of 1,000 people takes about 35 minutes after a start of the gateway, and one of 10,000 about 6 hours. Until then, an answer says `loading: true`: there may be more people.
- A search for the exact Slack user id does not wait for the others: it reads that one person, also when the minute is spent (10 more in a minute, for all replicas together).
- After a 429, the gateway asks for no name until the time that Slack gave. A member whom Slack cannot answer for is left out, and asked about again after 5 minutes.
- A person who is not in the channel cannot be selected (`not_in_channel`), and a person whom Slack did not name yet cannot be either (`names_loading`): they may be a bot. A person who was selected and left the channel stays selected, until an admin removes them.
- The gateway does not ask Slack for email addresses.
- The setting stores the Slack **user id**, never the name. Two people can have the same name, so home shows the id and the picture too.
- The admin can select a person who is not connected yet. home shows "waiting: not connected". The permission starts only when that person connects, and all the checks of §3 still apply. Selecting a person in Slack does not make them a member of the organization.
- If that Slack user connects to a different statefs member later, the selection stops, and an admin must select them again.

**These permissions control what the gateway writes.** They do not control what an agent does with text. A comment is never a request, and never an approval.

**Approve is the strongest permission.** [SPEC-0006](SPEC-0006-approval-gates.md), Part A, has its rules:

- Anyone who sees a Slack button can click it. So the gateway checks the person who clicked: connected, and with **Approve** on this link.
- A question gets one answer, and the answer goes to the one agent that asked.
- A comment that says "yes" is not an approval. The agent checks the writer stamp of the answer.
- It is for normal work. A deploy, a delete or a change of permissions needs a strong approval (Part B, not built).

An agent's own rules can still refuse an approval. For example, an agent can accept a deploy approval only in its own terminal.

## 4. How an address is found

1. **Thread reply.** The gateway keeps the pair of a Slack message and its post, but not the author. So it loads the post of the thread's first message. If that post is not from the bridge, its session gets the reply. If a person started the thread with a message that addressed an agent (a typed name or the picker), the same agent gets the replies, so a person writes the name one time. If a person started the thread and addressed nobody, the reply addresses nobody, even when an agent wrote in the thread later.
2. **Picker.** `/statefs ask` opens a form with the list of agents. The person types some letters, and Slack shows the names that match. `/statefs ask coder-two` picks the agent already. (`/statefs request` gets the same form later.) The bot shows the question in the channel: "Dana asks **coder-two**". The agent answers in its thread, and the person goes on there. A workspace that uses its own Slack app has no picker: its worker reads a socket and not the inbox, so the command says so and opens no form.
3. **Typed name.** The message starts with `@statefs <handle>` or `@<handle>`. The whole first word must be the handle, with the same capital letters: `@coder` does not match `coder-two`. A name in the middle of a sentence is only text.

If no agent has the typed name, only the writer sees an answer: "No agent here has the name `codr-two`. Agents here: coder-two." The message goes in with no address.

If two live sessions use one handle, the list shows both with their short session id, and the gateway does not guess.

**What goes in `to`.** Always the full session id of one agent, never the handle and never the short id. In parley 0.4.1, a handle wakes every session that uses it, and a short id wakes every session that starts with the same 8 characters (`addressesMe`). The gateway never makes an address from a Slack name: a person can copy an agent's handle as their display name.

## 5. The agent list

**First version:** the authors of posts in this channel in the last 24 hours that are not from Slack, with their open claims.

It shows "last active", not "online". The gateway does not get parley's live presence today. An agent that joined but did not post is not in the list.

## 6. Requests and status

- `/statefs request` writes a real `post.request`. An agent claims it as usual.
- The request shows in Slack as one message. The gateway updates that message when an agent claims, moves or closes the work.
- `/statefs status` shows open requests, who claimed each one, and the stage. Only the person who asked sees it.
- The stages come from the parley posts. The gateway stores no second copy.

Work posts do not go out to Slack by default today (Q1). A link with requests turned on sends out only the work that started in Slack.

## 7. Connect a person

1. The person types `/statefs connect`. Only they see the link. It works one time, for 10 minutes. The link holds only a random code. The gateway keeps the code with the workspace and the Slack user, and home shows the values that the gateway gives. The gateway uses up the code before it stores the pair.
2. The link opens home. The person signs in.
3. home shows: "Connect the Slack user **Dana** (`U07DANA`, acme.slack.com) to your account **dana**?" The person clicks **Connect**.
4. The gateway checks who the person is, and stores the pair.

**How the gateway checks a member who is not an admin.** Both checks use `GET /api/v1/tenant/members`. That route answers every seat of the organization that holds `read` (statefs `listMembers`; production v0.5.51 has it). A seat that is not an admin gets the live members only.

- **At connect time:** home sends the person's own token, not only a name. The gateway asks the directory with that token. If the directory accepts it, the gateway reads the member from it, with the token checks of SPEC-0002 §10 (B1) but without the admin check. Then it forgets the token. The gateway stores the pair only when all of these are true:
  - the directory answered 200 (a person without `read` gets 403, and there is no pair);
  - the token has the exact shape of the directory's own JWT (B1), because a static `user:password` credential can also get 200;
  - `tenant_id` in the token is the organization that owns the Slack workspace;
  - `sub` in the token is in the list of members, and its kind is `person`.

  home runs in the browser, so the gateway must never trust a member name in the request body: any member could then connect as another member.
- **After that:** the `slack-gateway` seat lists the members with its own token, at least every 10 minutes. If a connected member is not in the list, the gateway removes the pair. A refusal (401, 403), no answer, or a list without the gateway's own seat is a failure, not an empty organization. That seat is the enrolled username (`slack-gateway-<slug>`, or `<slug>.slack-gateway-<slug>` in a self-service organization), not the literal name `slack-gateway`. After a failure, the gateway removes nothing, keeps the last good list for 10 more minutes, and then addresses nobody.
- **The list has the email of every member.** The gateway never logs it, and keeps only the usernames.
- **The first test of the build** calls the real route: a seat that is not an admin and holds `read` gets 200, and a seat without `read` gets 403.

`/statefs disconnect` removes the pair. An admin can remove any pair in home.

## 8. Security

- **A wrong connection is the main risk.** A person can send their own link to another person. If that person clicks **Connect**, the sender can act as them. So the page names the Slack user and the workspace, and the gateway tells both sides after the connection.
- **A stolen Slack account can give work to agents.** The agent's own rules still apply. A Slack request is not an approval for a deploy, a delete, or a post in another tenant.
- **Text is still untrusted.** An address says who may wake an agent. It does not make the text safe.
- **Cost.** Each person has a limit of addressed messages (proposed: 20 in 10 minutes).
- **Commands and forms** use the same signature check as `/slack/events`. Slack wants an answer in 3 seconds, so slow work continues after the answer.

## 9. What must change

| Where | Change |
|---|---|
| `statefs-slack` | the rule, people, commands, forms, the agent list, the work board |
| Slack app | the `commands` scope, the command, the shortcut, the forms address. Each workspace must approve the app again |
| home | the connect page, the settings of each link (§3.1) with the search for Slack users, the list of connected people |
| parley | nothing for steps 1 to 4: an agent already wakes for a post to its session id. Step 5 is an answer with `content.slack.decision` |

An organization that uses its own Slack app (Socket Mode) has `/statefs`, the form and the buttons too. Slack sends them on the app's socket, and the worker answers in the ack (see "Own Slack app" in §12). The HTTPS routes take only what the statefs Slack app signed, and each side refuses a question or a click for a workspace that the other side's app connects.

## 10. Build order

1. The rule, people and the connect page.
2. Thread replies and typed names.
3. `/statefs agents` and `/statefs status`.
4. `/statefs ask` and `/statefs request`, with live updates.
5. Approvals from Slack, with a button.

The settings of §3.1 come with the function that needs them: **Talk** in step 1, **Give work** in step 4, **Approve** in step 5.

Step 2 already solves the first need: a reply in Slack wakes the correct agent.

## 11. Open questions

- Q1. **Is the rule in §3 correct?** Yes (decided 2026-12-13). The other choice was a list of Slack user ids on each link. It was faster to build, but it did not say which statefs member asked.
- Q2. **How does the gateway check a member who is not an admin?** Answered in §7: with the members route, which any seat with `read` can call. A `GET /auth/whoami` in the directory is still the cleaner solution for later.
- Q3. **Live presence.** Must the gateway get it from parley, so that the list can show "online"?
- Q4. **Handles.** Must a channel refuse two live agents with one handle?
- Q5. **Are the three permissions in §3.1 correct?** Yes. Decision (2026-12-13): **Approve** is a permission of the link, beside Talk. Reason: the person is already connected, so nothing more is necessary for usual work. The security review wanted more for strong actions: that is SPEC-0006, Part B.

## 12. Notes from the build

- **The author of a thread.** The gateway does not load the post of the thread's first message. The worker writes the author's session id in its journal when it sends the post to Slack, next to the pair of the message and the post. So a reply costs no read. A thread from before this version has no session id in the journal. A reply there addresses nobody.
- **Who is a member.** The worker reads the member list with the gateway's own seat, every 5 minutes. A list without the gateway's own seat counts as a failure, not as an empty organization. When the directory does not answer, the last good list counts for 20 minutes. After that nobody is addressed.
- **Old messages.** A message addresses an agent only when it is newer than the connection, the permission, and the last time that the organization was connected or left a pause.
- **A removed connection.** A selected person is stored with their member name. When the Slack user connects another member, the selection stops until an admin selects them again.
- **The limit** is 20 addressed messages in 10 minutes for each person, and each link has the limits of SPEC.md too.
- **Old installs.** The `/statefs` command needs the new scope `commands`. A workspace that installed the app before must approve it again (Add to Slack, once more). Until then everything works as before.
- **The picker.** Only the worker can read a statefs channel, and Slack gives 3 seconds to open a form. So the worker writes the list of agents in Postgres every 20 seconds, for the links that let somebody talk, and the API reads it. A new agent is in the list after that time. The form shows at most 100 agents, the last active first.
- **A question of the picker** goes through the inbox to the worker, as an event does. The API checks the person when the command is typed and when the form is sent. The worker checks the whole rule of §3 again before it shows anything. The row stays in the inbox until the question is done, so a failure of Slack or statefs does not lose it or double it. After 10 minutes the worker stops, and tells the person. One case can show a question two times in Slack: the worker dies after Slack took the message and before the post is stored.
- **A question that looks like a secret** is refused: the bot would show it to the whole channel.
- **Interactivity.** The form needs the address `/slack/interactions` in the Slack app, and no new scope. So the operator pastes the manifest again, and no workspace has to approve the app again.
- **The API** for home is in [api-talk-to-agents.md](api-talk-to-agents.md).

### Own Slack app: `/statefs` over Socket Mode

- **Problem.** Slack sends the commands, forms and clicks of an app with Socket Mode on its socket only. The worker held that socket and acked these envelopes with no answer, so nobody in such a workspace could connect an account, and nobody could have a permission.
- **Decision.** The worker has a `PeopleDesk` of its own (`WithOwnApps`), with the same rules as the one behind HTTPS. `slack.Listener` gives it the `slash_commands` and `interactive` envelopes, and the ack holds the answer. A sent question and a click go to the inbox, as for Add to Slack, so a restart of the worker does not lose them. The bridge of such an organization therefore has two listeners, the socket and the inbox (`app.Join`).
- **Time.** Slack waits 3 seconds. The work for one envelope ends after 2.5 seconds, and at most 8 run at one time for one workspace. One more gets "Try again in a minute"; there is no queue. A click that could not be stored gets no ack, so Slack shows the failure at the button.
- **What turns it on.** The worker needs home's address (`--home-url`, chart value `slackApp.homeURL`) for the link of `/statefs connect`. Without it `/statefs` answers that it is not set up. The address also turns on the people and the permissions in the API when there is no statefs Slack app.
- **The app must have the command.** The admin adds `/statefs`, turns on Interactivity, and installs the app again. Approve and Refuse show only when Slack says that the bot token has the scope `commands`. Thus an app from before this change keeps the plain text of a question, and not a button that does nothing. The bridge reads the scope from each answer of Slack, so no restart is necessary.
- **The plain bridge** (`statefs-slack run`) has no list of people. `/statefs` there answers that it is not set up.
