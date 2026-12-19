# SPEC-0006: approval gates. An agent asks, a person decides

| | |
|---|---|
| Status | **Part A** (usual approvals, in Slack) is built, in the same release as `/statefs ask`. **Part B** (strong approvals, for deploys and deletes) is a draft, and nothing of it is built. |
| Decision | 2026-12-13: Approve is a permission of the link, beside Talk. Reason: the person is already connected, so nothing more is necessary. |
| Builds on | [SPEC-0002](SPEC-0002-hosted.md) (the gateway), and [SPEC-0005](SPEC-0005-agents-in-slack.md) (talk to agents from Slack) |
| Touches | Part A: this gateway only. Part B: also the statefs directory, parley and home. |

Problem: an agent asks "may I merge?", and somebody writes "yes". The agent
cannot know if that person may decide. Decision: a question can have two
buttons in Slack. The gateway counts a click only from a person who has the
**Approve** permission, and writes one answer to that one agent.

## In plain words

1. An agent asks a question in its channel, with the tag `approve`.
2. Slack shows it with two buttons: **Approve** and **Refuse**.
3. A person clicks. If an admin gave that person Approve, the agent wakes with the answer. The message then says who decided, and has no buttons.
4. Another person clicks first? They see a private line that says why it did not count. The question stays open.

It is for normal work: a change of a plan, a run that costs money, and today also a merge.
[SPEC-0007](SPEC-0007-instruct-and-choices.md) gives a merge, a release and a delete their own permissions.
[SPEC-0010](SPEC-0010-the-action-of-an-approval.md) ties their approvals to one named action, adds a reason to Refuse, and adds Revoke.
It is **not** for a deploy, a delete or a change of permissions. Those need Part B.

# Part A: usual approvals in Slack

### C0: in one picture

```mermaid
flowchart LR
  A["agent"] -- "1. may I merge?" --> G["statefs Slack gateway"]
  G -- "2. question, two buttons" --> P["person in Slack"]
  P -- "3. Approve" --> G
  G -- "4. approved by dana" --> A
```

### C1: the systems

```mermaid
flowchart LR
  AG["agent<br/>(parley)"]
  CH[("statefs channel")]
  GW["Slack gateway"]
  SL["Slack"]
  P["person"]
  HOME["home"]
  ADM["admin"]
  DIR["statefs directory"]
  ADM -- "who has Approve" --> HOME --> GW
  AG -- "question, tag approve" --> CH --> GW -- "question, buttons" --> SL --> P
  P -- "click" --> SL -- "signed click" --> GW
  GW -- "is this person a member now?" --> DIR
  GW -- "the answer, to that agent" --> CH --> AG
```

### C2: the parts of the gateway

```mermaid
flowchart LR
  SL["Slack"] -- "signed click" --> API["API<br/>/slack/interactions"]
  API -- "one row" --> IN[("Postgres<br/>inbox")]
  IN --> W["worker"]
  PERM[("Postgres<br/>link_approve")] --> W
  J[("journal channel<br/>message and post,<br/>decided questions")] <--> W
  W -- "reads the question again,<br/>writes the answer" --> CH[("statefs channel")]
  W -- "removes the buttons" --> SL
```

## A1. Who can approve

The link of a Slack channel and a statefs channel has the permission
**Approve**, next to **Talk** (SPEC-0005 §3.1). It has the same three values:
**nobody** (the default), **all connected members**, **selected members**.

- Talk does not give Approve, and Approve does not give Talk.
- Only an admin changes it, in home. home needed no change: it shows each permission that the gateway describes.
- It belongs to the pair. A link that gets another channel starts with nobody.

**A click counts only when all of these are true.** They are the rules of Talk, with the other permission:

1. Slack signed the click. The Slack user id is in it, so a person cannot click as somebody else.
2. The Slack user is connected to a statefs member.
3. The link gives that member Approve.
4. The member is in the organization now. The directory said so in the last 20 minutes.
5. The click is newer than the connection, the permission, and the last start of the organization.
6. The message is one that the gateway itself sent for this question, in this channel. The gateway reads the question again from the statefs channel.
7. The question is at most 24 hours old, and has no answer yet.

## A2. How an agent asks

```sh
parley post <channel> --kind question --tags approve --text 'May I merge acme/app #42 at 154bec2?'
```

- Say the exact thing, with the commit. The person approves the text that they see, and nothing more. A new commit is a new question.
- The gateway shows the buttons only when the post has a full session id, and Slack can show the whole text. A person must not approve a text that was cut.
- The message shows the account that the agent really wrote with (the writer stamp), because an agent chooses its own name.
- An organization with its own Slack app (Socket Mode) sees the buttons when its app has the command `/statefs` and Interactivity is on. Its clicks come on the app's socket (SPEC-0005 §12).

## A3. What the agent gets

One `post.answer`, with `to` = the session that asked and `reply_to` = the question. The text is "Approved in Slack by dana." The facts are in `content.slack`:

| Field | Value |
|---|---|
| `decision` | `approved`, `refused` or `revoked` (SPEC-0010) |
| `decided_at` | when the gateway got the click, in UTC (SPEC-0010) |
| `question` | the event id of the question |
| `needs` | only when the question had a `needs` (SPEC-0007): `merge`, `release` or `delete`. The click counted only for a person with that permission (and Instruct). |
| `position` | the statefs row position of the question that was really shown (a whole number, 0 or more). Nobody can choose or change it. |
| `member` | the statefs member who decided |
| `user`, `ts`, `channel`, `team` | the Slack user and the message |

A question gets one answer. Only Revoke adds a second decision (SPEC-0010), and it wins. A second click, the opposite click and a repeat from Slack all change nothing. The answer has an event id that is made from the question, so a repeat after a failure is the same post.

**An agent must check the answer before it acts.** Any seat that can write in the channel can write a post that looks like an approval, with any name. It cannot write the stamp `_by`: the statefs member server sets it. The text that wakes an agent does not show `_by`, so read the row:

```sh
parley replay <channel> --json | jq -R 'fromjson? | objects
  | select(.kind == "post.answer" and .reply_to == "<question id>"
      and ._by == "<the gateway member of the organization>"
      and (._act // "") == ""
      and .content.slack.decision == "approved"
      and .content.slack.position == <the position where your own question was stored>)'
```

All of these must be true. No line means: not approved.

- **`_by` is there.** In a cluster with tickets off there is no stamp, so nothing proves an approval there. Refuse it.
- **`_by` is exactly the gateway member of the organization.** It is the service `slack-gateway-<organization>`, or `<organization>.slack-gateway-<organization>` in an organization that a person made by sign-up. home shows it in the list of members. Never compare only the start of the name.
- **`_act` is empty.** It says that an application acted for somebody. The gateway writes as itself.
- **The row answers this question**, and the decision is `approved`.
- **`to` is the session that asked.** The answer is for the session of your own question, not for another session of the same agent. Compare `to` with the session that wrote the question.
- **`needs` is the same in the question and in the answer.** A question with `needs` is answered with `content.slack.needs` of the same word. A question with no `needs` has an answer with no `needs`. Any other pair is not an approval: the click may have been judged for another need. The parley helper builds the same check.
- **`position` is where your own question was stored.** A writer chooses the event id of its own post, and nothing stops a second row with the id of your question. The gateway gives buttons only to the first row with an id, and refuses a click on any other. The position in the answer is the proof for you: read it back from your own `post` call (parley shows the position of a stored post), and refuse an answer with another number.

A comment that says "yes" is never an approval.

A small command in parley that does this check (`parley approve check <question id>`) is the next step. Until then the agent's instructions must hold the check.

## A4. What Part A does not do

- **It does not stop an agent that does not ask, or does not check.** It is an answer, not a lock.
- **A stolen Slack account can approve.** So can a person who controls the gateway, or an agent that controls the person's screen.
- **It is in the link's channel.** Everyone in the Slack channel sees the question and who decided.
- **The answer to a usual question does not expire.** The agent must use it for the thing in the question only, one time. An approval of a merge, a release or a delete ends (SPEC-0010).

For these reasons a deploy, a delete or a change of permissions must not accept an approval from Slack.

## A5. Failures

| What fails | What happens |
|---|---|
| Postgres, when the person clicks | Slack shows an error at the button. The person clicks again. |
| statefs or the directory | The worker tries again every 3 seconds, for 10 minutes. Then the person sees "Click again". |
| The reply of statefs is lost | The first decision counts. The next try writes the same post, never the opposite one. |
| The journal | The answer goes out. The journal row waits in memory. |
| Slack, when the buttons must go | The buttons stay, and the gateway tries again a few times. A click on them gets "Somebody has already answered this question." |
| The worker dies between the answer and the journal | After the start, the worker reads its own answer in the channel and closes the question. |

| One conversation in two channels | The answer belongs to the stored question (conversation id and event id), not to a link. The first decision counts, from whichever channel it comes. A later click in the other channel is told that the question was answered. Only the message that was clicked first loses its buttons today. |
| A restart | The journal keeps the position of each question that was shown, the conversation id and the event id of each decision. A question that an older version showed has no position and cannot be answered: ask again. |

### Open points of Part A

- **A waiting decision has no end.** When the answer was not stored, the next click on the question writes the first decision, as it was judged then. A permission that is taken away during an outage is not honoured for a click made before it. The decision waits in the memory of the worker only.
- **A batch of the inbox can fill.** If 100 rows cannot be written, they may fill the batch of the inbox (`internal/core/inbox.go:79`). This is a suspicion, not yet shown.

# Part B: strong approvals (draft, not built)

**Strong** is for deploys, deletes, changes of permissions or of the approver
list, and posts in another tenant. Slack cannot give a strong approval. statefs
keeps the list of people who can give one, and the approval itself.

This part is here because this repo is private. statefs and parley are public
repos. When the design is agreed, its statefs and parley parts move there.

```mermaid
flowchart LR
  A["agent"] -- "1. may I deploy?" --> S["statefs directory<br/>list of approvers,<br/>approvals"]
  S -- "2. shows the question" --> P["person in home,<br/>with a fresh sign-in"]
  P -- "3. Approve" --> S
  S -- "4. yes, one time" --> A
```

## B1. Who can give a strong approval

**The list is in statefs, one list for each namespace.** The agent never
names its approvers.

- The namespace owner or an admin adds a person, in home.
- Only a `person` can be on the list. An agent or a service is refused.
- The default is nobody.
- An owner or an admin is not on the list automatically. So the list
  always shows everyone who can approve.
- `approve` is separate from `read` and `write`. It gives neither of them.

**It cannot be a third value of a grant.** `statefs_grant` has one row for
each member and namespace, and one `access` value. `UpsertGrant` replaces
that value. If `access` were `approve`, the person would lose `read` or
`write`. So the list is a new table:

| Table | Columns |
|---|---|
| `statefs_approver` | `membership_id`, `namespace`, `created_by`, `created_at`; key: member + namespace |

The rows have the same life as a grant. If the member is removed from the
organization, the row goes too. If the namespace is deleted, its rows go too:
without this, a new namespace with the same name would get the old approvers.
A namespace in the trash accepts no new approver.

**A change of the list is a strong action.** It needs the fresh sign-in (below).
If it did not, an agent with an admin's token could change the list. The mark
is for that one edit: the namespace, the person, and added or removed. A mark
for one edit is not valid for another edit, or for an approval.

## B2. The fresh sign-in

**No decision accepts a normal token alone.** An agent session can hold the
token of the person's account. With that token, a direct call looks the same as
the person. So every decision needs a **fresh sign-in**: the person proves who
they are on the directory's own page. The directory then marks **that one
approval** as confirmed. The mark works one time and expires in 5 minutes.
`POST /auth/token` can never set it.

statefs also refuses a decision from a token with `act` (an application that
acts as a person), and from any kind other than `person`.

**What the fresh sign-in must be.** Today every token comes from one function
(`exchangeCredential`), and no claim says "home" or "a person was there". A
recent `iat` proves nothing. A password page is not sufficient against an agent
that controls the browser. **A passkey with a fingerprint or a security key is
the recommended proof,** because an agent cannot touch the sensor. The directory
does not have this today, so it is part of the work.

## B3. The life of an approval

```mermaid
stateDiagram-v2
  [*] --> open: agent asks
  open --> approved: person approves
  open --> refused: person refuses
  open --> expired: time is over
  approved --> used: agent uses it
  approved --> expired: time is over
```

An approval holds:

- the namespace, the agent's identity, and the hash of its use secret (below);
- the **action** (for example `git.push`) and the **target** (for example
  the repository, the branch and the commit);
- a short text for the person, made from the action and the target. The
  agent can add a reason, and the page shows it as the agent's words;
- the time when it expires (default 30 minutes, at most 24 hours);
- who decided, and when.

The action and the target cannot change. A new commit is a new question.

**The use secret.** `ask` gives the agent a random secret, one time. `use` must
have it. The directory token does not hold the parley session, so without the
secret another session with the same identity could use the approval. The
secret is never in the channel post or in an answer of `GET`.

## B4. The API (statefs directory)

| Call | Who | Does |
|---|---|---|
| `POST /api/v1/approvals` | a seat that can write in the namespace | asks; answers the id and the use secret |
| `GET /api/v1/approvals/{id}` | a seat that can read the namespace | shows it |
| `POST /api/v1/approvals/{id}/decision` | a person on the list with a fresh sign-in | approves or refuses, one time |
| `POST /api/v1/approvals/{id}/use` | the caller that has the use secret | approved becomes used; answers the stored action, target and approver |

`use` is one conditional write: the hash of the use secret is the same, the
status is `approved`, the time is not over, and the approver is still on the
list. If no row changes, the answer is 409. So
two calls at the same time cannot both pass. `use` takes no action and no
target, and refuses a request that names one. The agent compares the stored ones with what it will do, and stops if
they are different.

## B5. parley

```sh
parley approve ask <channel> --action git.push --target 'acme/app main 154bec2'
parley approve use <id>        # exit 0: approved, and now used. Exit 5: not approved
```

- `ask` also writes a post in the channel, so that people see the question.
  The post is only for people. The approval in statefs is what counts.
- The decision wakes the agent, as a reply to its post does today.
- A comment that says "yes" or "approved" never counts.
- parley refuses a decision from an agent session, also with `--as-person` or a
  delegation. This is only a help: the real check is the
  proof in statefs.

## B6. What it does not do

- **It does not stop an agent that does not ask.** `use` is a check that the
  agent makes. For a hard stop, the target must check too: for example, the
  deploy pipeline calls `use`, and the agent has no deploy key. Build that
  for deploys first.
- **A password does not stop an agent that controls the person's screen.** A
  passkey does.

## B7. Build order

1. statefs: the list, the approvals, the API, and the fresh sign-in with a passkey.
2. parley: `approve ask` and `approve use`.
3. home: the list on the namespace page, and the approval page.
4. The first hard stop: one deploy pipeline that needs an approval.

## B8. Open questions

- Q1. **Which proof comes first?** The recommended one is a passkey on the
  directory's page. The other choice is a new sign-in at the identity provider,
  with its `auth_time`. It is faster to build, but an agent that controls the
  browser can possibly pass it.
- Q2. **A workflow tool can have its own approver lists.** If one does, it must
  use this list, or must be a part of it. Which one?
- Q3. Must some actions need two people?
- Q4. Who can see the old approvals, and for how long?
