# The API of "talk to agents" for home

The contract between the gateway and home for [SPEC-0005](SPEC-0005-agents-in-slack.md) §3.1 and §7. home knows no Slack: it reads the calls from the plugin description (`GET /v1/plugin`, `version: 3`). Each call sends the caller's acting token as `Authorization: Bearer <token>`. An error is `{"error": "<text>", "code": "<code>"}`, as on the other routes.

## The description

```json
"people": {
  "connect": {
    "lookup":  {"method": "POST", "path": "/v1/slack/people/lookup", "body": ["code"]},
    "confirm": {"method": "POST", "path": "/v1/slack/people", "body": ["code"]}
  },
  "list":   {"method": "GET",    "path": "/v1/slack/people"},
  "remove": {"method": "DELETE", "path": "/v1/slack/people/{slack_user}"},
  "search": {"method": "GET",    "path": "/v1/slack/users?q={q}"}
},
"link_permissions": {
  "get": {"method": "GET", "path": "/v1/slack/links/{conversation}/permissions"},
  "set": {"method": "PUT", "path": "/v1/slack/links/{conversation}/permissions"},
  "search": {"method": "GET", "path": "/v1/slack/links/{conversation}/users?q={q}"},
  "items": [
    {"name": "talk", "label": "Talk", "kinds": ["post.comment"], "help": "…"},
    {"name": "approve", "label": "Approve", "kinds": ["post.ask_approval", "post.decision"], "help": "…"},
    {"name": "instruct", "label": "Instruct", "kinds": ["post.instruct"], "includes": ["talk", "approve"], "help": "…"},
    {"name": "merge", "label": "Merge", "kinds": ["post.ask_merge", "post.decision"], "parent": "instruct", "help": "…"},
    {"name": "release", "label": "Release", "kinds": ["post.ask_release", "post.decision"], "parent": "instruct", "help": "…"},
    {"name": "delete", "label": "Delete", "kinds": ["post.ask_delete", "post.decision"], "parent": "instruct", "help": "…"}
  ]
}
```

`{conversation}` is the `conversation` of the link, percent-encoded, as in the route that removes a link.

## The connect page (any person of the organization)

`/statefs connect` in Slack gives the address `<home>/plugins/slack/connect#code=<code>&org=<slug>`. `org` only helps home to select the organization (the `tenant` claim of the token): home does not show it or trust it. The code is in the fragment, so no server log has it. For the same reason it goes in the body of the calls, never in a path. home keeps it during the sign-in, and removes it from the address. It works one time, for 10 minutes.

| Call | Answer |
|---|---|
| `lookup` | `{"slack_user", "name", "image", "team", "team_name", "organization", "member", "expires_at"}` |
| `confirm` | `{"slack_user", "member"}` |

home shows: "Connect the Slack user **Dana** (`U07DANA`, Acme) to your account **dana** in **acme**?" It shows only values of the answer. Only a click on **Connect** calls `confirm`.

Errors: `code_expired` (410: unknown, used or expired; the gateway cannot tell which), `wrong_tenant` (403), `not_a_person` (403: the account is not a person, or has no `read`), `member_taken` (409: the account is connected to another Slack user), and `bad_request`, `unauthorized`, `rate_limited`.

## The settings of a link and the people (admin only)

| Call | Answer |
|---|---|
| `list` | `[{"slack_user", "name", "image", "member", "connected_at"}]` |
| `remove` | 204 |
| `link_permissions.search` | `{"users": [...], "loading": false}`: the people in the Slack channel of the link, at most 20 of `{"slack_user", "name", "real_name", "image", "member"}` |
| `people.search` | a plain list of the same people, from the channels of **all** links, with no `loading`. Use it only when the description has no `link_permissions.search` (an older gateway) |
| `get`, `set` | `{"talk": {"mode", "users": [...], "changed_by", "changed_at"}, "approve": {…the same…}, "instruct": {…the same…}}` |

- `mode` is `nobody` (the default), `all` or `selected`. `users` goes with `selected` only.
- One user in the answer is `{"slack_user", "name", "image", "member", "connected"}`. `member` is who the selection is for. `connected` is who the Slack user is connected to now. Both are `null` when there is none.
  - `member` is `null`: show "waiting: not connected".
  - `connected` is not `member`: the selection has stopped. Show "not active: select again".
- `items` is the list of permissions to show. `get` answers one object for each, by `name`. Today: `talk` (SPEC-0005), `approve` (SPEC-0006, Part A) and `instruct` (SPEC-0007).
- `includes` on an item names the permissions that it gives too. **Instruct includes Talk and Approve**: a person whom the link gives Instruct can talk to agents and answer their questions, also when Talk and Approve name nobody. The gateway enforces this; home only draws it. `merge`, `release` and `delete` have `parent: "instruct"`: a person has one only when the link gives them Instruct too (older than the click), whatever is stored for the sub-permission. A question that has `needs: "merge"` (or release, delete) is approved only by a person with that permission. The other items have no `includes`.
- `kinds` on an item names the kinds of posts that the permission needs on a statefs channel with kind rules ([SPEC-0008](SPEC-0008-slack-rights-to-kinds.md) §5). `link_actions.add.grant_kinds` names the kinds that the seat of the gateway needs there: home sends them with the `write` grant. On a channel with no kind rules, neither has an effect.
- `set` takes `{"talk": {"mode", "users": [{"slack_user", "member"}]}, "approve": {…the same…}, "instruct": {…the same…}, "merge": {…}, "release": {…}, "delete": {…}}`. Send any of them. A permission that the body does not name stays as it is: a page that does not know `instruct` and sends only `talk` and `approve` never resets it, and a page that does not know `merge`, `release` or `delete` never resets them. When one is refused, none is stored.
  - For a user who is already in the list, send `member` back as you got it. Then a save for another reason changes nothing for them, also when their selection has stopped.
  - For a user from the search, send the `member` of the search, or `null`.
  - For "select again", send the value of `connected` as `member`. Do this only when the admin clicks it.
  - If a connection changed in the meantime, the answer is `selection_changed` (409) and nothing is stored: read the settings again.
- `loading` is `true` while the gateway still reads the names of a large channel (minutes, or hours for thousands of people). Show the people that came, and below them that there may be more; show the same when the list is empty. A search for the exact Slack user id works at once.
- The errors of a search: `not_member` (409: the app is not in the Slack channel) and `private` (409: the workspace must approve the app again). `people.search` also answers `names_loading` (409) when it found nobody and names are still being read. `set` answers `not_in_channel` (409) for a new person who is not in the Slack channel, and `names_loading` (409) for one whom Slack did not name yet; it stores nothing then. The description has words for each.
- Show the Slack user id and the image beside the name. Two people can have one name.

- After a `set` that changes who has a permission (the mode, or the selected Slack users), the gateway posts one short note in the Slack channel, for example `Permissions changed by alice: Instruct is now for Dana, Bob.` One note for each save; none when nothing changed. It never pings anybody and holds no secret. If the note cannot be posted, the save still works. home does nothing for this.

## The mark on a post

For an agent, the gateway writes `content.slack.right` on each addressed message (a thread reply, a typed name, a question of `/statefs ask`): `"talk"` or `"instruct"`, the widest right that the writer had when the worker read the permissions. A button answer (`content.slack.decision`) never has a `right`. A post with no `right` (a person who is not connected, or an old gateway) gives the agent no right. A post with `"instruct"` has the kind `post.instruct`; one with `"talk"` is a `post.comment` (SPEC-0008).

```json
"slack": {"member": "dana", "user": "U07DANA", "address": "thread", "right": "instruct"}
```

Errors: `link_not_found` (404), `selection_changed` (409), `not_connected` (409), and those of the other admin routes.
