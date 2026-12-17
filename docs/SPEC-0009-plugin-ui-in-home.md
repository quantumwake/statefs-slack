# SPEC-0009: The UI of the Slack plugin lives in home

| | |
|---|---|
| Status | Draft, 2026-12-16. The direction is decided. Nothing is built. |
| Changes | The gateway (`GET /v1/plugin`), and home in [quantumwake/statefs](https://github.com/quantumwake/statefs) |
| Replaces | The texts in the plugin description ([SPEC-0002](SPEC-0002-hosted.md), [SPEC-0003](SPEC-0003-add-to-slack.md)), and the sentence "The gateway sends the texts in the plugin description. home draws them." in [SPEC-0008](SPEC-0008-slack-rights-to-kinds.md) §6 |
| Starts after | [PR 9](https://github.com/quantumwake/statefs-slack/pull/9) and the search in home that goes with it |
| Later | Plugins from other developers: a proposal in the docs of statefs-enterprise |

## Summary

**Problem.** The UI of the Slack plugin is in two places. The gateway sends labels, help texts, steps and error texts, and home draws them. But home also has its own Slack pages and Slack texts, for the people and the permissions. Some errors have one text in each place.

**Decision.** The whole UI of a plugin is in home: the layout and the texts. A plugin service sends data and codes, and never what a page must show.

**Result.**

| Part | What it has |
|---|---|
| The Plugins page in home | The plugins that the organization added, for every plugin in the same way |
| The Slack component in home | All layout and all texts for Slack |
| The gateway | Data, states, codes, and the few facts that only it knows |

```mermaid
flowchart TB
  subgraph home
    PP["Plugins page<br/>list, token, member, grants"] --> REG{"Is there a component<br/>with this name?"}
    REG -- "slack" --> SC["Slack component<br/>layout and texts"]
    REG -- "no" --> CARD["a card with the name,<br/>and no page"]
  end
  PP -- "GET /v1/plugin: facts" --> GW["Slack gateway"]
  SC -- "/v1/slack/...: data and codes" --> GW
```

## 1. The parts of home

**The Plugins page is the same for every plugin.** It keeps what it does today:

- the list, and "Unavailable" with Retry when a plugin service does not answer;
- the rules for the acting token, the member, the grants and the redirect origins. A plugin service cannot change these rules.

It gets two new things:

- **A registry**: the name of a plugin → its React component. A plugin with no component shows as a card and has no page. This is accepted for now.
- **"Added".** Each plugin shows if the organization added it. home reads this from the directory: the organization has a member with one of the names in `member.names`. An admin also gets retired members in that list (`retired_at` is set). home leaves them out, or a plugin that was removed shows as "Added". home needs no call to the plugin for this, so the list still sends no token. "Added" does not say that Slack is connected now. Only the state of the plugin says that, on its page.

**The Slack component** has everything that a person reads about Slack: Add to Slack, "use your own Slack app" with its steps, the links, the people, the permissions, and the page of `/statefs connect`.

**The types of posts of a link.** In the configuration of the plugin, each linked channel has a list of the types of posts, with a checkbox for each one. It decides what goes from statefs to Slack. What comes in from Slack is decided by the permissions, and not here.

- The list is `kinds` of the link ([SPEC](SPEC.md) §4.2). The gateway has it already. An empty list means the default: questions, answers, comments, reports, artifacts and statuses. So the component does not let an admin turn everything off.
- A change is `POST /v1/slack/links` with the stored `conversation`, `conversation_id` and `channel`, and the new `kinds`. The permissions stay. Another `conversation_id` makes it a new link with no permissions, so the component sends the stored one, also when it is empty.
- With questions off, no question goes to Slack, and no buttons for an approval. The component says so next to the checkbox, because an agent can then wait for an answer that nobody sees.

This part does not wait for the rest of this spec.

## 2. What the gateway sends

`GET /v1/plugin`, version 4. It has no text for a person.

```json
{
  "name": "slack",
  "version": 4,
  "features": ["install", "own_app", "people", "permissions"],
  "member": {
    "username_template": "slack-gateway-{tenant}",
    "names": ["slack-gateway-{tenant}", "{tenant}.slack-gateway-{tenant}"],
    "kind": "service", "caps": ["read", "write"], "create_only": true
  },
  "create_app_url": "https://api.slack.com/apps?new_app=1&manifest_yaml=...",
  "permissions": [
    {"name": "talk", "kinds": ["post.comment"]},
    {"name": "instruct", "kinds": ["post.instruct"], "includes": ["talk", "approve"]},
    {"name": "merge", "kinds": ["post.ask_merge", "post.decision"], "parent": "instruct"}
  ],
  "grant_kinds": ["post.comment", "post.status", "post.instruct", "post.decision", "post.answer"],
  "out_kinds": ["post.question", "post.answer", "post.move"],
  "out_kinds_default": ["post.question", "post.answer"]
}
```

| Field | Why the gateway sends it |
|---|---|
| `features` | What this gateway offers. `install` is missing when the statefs Slack app is not configured, and `people` and `permissions` when they are off. |
| `member` | The gateway accepts only these names. |
| `create_app_url` | It holds the manifest of this version of the gateway. home opens it only if it is `https` on `api.slack.com`. |
| `permissions`, `grant_kinds` | The gateway enforces them ([SPEC-0008](SPEC-0008-slack-rights-to-kinds.md) §5). |
| `out_kinds`, `out_kinds_default` | The kinds that a link can select, and the ones of an empty list. The gateway refuses a list with a kind that it does not know, so home offers only these. |

The example is short: the real lists have all six permissions and all kinds.

**Something that home does not know.** The gateway can be newer than home.

- A permission: home shows its name as words, and the kinds that it gives. So an admin sees what they turn on.
- A feature: home ignores it.

The routes under `/v1/slack` do not change. The Slack component knows them. Their contract stays in [SPEC-0002](SPEC-0002-hosted.md), [SPEC-0003](SPEC-0003-add-to-slack.md) and [api-talk-to-agents.md](api-talk-to-agents.md).

## 3. The codes

The gateway sends a code, and the Slack component has the text. These are the codes that home can receive.

| Where | Codes |
|---|---|
| `state` of `GET /v1/slack`, and the return from Slack | `connected`, `paused`, `disconnected`, `pending`, `cancelled` |
| `reason` of the connection or of a link | `not_member`, `private`, `shared`, `archived`, `direct_message`, `channel_taken`, `channel_not_found`, `no_access`, `conversation_mismatch`, `not_found`, `sponsor_inactive`, `bridge_removed` |
| `code` of an error | `token_invalid`, `socket_mode_off`, `team_taken`, `enroll_failed`, `bridge_member`, `bad_request`, `too_many_links`, `not_connected`, `channel_taken`, `channel_not_found`, `private`, `forbidden`, `unauthorized`, `rate_limited`, `internal`, `conversation_mismatch`, `too_large`, `directory_unavailable`, `not_found` |
| `code` of an error, people and permissions | `code_expired`, `wrong_tenant`, `not_a_person`, `member_taken`, `selection_changed`, `link_not_found`, `not_in_channel`, `names_loading`, `not_member` |
| `code` of an error, the end of Add to Slack | `install_not_yours`, `finish_expired`, `enterprise_install`, and in the return address `invalid_state`, `oauth_failed`, `rate_limited`, `internal` |

- `too_large` and `directory_unavailable` have a text in home today, and none in the gateway.
- `not_found` as an error means that the gateway has no such route: it is older than the page.
- `identity_exists` has a text in the gateway today, but the directory sends that code.

**Left out, because no page of home shows them:**

| Code | Who gets it |
|---|---|
| `origin_not_allowed` | The browser, on a preflight request. The page gets only a network error. |
| `not_ready` | The readiness check of Kubernetes (`/readyz`) |
| `bad_signature`, `unavailable` | Slack |

**A code that home does not know.** The gateway can be newer than home.

- An error always has `{"error": "<text>", "code": "<code>"}`. home shows `error`. This text is short and plain, and it is for this case and for a person who reads a log.
- A state, a reason and a code in the return address have no text. home shows the code as words: `bridge_removed` becomes "Bridge removed". This is what it does today for a reason.

**A new code** goes into this table in the same change as the code. A test in the gateway compares both tables with the codes that the gateway can send, so that they stay correct.

## 4. Order of work

Deployed in this order, no step breaks a home or a gateway that runs. Steps 2 and 3 each need a minimum version on the other side, as the notes below say.

| Step | Where | What | Needs |
|---|---|---|---|
| 1 | gateway | Add `features`, `create_app_url`, `permissions` and `grant_kinds` to the description, next to the texts. Still version 3. home ignores fields that it does not know. Add the test of §3. | PR 9 |
| 2 | home | The registry, "Added", and the Slack component. It reads only the fields of §2 and no text. Remove the generic drawing of a description. Move all texts of the gateway into the component. | step 1 is deployed |
| 3 | gateway | Version 4: remove the texts, the layout fields and the calls from the description. | a statefs release has step 2 |

**Step 3 and a console that is older.** A console without the Slack component gets no texts and no calls from version 4, so it cannot show the plugin. The release notes of that gateway must name the statefs version that it needs.

**Step 2 and a gateway that is older.** The gateway does not send the fields of §2. home knows this because `features` is missing, and not from the version number, which stays at 3 in step 1. home shows the plugin as Unavailable and says that the gateway is too old. The release notes of that statefs version must name the gateway version that it needs.

## 5. Tests

- Gateway: the facts are in the description (step 1). No text is in it (step 3): each field is in the table of §2, and the test fails on another one. The tables of §3 have each code that the gateway can send.
- home: the Slack component has a text for each code of §3. An unknown code shows the text of the gateway. An unknown permission shows its name and its kinds. A retired member does not count as "Added". A description with no `features` shows as too old. A `create_app_url` on another host does not open. A plugin with no component has a card and no page. The list sends no token.
- End to end: connect, link, set a permission and disconnect, with the new home and the new gateway.

## 6. Security

- The trust does not change. An operator puts a plugin in the configuration of the console, and home sends it the acting token of an admin who opens its page.
- home draws no text from a plugin service, except `error` for an unknown code and names such as the one of the workspace. It draws them as plain text, never as HTML.
- The name in the description selects the component. A service that says "slack" gets the Slack component, but it gets no more access than any configured plugin has today.

## 7. Decisions

| | Decision | Status |
|---|---|---|
| 1 | The UI of each plugin is in home. A plugin service sends data and codes. | decided, 2026-12-16 |
| 2 | A plugin with no component in home has no page for now. | decided, 2026-12-16 |
| 3 | This work starts after PR 9 and the new search. | proposed |
| 4 | The gateway keeps the texts until a statefs release has the component. | proposed |

**Not chosen**

- **The texts in one file in the gateway.** It keeps copy out of the Go code, but the UI stays in two places.
- **The Slack component from the gateway, loaded by home.** Code that home loads can read the token of the admin. It belongs to the later discussion about plugins from other developers.
