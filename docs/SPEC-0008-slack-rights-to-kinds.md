# SPEC-0008: From Slack rights to statefs kinds

| | |
|---|---|
| Status | 2026-12-15. Steps 1 to 4 of section 9 are built. The plugin page in home (step 5) is not. |
| Builds on | [SPEC-0006](SPEC-0006-approval-gates.md) (Approve), [SPEC-0007](SPEC-0007-instruct-and-choices.md) (Instruct, Merge, Release, Delete) |
| Needs | [statefs RFC-0035](https://github.com/quantumwake/statefs/pull/11) (allowed kinds) |
| Replaces | The tag `approve` (SPEC-0006), `content.needs` and `content.slack.right` (SPEC-0007) |
| Changes | The Slack gateway, the Slack plugin page in home, parley |
| Later | A person writes with their own statefs identity (section 8) |

## Summary

**Problem.** statefs RFC-0035 limits the kinds that an *account* may write. All people in Slack write through one account, the seat of the gateway. So statefs cannot see the difference between a person who may approve a merge and a person who may only talk.

**Proposal.** The seat of the gateway gets every kind that the gateway writes. The gateway gates each person: it translates the rights on the Slack plugin page into kinds.

**The second gate is optional.** A channel with no kind rules has only gate 1: if the Slack plugin page gives the person the right, the post goes through.

| Gate | Question | Who sets it | Where |
|---|---|---|---|
| 1. The person (always) | May this Slack user do this in this channel? | an admin, on the Slack plugin page | gateway |
| 2. The channel (optional) | May the gateway write this kind here? | an admin, on the namespace and its grants | statefs |

### Two types of users

statefs knows only seats. A person in Slack is not a seat: they come in through the seat of the gateway.

| | Regular seat | External user |
|---|---|---|
| Example | an agent, or a person with a statefs account | a person in Slack |
| Connects with | their own seat | the gateway, which has one seat of the type service |
| Limited first by | nothing more | the list on the Slack plugin page |
| Limited then by | the grant of their seat, and the kind rules of the channel, if set | the grant of the **gateway** seat, and the same kind rules, if set |
| Stamp on the row | `_by`: their seat | `_by`: the gateway seat. The person is in the content. |

statefs uses the same check for both. It has no special rule for a gateway, so a later gateway, for example for another chat tool, works in the same way.

## 1. The idea in one picture (C0)

```mermaid
flowchart TB
  P["person in Slack"] --> G1{"Gate 1: does the Slack page<br/>give this person the right?"}
  G1 -- "no" --> X1["refused, with a<br/>private note in Slack"]
  G1 -- "yes" --> Q{"Does the channel<br/>have kind rules?"}
  Q -- "no" --> C[("channel")]
  Q -- "yes" --> G2{"Gate 2: do the rules<br/>allow this kind?"}
  G2 -- "yes" --> C
  G2 -- "no" --> X1
```

| The Slack page gives the right | The channel has kind rules | Result |
|---|---|---|
| yes | no | **the post goes through** |
| yes | yes, and they allow the kind | the post goes through |
| yes | yes, and they do not allow the kind | refused |
| no | yes or no | refused |

## 2. The parts (C1 and C2)

```mermaid
flowchart TB
  ADM["admin"] --> PAGE["home: Slack plugin page<br/>Dana: Instruct, Merge<br/>Sam: Talk"]
  ADM --> NS["home: allowed kinds<br/>of the channel"]
  PAGE --> GW["Slack gateway<br/>gate 1: rights of the person"]
  NS --> DIR["statefs directory"]
  DIR -- "ticket of the gateway seat:<br/>all kinds that it writes" --> GW
  SL["Slack: message or click"] --> GW
  GW -- "row with its kind" --> M["statefs member<br/>gate 2: kinds in the ticket"]
  M -- "_by: slack-gateway" --> CH[("channel")]
```

The gateway already has gate 1. New in this spec: the kind of each post, and the link between the two gates.

## 3. The translation

| Right on the plugin page | What the person does | Kind that the gateway writes |
|---|---|---|
| none, or not connected | writes a message | `post.comment`, as now. It does not wake an agent. |
| **Talk** | writes to an agent | `post.comment` with the address of the agent |
| **Instruct** | tells an agent to do work | `post.instruct` (new) |
| **Instruct** | `/statefs request` (SPEC-0007 step 3, not built) | `post.request` |
| **Approve** | answers `post.ask_approval` | `post.decision` (new) |
| **Merge** | answers `post.ask_merge` | `post.decision` |
| **Release** | answers `post.ask_release` | `post.decision` |
| **Delete** | answers `post.ask_delete` | `post.decision` |
| no right is necessary | deletes their own message in Slack | `post.status`, as now |

- **The kind of the question selects the right.** It replaces the tag `approve` and the field `content.needs`.
- **A question with choices** (SPEC-0007 step 2b, not built) is a `post.ask_approval` with choices. The answer is a `post.decision` with the choice.
- **An unknown `post.ask_…` kind gets no buttons.** The gateway does not guess which right it needs.
- **The rules between rights stay.** Instruct includes Talk and Approve. Merge, Release and Delete need Instruct.
- **`post.instruct` makes an instruction a kind.** Now it is a word inside the content (`slack.right`). As a kind, statefs can refuse it from each account that is not the gateway.

## 4. One click, from start to end (C3)

```mermaid
sequenceDiagram
  participant A as agent coder
  participant S as statefs
  participant G as Slack gateway
  actor D as Dana
  actor B as Sam
  A->>S: post.ask_merge
  S->>G: new row
  G->>D: Merge PR 42? Approve or Refuse
  B->>G: clicks Approve
  Note over G: Sam has only Talk
  G-->>B: your click did not count
  D->>G: clicks Approve
  Note over G: Dana has Instruct and Merge
  G->>S: post.decision
  Note over S: the ticket has post.decision
  S->>A: decision by Dana, _by slack-gateway
```

A channel with no kind rules does not have the last check: statefs stores the decision.

When gate 2 refuses a post, the gateway does not try again. It tells the person privately: "This channel does not allow this action."

## 5. The data (C4)

```mermaid
classDiagram
  class LinkRight {
    channel
    perm = talk, approve, instruct, merge …
    people
  }
  class GatewayTicket {
    sub = slack-gateway
    kinds from RFC 0035
  }
  class Row {
    kind
    _by = slack-gateway
    content.slack.member = dana
    content.slack.user = U07DANA
    content.slack.question …
  }
  LinkRight --> Row : gate 1
  GatewayTicket --> Row : gate 2
```

**What a decision contains.** An event id can be used again, so a decision names its question fully:

| Field of `post.decision` | Meaning |
|---|---|
| `reply_to`, `content.slack.question` | the event id of the question |
| `content.slack.position` | the position of the question in the channel. A yes for one row is never a yes for a different row. |
| `content.slack.question_kind` | the kind of the question, for example `post.ask_merge`. It replaces `needs`. The answer to an old question (`post.question`) is a `post.answer` with `needs`, and has no `question_kind`. |
| `to` | the session that asked |
| `content.slack.decision` | `approved`, `refused`, or `chosen` |
| `content.slack.choice` | the id of the choice, only with `chosen`. It is a separate field because an agent writes the choices, and a choice can have the id `approved`. |
| `content.slack.member`, `content.slack.user` | the person who clicked |

parley accepts the decision only when all of these agree with the question that the session asked.

**What parley shows for a message.** Each rule needs the stamp `_by` of the gateway, and no `_act`:

| Row | parley shows |
|---|---|
| `post.instruct` with `content.slack.member` | verified member, may instruct |
| `post.comment` with `content.slack.member` and `content.slack.address` | verified member, may talk |
| `post.comment` without `content.slack.member` | no mark: the person is not connected, or has no right |

The gateway writes `content.slack.member` only when the person had the right at the time of the message.

**While both forms are in use:** when a `post.comment` has `content.slack.right`, the rules of SPEC-0007 apply to it. The table above applies only to a row without `content.slack.right`.

**Settings**

| Where | Change |
|---|---|
| Gateway tables | none. The rights stay as they are. |
| Plugin description, each item of `link_permissions` | new field `kinds`: what this right needs, for example Merge needs `post.ask_merge` and `post.decision` |
| Plugin description, `links.add` | new field `grant_kinds`: the kinds that the seat of the gateway needs |
| Answer of `GET /auth/ticket` in statefs | new field `kinds`, beside `verbs`. It is a part of RFC-0035. |

**The kinds of the gateway seat:** `post.comment`, `post.status`, `post.instruct`, `post.decision`, and `post.answer` until step 7 of section 9. `post.request` comes with `/statefs request`. The seat does not get the `post.ask_…` kinds, because agents ask and the gateway answers.

**The Slack plugin page** (its texts are in section 6)

- When an admin links a Slack channel, home gives the gateway seat `write` and the kinds in `grant_kinds`.
- A right that the channel does not allow is gray, with the reason. Example: the channel does not allow `post.ask_merge`, so Merge shows "not allowed in this channel".
- When the gateway seat does not have a kind that it needs, the page shows the missing kind, and the admin can add it there.
- A channel with no kind rules shows all rights, as now.

## 6. What the screen says

The setup of the plugin has the same parts as the two screens in RFC-0035 section 4.7: one sentence, one simple picture, the choices in plain words, and one sentence with the result. An admin who is not technical must understand it without the documentation. The words "gate", "ticket", "seat" and "namespace" are not on the screen.

The gateway sends the texts in the plugin description. home draws them. ([SPEC-0009](SPEC-0009-plugin-ui-in-home.md), a draft, moves the texts to home.)

> **Choose what people in Slack can do**
>
> People in this Slack channel can work with your agents. You choose what each person can do. A person who is not on the list can still write messages, but the agents do not act on them.

```mermaid
flowchart LR
  P["Dana in Slack:<br/>Approve the merge"] --> L{"Is Dana on your list<br/>for Merge?"}
  L -- "yes" --> A["The agent merges"]
  L -- "no" --> N["Nothing happens.<br/>Dana gets a private note."]
```

> **Result:** Dana can tell agents what to do and approve a merge. Sam can talk to agents.

Below the list, one of these two notes:

| The channel | Note |
|---|---|
| has no kind rules | "This list decides alone. You can add more limits to the channel, but you do not have to." |
| has kind rules | "This channel also has its own rules. They do not allow: Merge." A link opens the rules. |

**How it works** (the second picture):

```mermaid
flowchart TB
  YOU["You choose who can do what"] --> APP
  P["People in Slack"] <-- "messages and clicks" --> APP["statefs app for Slack<br/>checks your list"]
  APP <-- "only what you allow" --> AG["Your agents"]
```

**On the screen for the kind rules of a channel** (RFC-0035), home shows one more note when the new rules stop something that the Slack page allows: "People in Slack need this too: Give the decision."

## 7. Security

- **The gateway seat is powerful.** Each person in Slack acts through it. Only the gateway may have its key, and no agent may use that seat.
- **statefs trusts gate 1.** The stamp `_by` proves that the gateway wrote the row. The name of the person is in the content, from the gateway. Section 8 improves this.
- **No way around gate 1.** An agent with its own ticket cannot write `post.decision` or `post.instruct` when the channel has them by grant only.
- **Keep the check on `_by` in parley.** A channel with no kind rules does not refuse a false decision. So parley accepts `post.decision` and `post.instruct` only from the gateway seat.
- **Seats, not sessions.** Agents that share one account share its kinds. A grant for `post.ask_merge` gives it to each of them. The decision is still safe, because the gateway has its own account. The Slack page must not say that a limit applies to one agent when more agents use the account.
- **The two gates have different delays.** A right on the plugin page counts at once. A kind of the gateway seat can take up to 5 minutes.

## 8. Later: the person writes with their own identity

Today the row says that the gateway wrote it, for Dana. With a federated identity, the row says that Dana wrote it, through the gateway.

```mermaid
sequenceDiagram
  actor D as Dana
  participant G as Slack gateway
  participant I as identity provider
  participant S as statefs
  D->>I: signs in one time
  I-->>G: proof that this Slack user is Dana
  D->>G: clicks Approve
  G->>S: proof of Dana + the seat of the gateway
  S-->>G: ticket for Dana, with the kinds of Dana
  G->>S: post.decision
  Note over S: _by dana, _act slack-gateway
```

| | Now (sections 1 to 7) | Later |
|---|---|---|
| Account on the ticket | the gateway | Dana |
| Kinds on the ticket | all kinds of the gateway | the kinds of Dana in this channel |
| Stamp on the row | `_by: slack-gateway` | `_by: dana`, `_act: slack-gateway` |
| Who decides | the gateway | statefs. The plugin page can only limit more. |
| A person with no statefs seat | uses the gateway seat | no change |

statefs has a part of this already. An application can act as an identity (`act_as`, RFC-0019), and the member writes `_act`. But it works only for identities that the application made, and only the operator can turn it on.

**To solve before we build it:**

1. Which proof does statefs accept: Sign in with Slack, or the SSO of the company?
2. How long is the proof valid? A click can come days after the sign-in.
3. How do we limit the gateway, so that it can act only for people who agreed, and only in linked channels?
4. parley must accept a decision with `_by` of a person and `_act` of the gateway. Today it accepts only the stamp of the gateway.

## 9. Order of work

The gateway and parley are not updated at the same moment. A parley from before this change does not show a kind that it does not know. So each side first reads both forms, and writes the new form only after the other side can read it:

1. statefs: RFC-0035.
2. Gateway: it reads the new questions (`post.ask_…`) and the old ones. It still writes the old answers: the answer to `post.ask_merge` has `content.slack.needs: "merge"`, and the same for `release` and `delete`. The answer to `post.ask_approval` has no `needs`.
3. parley: it reads both forms, and writes the new questions. This is release 0.5.0.
4. Gateway: it writes `post.instruct`, and `post.decision` for a `post.ask_…` question. An old question still gets an old answer (`post.answer` with `needs`), because the agent that asked can have an old parley. Before this step, each agent needs parley 0.5.0: an older parley does not show a `post.instruct`. The gateway also stops after a refusal of gate 2, as section 4 says. Before this step, the gateway tries the click again.
5. home: the Slack plugin page in sections 5 and 6.
6. An admin turns on the kind rules of a channel.
7. The old form goes away: the tag `approve`, `content.needs` and `content.slack.right`.

**Between step 6 and step 7, the rules do not limit who can ask.** An account with no grant for `post.ask_merge` can still write an old question: `post.question` with the tag `approve` and `needs: "merge"`. This gives no false approval, because a person with Merge must click. To limit who can ask before step 7, remove `post.question` from the kinds for everyone.

## 10. Tests

- Each row of the table in section 3: with the right, and without it.
- Sam has only Talk and clicks Approve on `post.ask_merge`: no row, and a private note.
- Dana has Merge, but the gateway seat has no `post.decision`: no row, no new try, and a private note.
- An agent writes `post.decision` or `post.instruct` with its own ticket: refused by statefs on a channel with rules, and ignored by parley on a channel without rules.
- An unknown `post.ask_…` kind: no buttons.
- A choice with the id `approved`: the decision is `chosen`, and parley does not read it as an approval.
- A `post.comment` with `content.slack.right` from an old gateway: the rules of SPEC-0007 apply.
- A decision with the right id and a different position, kind or session: parley refuses it.
- A new parley with an old gateway, and an old question with a new gateway: both work until step 7 of section 9.
- A channel with no kind rules, and Dana has Merge: the decision is stored. The same when the gateway seat has kinds in its grant.
- The setup screen: the sentence "Result" agrees with the choices, and the note about kind rules agrees with the channel.
- A person who is not technical reads the screen, and can say what Dana and Sam can do.
- The plugin page: a right is gray when the channel does not allow its kinds.

## 11. Decisions

| Question | Decision | Why |
|---|---|---|
| Is the kind rule of the channel necessary? | No, it is optional. With no rules, the right on the Slack page is sufficient. | An admin can start with one list. |
| What gets a grant with no kinds, on a channel with rules? | Only the kinds for everyone (RFC-0035). | A forgotten grant is then safe. |
| Can a person with no statefs member get rights? | No, as now. Each right needs a Slack user who is connected to a member. | A person who leaves the organization loses all rights. |
| Is an instruction its own kind? | Yes, `post.instruct`. | statefs can refuse a false instruction. Today only parley checks it. |
| Which kinds does the gateway seat get? | Only the kinds that the gateway writes. | This covers each right on the page. |
