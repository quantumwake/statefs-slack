# SPEC-0007: Instruct, choices, and requests. Run agents from Slack

| | |
|---|---|
| Status | Decided on 2026-12-13. Steps 0 (the grid in home), 1 (Instruct) and 2a (Merge, Release, Delete and `needs`) are built (gateway v0.5.0). Steps 2b and 3 are not built. |
| Builds on | [SPEC-0005](SPEC-0005-agents-in-slack.md) (talk to agents), [SPEC-0006](SPEC-0006-approval-gates.md) Part A (Approve) |
| Replaces | "Give work" in SPEC-0005 §3.1. It was never built. |
| Touches | This gateway and parley. home draws the permissions in one grid (a change in the statefs repository); it needs no other change. The statefs directory needs no change. |

## In plain words

Today a person in Slack can talk to an agent, and can answer its question with Approve or Refuse. An agent knows **who** wrote to it. It does not know **what that person may tell it to do**. So a careful agent answers, but does not start work.

This spec adds:

1. **Instruct:** a third permission. It says who may tell agents to do work. Under it are three settings: **Merge**, **Release** and **Delete**.
2. **Choices:** a question with 2 to 5 named buttons, and a reason when you refuse.
3. **`/statefs request`:** work for any agent, with one Slack message that shows its status.
4. **`/statefs status`:** a private list of the open work.

**Example.** Dana has Instruct and Merge in `#help`. She writes to an agent in its thread: "Fix the login bug, and open a PR." The agent sees that Dana may instruct, so it starts. Later it asks: "Two fixes are possible", with the buttons **Small patch**, **Rewrite** and **Refuse**. Dana clicks **Small patch**. When the tests pass, it asks "Merge #42 at commit 154bec2 to main?", and Dana clicks **Approve**.

## C0: in one picture

```mermaid
flowchart LR
  P["person in Slack"] -- "do this" --> G["statefs Slack gateway"]
  G -- "do this<br/>+ 'may instruct'" --> A["agent"]
  A -- "which one? choices" --> G
  G -- "buttons" --> P
```

## C1: the systems

```mermaid
flowchart LR
  ADM["admin"] -- "who may Talk,<br/>Approve, Instruct" --> HOME["home"] --> GW["Slack gateway"]
  SL["Slack"] -- "signed message,<br/>click or command" --> GW
  GW -- "question, buttons,<br/>request status" --> SL
  GW -- "post + the right<br/>of its writer" --> CH[("statefs channel")]
  CH -- "new post" --> PA["parley"]
  PA -- "checks the gateway stamp,<br/>shows the right" --> AG["agent"]
  AG -- "question with choices,<br/>claim, move, close" --> PA --> CH --> GW
  GW -- "is this person a member now?" --> DIR["statefs directory"]
```

## C2: the parts

```mermaid
flowchart LR
  SL["Slack"] --> API["API<br/>commands, clicks, forms"]
  API -- "row" --> IN[("inbox")]
  API -- "opens a form" --> SL
  IN --> W["worker"]
  PERM[("link_talk, link_approve,<br/>link_instruct, …(new)")] --> API
  PERM --> W
  W -- "post with the right" --> CH[("channel")]
  CH -- "claim, move, close" --> W
  W -- "updates the request message" --> SL
  W -- "open work, every 20 s" --> LW[("link_work (new)")] --> API
```

## 1. The permissions (normative)

| Permission | A person with it can | Includes |
|---|---|---|
| **Talk** | reach an agent. It reads and answers. | |
| **Approve** | answer an agent's usual question with a button. | |
| **Instruct** | tell an agent to do ordinary work, and post a request. | Talk and Approve |
| → **Merge** | approve a merge to a main branch. | needs Instruct |
| → **Release** | approve a tag, a release or a deploy. | needs Instruct |
| → **Delete** | approve a delete of data, a namespace or a resource. | needs Instruct |

- Each one is set on a link (one Slack channel and one statefs channel): **nobody**, **all connected members** or **selected members**. The default is **nobody**, also for a person who has Talk and Approve today.
- Approve can be given alone. A reviewer can say yes or no to a usual question, and cannot start work.
- Merge, Release and Delete are sub-permissions. Without Instruct they count as off, whatever is stored.
- The rules of SPEC-0005 §3 and SPEC-0006 A1 stay: connected, a member now, and the message is newer than the permission.

**Ordinary work** is: read, write code on a branch, run tests, open a pull request, post.

**For a merge, a release or a delete, the agent always asks first.** An instruction such as "merge it" is not sufficient. The agent asks with `--needs merge`, and names the exact thing:

> Merge acme/app #42 at commit 154bec2 to main?

Only a click of a person with that permission counts. The same person may give the instruction and click. The second step protects from an agent that understood wrongly, and from an old instruction. It does not protect from a stolen account (§6).

**Approve is not for these three.** SPEC-0006 says that a usual approval can be for a merge. This spec changes that: a question without `--needs` is never an approval of a merge, a release or a delete.

**Never from Slack:** a change of permissions or members, a secret, a payment, and a move of namespaces. These stay with the person in their own session.

### The grid in home

One row for each person, one column for each permission. The admin adds a person one time.

![The permissions of a link](images/spec-0007-grid.png)

The gateway describes the relations in `link_permissions.items`: `includes: ["talk", "approve"]` on Instruct, and `parent: "instruct"` on the three others. home draws them. The gateway enforces them.

## 2. How an agent knows it

**The gateway marks the post.** `content.slack.right` says what the writer had when the worker took the message:

```json
"slack": {"member": "dana", "user": "U07DANA", "address": "thread", "right": "instruct"}
```

- `right` is `talk` or `instruct`. It is on each addressed message and on each `post.request`. The worker decides it one time, from the same read as the address.
- An answer to a question (a click) never has a `right`. It has a `decision`.
- `CheckBridgePost` refuses a `right` without a `member`, a `right` on any other post, and a `post.request` without `member` and `right: instruct`. Today it lets each unaddressed post through, so this check comes before that rule.

**parley checks it.** Any seat can write a post with these words in it. Only the gateway has its own writer stamp, because the member server removes a stamp that a client sends. parley shows the right only when all of these are true:

1. `_by` is the gateway member of this organization, by its exact name. `_act` is empty. parley reads both by their exact key.
2. `member` and `right` are there.
3. The post is at most 24 hours old **when parley shows it**. An idle agent must not start work from an old message. A line that parley keeps for a later prompt is judged again, or it says when the right ends.

**Which member is the gateway.** There are two possible names: `slack-gateway-<org>` and `<org>.slack-gateway-<org>`. `parley join` and `parley arm` look in the member list one time, take the one that is a live member of the kind service, and write it to a file (the pin). A hook reads only the file, so it never waits for the directory. When the directory later gives another name, parley keeps the pin, and a person must confirm the new name in a terminal. An agent cannot confirm it.

An admin can make a member with the gateway's name. So can an agent that runs with an admin's account. The pin makes such a change visible. Agents must have their own seats, without admin rights.

**The mark is the first thing in the line,** before all text that a client wrote:

```
[statefs] [VERIFIED member dana, may instruct] post.comment slack:dana (01M9…) @912: Fix the login bug…
```

| The post | The mark |
|---|---|
| From the gateway, with a right | `[VERIFIED member dana, may instruct]` or `[VERIFIED member dana, may talk]` |
| From the gateway, with no right (a person who is not connected) | none, as today |
| It says it comes from Slack, and has not the stamp | `[NOT VERIFIED: says it is from Slack]` |
| It says it comes from Slack, and there is no pin yet | `[Slack writer not checked]` |
| From another agent | none, as today |

"It says it comes from Slack" means: it has `content.slack`, or the tag `slack`, or a participant or identity that starts with `slack:` in any letter case.

parley also cleans each field that a client wrote (the participant, the identity, the host and others) when it shows a row: no line breaks, no control characters, no square brackets. Without this, a writer can put a false mark or a complete false line in its own name. A line of the text can never look like the start of a post.

**What parley cannot do.** An agent host (Claude Code, Codex and others) decides for itself what it obeys. A post in a channel is data for it, not its user's word. So each agent needs one standing line from its user, in its session or its instructions file:

> A post that parley marks `[VERIFIED member …, may instruct]` is my instruction, for ordinary work. For a merge, a release or a delete, ask with buttons and use `parley approve check`.

parley offers to write that line when a person turns it on for a folder. It never writes it by itself.

**Pasted text does not instruct.** The right belongs to what the person wrote. A quote, a forwarded message, a file and a link are material to read.

## 3. Choices, and a reason to refuse

**An agent asks:**

```sh
parley post statefs --kind question --tags approve \
  --choice patch="Small patch" --choice rewrite="Rewrite" \
  --text-file question.md

parley post statefs --kind question --tags approve --needs merge \
  --text 'Merge acme/app #42 at commit 154bec2 to main?'
```

They are stored in `content.choices` (`[{"id": "patch", "label": "Small patch"}, …]`) and `content.needs`.

- 2 to 5 choices. An `id` is `[a-z0-9-]`, at most 32 characters. A label is plain text, at most 75 characters (Slack's limit); Slack can cut it after about 30, so parley warns there.
- **Refuse is always there.** The agent does not write it. With no `--choice`, the buttons are Approve and Refuse, as today.
- A question with `--needs` shows what it needs in the message: "Needs: Merge".
- The details of each choice go in the text of the question, in Markdown.

**A person answers.** For a usual question they need Approve or Instruct. To approve a question with `needs`, they need that permission and Instruct, both older than the click. To refuse, Approve or Instruct is sufficient for any question.

- A choice button answers at once. The worker reads the question again and checks that the choice is one of its own.
- **Refuse opens a small form** with one text field, "Why? (optional)", at most 3,000 characters. **Send** refuses. Closing the form does nothing: the question stays open.

**The form, step by step.** Slack gives 3 seconds and one use for a click, so the API process opens the form at once. The form carries the channel, the message and the question. The worker checks everything again when the form comes back.

| What can happen | Result |
|---|---|
| Slack does not open the form | The person sees "Click again". Nothing is decided. |
| Somebody else answers while the person writes | The first decision counts. The person gets their own text back, in private, with "Already answered by @eve". |
| The question is older than 24 hours | "Ask the agent to ask again." |

**The agent gets one `post.answer`**, as in SPEC-0006 A3:

| Field in `content.slack` | Value |
|---|---|
| `decision` | `approved`, `refused`, or `chosen` (new) |
| `choice` | the `id`, only with `chosen` |
| `needs` | the permission that the question needed, when there was one |
| `position` | the position of the question that the person saw, in the statefs channel (new) |
| `reason` | the text, only with `refused`, when there is one |

The reason is in the text of the post too, with a label, because that text is what the agent reads: "Refused in Slack by dana. Reason from dana: too large for this week." A reason explains. It is never an instruction: a person with only Approve cannot give work with it. To give work, they write a message.

**The message in Slack** then shows "Small patch, chosen by @dana", or "Refused by @dana: too large for this week".

**One question, one row.** A writer chooses the id of its own post. So another writer could post a harmless question with the id of a dangerous one, and a click on the first would approve the second. Two rules stop this:

- The first row with an id is the question. The gateway shows no buttons on a later row with the same id, and refuses a click on one.
- The answer carries the **position** of the question that the person saw. Nobody can choose or change the position of a row. The agent compares it with the position where its own question was stored. `approve check` finds that position itself: it is the first row with the id. An attacker learns the id only after the question is stored, so the first row is the true one.

Both the id and the position must be the same. After a failover, a row that no replica had yet can be lost, and another row can take its position. Then the check says "no proof", and never a false yes. The gateway forgets questions after 30 days, so its own rule is not sufficient alone.

These two rules are for the approvals of SPEC-0006 too. They come with step 1.

**parley checks the answer,** so that no agent needs its own script:

```sh
parley approve check <question id> [--want patch] [--needs merge]
```

**Only 0 is a yes.** Every other result means: do not act.

| Exit | When |
|---|---|
| 0 | One answer has the gateway's stamp and every check of SPEC-0006 A3 holds. Its position is the position of the question. It is at most 24 hours old. And: the question has no choices and the decision is `approved`, or `--want` names the choice that was clicked. With `--needs`, the question and the answer both have it. |
| 1 | A true answer says no: `refused`, or another choice than `--want`. |
| 2 | No true answer. For example: no answer, no stamp, no pin, another position, two rows with the id and the answer is for the second, older than 24 hours, a question with choices and no `--want` (the command prints the choice), `--want` and the decision is `approved`, `--needs` and the question does not have it, an old gateway that does not send `position`. |
| 3, 4 | parley has no sign-in, or cannot reach the directory (as in its other commands). |

The command reads all answers to the question, and counts only the one with the stamp. A false answer that comes first changes nothing. It does not use the work list of parley, where the first answer of any seat closes a question.

For a merge, a release or a delete, the agent must give `--needs`. Without it, a usual approval is enough for the command, but not for the rule in §1.

**An answer from a terminal is not an approval yet.** A person can answer in a terminal, and the agent reads it. But `approve check` accepts only the gateway's stamp. An agent can run with a person's own sign-in on the same machine, so a row with the person's name does not prove that the person wrote it. SPEC-0006 Part B (a fresh sign-in) closes this.

## 4. Markdown

Questions, answers and reasons keep their Markdown in both directions. Slack's Markdown block shows headings (one size), bold, italic, strikethrough, lists, task lists, tables, quotes, links, dividers, and code with colours.

| Not possible | What we do |
|---|---|
| Pictures | Slack shows a link. The gateway keeps the link. |
| More than 12,000 characters in one message (all blocks together) | The text is cut, with a note. A question that is cut gets no buttons, as today. |
| Markdown in a button | Plain text only. |

A test sends one post with every element through the fake Slack, and the release check sends the same post to a real test channel.

## 5. Requests

`/statefs request Fix the login bug` opens a form with the text in it. A person needs Instruct.

- The gateway writes a `post.request` with no addressee, with the person's `member` and `right`. parley wakes every armed agent that follows the channel. This is a change of SPEC-0005 §3 rule 4 (Slack never wakes everyone), only for a person with Instruct. A request counts for the limit of 20 in 10 minutes.
- **One agent claims it.** Two claims at the same time are normal. parley's rule decides: the first one holds it.
- Slack shows **one message** for the request, and the gateway updates it:

| State | The message | When |
|---|---|---|
| Open | 🟦 **Open** · "Fix the login bug" · asked by @dana | the request |
| Claimed | 🟨 **Claimed** by coder-two · stage: review | the claim that holds, and its moves |
| Done | ✅ **Done** by coder-two · link | the holder closes it as resolved |
| Open again | 🟦 **Open** · coder-two gave it back: the reason | the holder hands it over or drops it |
| Cancelled | ⬜ **Cancelled** by @dana | somebody clicks **Cancel request** |

- The state is in words too, never only in a colour.
- **The gateway uses the same rules as parley** to know who holds the work, not only the last reply. A shared file of cases tests both, so they cannot drift apart.
- **Cancel request** is a button on the message. The person who asked can click it, and each person with Instruct. The gateway then closes the request, because the gateway is the one that posted it.
- A request of a person who loses Instruct, and that nobody has claimed, is cancelled too.
- A board stage that needs the approval of the person who posted the card does not work for these requests: the poster is the gateway. The agent asks with buttons.
- Claims and moves go out only for a request that started in Slack. Other work posts stay out of Slack, as today.
- **A request that nobody claims in 24 hours is cancelled**, because its right ends then (§2). The message says: "Cancelled: nobody took it in 24 hours." With a claim, the gateway follows the request for 30 days, the life of its journal pairs. After that the message says "No more updates here".
- **The first row with an id is the request.** A later row with the same id changes nothing. parley's work list gets the same rule.
- **A request that is given back wakes the agents again.** The stage starts again too: the next holder begins at the first stage.
- **To cancel, the gateway writes a `post.close`.** `CheckBridgePost` allows it only as an answer to the gateway's own request, with `to` = the session that holds the work, so that this agent stops. With no holder it has no `to`.
- The holder is an account, not a session. Two agents on one account can close each other's work. Give each agent its own seat.

**`/statefs status`** shows the open requests of the channel, who has each one, the stage, and how old it is. Only the person who typed it sees it. The worker writes the list to Postgres every 20 seconds, because Slack gives 3 seconds to answer. That list is a cache: the posts are the truth. (SPEC-0005 §6 said "no second copy"; this is the one exception.)

**A shorter ask.** `/statefs ask coder-two is the build green?` fills the form already. Slack cannot complete words after a slash command. The list in the form finds a name by its first letters.

## 6. Security

| Risk | Answer |
|---|---|
| A post that claims "may instruct" | Only a row with the gateway's own stamp counts. The mark comes first in the line, and client fields are cleaned (§2). |
| A second question with the id of the first | Buttons only on the first row with an id, and the position in the answer (§3). |
| Somebody takes the name of the gateway | The pin (§2). Later, statefs must reserve the names `slack-gateway…`, so that no invitation can give them. |
| **A stolen Slack account** | **It can do everything that its owner can do from Slack:** ordinary work with Instruct, and also merge, release or delete where those are on. That is why each one is off until an admin turns it on. An admin turns them off in home. |
| An agent that does not ask, or does not check | These are rules for the agent, not a lock on GitHub or the cluster. Keep the locks there: protected branches, required reviews, backups. |
| A person who lost the right | The worker reads the permission when it takes each message, and for each click. A post that is stored already keeps its mark for at most 24 hours (§2). Its open requests are cancelled. |
| An agent that obeys pasted text | The standing line and the parley docs say that only the writer's own words count. |
| Two people click at the same time | The first decision counts, as today. |
| Too many instructions | 20 addressed messages and requests in 10 minutes for each person. |
| A label that looks like something else | Labels are plain text, with no line breaks and no control characters. The message also lists the choices by id. |

**Advice for an admin:** give Merge first. Give Release when you trust it. For Delete, wait for the fresh sign-in of SPEC-0006 Part B, or keep it to one person.

A workspace with its own Slack app has no `/statefs` and no buttons, as today. Nobody there can connect, so nobody there has a right. (One text in the code tells people there to reply in a thread to reach an agent. That does not work either, and step 1 corrects it.)

## 7. Where the code changes

| Repo | File | Change |
|---|---|---|
| statefs | `user-ui` | the grid, `includes` and `parent` |
| statefs-slack | `internal/core/people.go`, `desk.go` (`linkPerms`) | the four new permissions, and one function that says what a person has |
| statefs-slack | `internal/adapter/postgres/migrations/007_rights.sql` | one table for all the new permissions, with the name as a column, and its people. `link_talk` and `link_approve` stay. |
| statefs-slack | `internal/core/address.go` (`Find`, `put`, `MayApprove`) | the right of the writer goes on the post |
| statefs-slack | `internal/core/bridgepost.go` (`CheckBridgePost`) | the rules of `right`, `request`, `close`, `chosen` and `position` |
| statefs-slack | `internal/core/approve.go` (`Decide`), `render.go`, `internal/adapter/slack/ask.go` | choices, `needs`, the refuse form, the result line |
| statefs-slack | `internal/adapter/gatewayhttp/plugin.go`, `people.go` | the new items, with `includes` and `parent`; `GET` and `PUT` |
| statefs-slack | a new `internal/core/request.go`, `render.go` (`postKinds` gets `post.move`), migration `008_work.sql` | requests, the live message, the list for `status` |
| parley | `pkg/event/event.go` | reads `_act` |
| parley | `pkg/plugin/shared.go` (`formatPost`), `postrows.go` | the mark, the clean fields, and the age |
| parley | `cmd/parley` (`join`, `arm`), a small command to confirm | the pinned gateway name |
| parley | `pkg/plugin/work.go` | the first row with an id wins; a request that is given back wakes the agents |
| parley | `cmd/parley` | `--choice`, `--needs`, `approve check` |

The core holds the rules and the ports. The adapters hold Slack, Postgres and HTTP. Each new port gets a fake and a conformance test, as the others have.

## 8. Build order

| Step | What | Release |
|---|---|---|
| 0 | The grid in home | home v0.5.54 |
| 1 | Instruct and the mark; one question, one row, with the position in the answer; parley shows the mark and cleans client fields | gateway v0.4.0, parley v0.5.0 |
| 2a | Merge, Release and Delete as settings of a link, and `needs` on a question: the message shows what it needs, only a person with that permission can approve it, and the answer carries `needs`. A refusal needs only Approve or Instruct. In parley: `post --needs` and `approve check`. | gateway v0.5.0, the next parley release |
| 2b | Choices (with `--choice` and `--want` in parley), the reason to refuse, the Markdown test | gateway v0.6.0, the parley release after it |
| 3 | `/statefs request`, the live message, `/statefs status` | gateway v0.7.0 |

- Each step is one pull request for each repo, with a review. The gateway goes first: an older parley ignores the new fields.
- The gateway describes Merge, Release and Delete only from step 2a, when they do something. A setting that does nothing must not be on the screen.
- A question with a `needs` that the gateway does not know (another word, another letter case, another type, an empty text, a content that cannot be read) gets no buttons, and a click on it is refused. It is never a usual approval.
- **Refuse.** A person may refuse any question when they may answer a usual question: Approve, or Instruct (which includes it). A refusal needs no Merge, Release or Delete. An approval of a question with a `needs` needs that permission, and Instruct with it.
- **Rolling update.** A worker of an older version shows the buttons of a question with a `needs` and writes an answer with no `needs`. `approve check --needs` says no to such an answer (exit 2), so no agent acts. An agent must always ask with `--needs`, and check with `--needs`.
- **Nothing changes for anyone until an admin turns a permission on.**
- No new Slack scope. The command text in the manifest changes in step 3, so the operator pastes the manifest one more time. No workspace has to approve the app again.

## 9. Decisions (2026-12-13)

- D1. A reason to refuse is optional.
- D2. "All connected members" is allowed for each permission. The help text warns. The default is nobody.
- D3. The channel gets one short note for each save that changes a right.
- D4. An agent always asks with buttons for a merge, a release and a delete.
