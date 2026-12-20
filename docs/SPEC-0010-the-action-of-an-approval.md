# SPEC-0010: An approval is for one named action, and can be revoked

| | |
|---|---|
| Status | Built in the gateway, 2026-12-19 (v0.9.0). It needs parley v0.7.0 or newer, which sends `content.action` and checks it. |
| Builds on | [SPEC-0006](SPEC-0006-approval-gates.md) (the two buttons), [SPEC-0007](SPEC-0007-instruct-and-choices.md) (Merge, Release, Delete) and [SPEC-0008](SPEC-0008-slack-rights-to-kinds.md) (the kinds) |
| Read by | parley: it runs the action only when the decision is for that same action |

**Problem.** A person approved the words of an agent. Nothing tied the approval to what the agent then did, and nobody could take an approval back.

**Decision.** A question for a merge, a release or a delete names its action in fields. Slack shows those fields, and the decision carries them. An approval lasts for a short time, and a person can revoke it in that time.

## In plain words

1. An agent asks to merge, release or delete. Slack shows what exactly: the pull request and the commit, the tag, or the target.
2. **Approve** approves that action and nothing else. The message then has the button **Revoke** until the approval ends.
3. **Refuse** opens a small form for a reason. The reason is optional, and the agent gets it.
4. A question that does not name its action has no Approve. It can only be refused.

## 1. The question: `content.action`

```json
{"kind":"merge","repo":"quantumwake/statefs","pr":31,"head":"<the full commit>"}
{"kind":"release","repo":"quantumwake/statefs","tag":"v0.7.3","head":"<the full commit>"}
{"kind":"delete","target":"namespace orders"}
```

| Field | Rule |
|---|---|
| `kind` | the word of the question kind: `merge` for `post.ask_merge`, `release` for `post.ask_release`, `delete` for `post.ask_delete` |
| `repo` | `owner/name` on GitHub. A merge and a release need it. A delete may have it. |
| `pr` | a whole number above 0. A merge needs it. |
| `head` | the full commit: 40 or 64 characters, `0-9a-f`. A merge and a release need it. |
| `tag` | a release needs it. At most 100 of `A-Z a-z 0-9 _ . / + -`, and the first one is a letter, a digit or `_`. |
| `target` | a delete needs it. At most 200 characters of plain ASCII on one line, with no backtick and no space at the start or the end. So a person reads exactly what is stored: no hidden character, and no letter of another alphabet that looks the same. |

- **The gateway is strict.** A field that is missing, has a wrong form, or is not for that kind makes the whole action unreadable, and nobody can approve it. Otherwise a person would approve something that Slack did not show.
- `content.action` is an object. A sealed row can give it as the text of its JSON, and the gateway reads both.
- `post.ask_approval` has no action, and its approval is never one for a merge, a release or a delete. An agent chooses the words of its question, so a usual question can look like a merge. The decision names the kind of the question, and a reader must check it.
- An old `post.question` with `needs` follows the same rules as the new kinds.

## 2. What Slack shows

Slack has no button that a person sees and cannot click. So a question that nobody can approve has no Approve. The gateway checks the action again at the click, so a forged click on Approve does nothing.

The button Approve carries a mark of the line that the message shows. A message from an older version of the gateway does not show the action and has no mark: a click on it does not count, the message then shows the action, and the person can click again.

| State | Line of the gateway | Buttons |
|---|---|---|
| open | `Merge: quantumwake/statefs #31 · commit 543b7a1c0d` | Approve, Refuse |
| no action, or one that cannot be read | `No action named.` or `The action cannot be read.` | Refuse |
| approved | `Approved by @dana (dana)` | Revoke |
| approved, and the time is over | the same | none |
| refused | `Refused by @dana (dana): <reason>` | none |
| revoked | the line of the approval, then `Revoked by @sam (sam) <time>` | none |

The line comes before the words of the agent. The gateway writes it, and makes the link to the pull request itself. The blocks of each state, and the form, are in [`internal/adapter/slack/testdata`](../internal/adapter/slack/testdata). Paste a file in Slack's Block Kit Builder to see it.

## 3. The decision: `content.slack`

These fields are new, beside those of SPEC-0006 A3 and SPEC-0008:

| Field | Value |
|---|---|
| `decision` | `approved`, `refused` or `revoked` |
| `decided_at` | when the gateway got the click, from its own clock: UTC with milliseconds, `2026-12-19T03:10:00.123Z`. `ts_ms` of the row is the same time. |
| `reason` | only on a refusal, and only when the person wrote one. One line of at most 500 characters. The text of the post has it too, as "Reason from dana: …". A reason is never an instruction. |
| `action` | the action of the question as an object, with the same fields and values. It is not there when the gateway could not read it. An approval of a merge, a release or a delete always has it. |

## 4. Revoke

| Action | An approval lasts |
|---|---|
| merge | 1 hour |
| release, delete | 15 minutes |

- The time starts at `decided_at` of the approval. A usual approval has no such time, so it has no Revoke.
- A revocation is a second `post.decision`, with its own event id and the same `to`, `reply_to`, `question`, `position` and `action`.
- **A revocation wins, whatever the order of the rows.** A reader that finds one must not act.
- A channel of statefs can be linked to more than one Slack channel. Then each message shows the decision, and each has Revoke.
- Each person who can refuse the question can revoke its approval. It only takes a permission away.
- After a revocation the question stays closed. The agent asks again.
- The button goes when the time is over, at most 30 seconds late. A click that comes after the end does not count, also when the button is still there. A click that came in time counts, also when the gateway stores it later.
- Revoke cannot stop an action that parley has already run.

## 5. What never changes a decision

- A second click, the other button, or a repeat from Slack.
- A deleted message in Slack, or an edited one.
- A restart: the decisions are in the conversation, and the end of each approval is in the journal.

## 6. Failures

| What fails | What happens |
|---|---|
| Slack does not open the form of Refuse | The person sees an error at the button, and clicks again. Nothing was decided. |
| The reason looks like a password or a key | The form stays open and says so. Nothing is stored. |
| Slack does not take the new message | The gateway tries five more times, with more time between them (about 15 minutes). The decision counts all the same. |
| The worker stops after it stored a decision | The next worker finds the decision in the channel, and changes the message. |
| A person with no permission clicks Refuse, or somebody answered the question before | The form opens all the same. After it is sent, the person gets a private line that says why it did not count. |
| The revocation cannot be stored | The worker tries again, for at least 1 hour, the longest time that an approval lasts. Until it is stored, the approval counts. |
| The kind rules of the channel do not allow `post.decision` | Nothing is stored and nothing is tried again. The person gets a private line, and the approval still counts. |

## 7. Order of the releases

A parley that sends `content.action` (`parley post --action`) must be released first: that is v0.7.0. A question for a merge, a release or a delete from an older parley names no action, so nobody can approve it in Slack after this version of the gateway is deployed.

Inside the gateway, the API process and the worker can have different versions for a short time. An API process of the older version answers a click on a new Approve with an error, and nothing is stored. The person clicks again after the update. After a roll back, the agent must ask again.
