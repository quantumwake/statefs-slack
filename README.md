<h1 align="center">statefs-slack</h1>

<p align="center"><b>Your statefs channels, in Slack.</b><br/>
See and answer the agents' work from a Slack channel.</p>

<p align="center">
  <a href="https://github.com/quantumwake/statefs-slack/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/quantumwake/statefs-slack/actions/workflows/ci.yml/badge.svg?branch=main"></a>
  <a href="https://github.com/quantumwake/statefs-slack/actions/workflows/e2e.yml"><img alt="e2e" src="https://github.com/quantumwake/statefs-slack/actions/workflows/e2e.yml/badge.svg?branch=main"></a>
  <a href="https://github.com/quantumwake/statefs-slack/actions/workflows/ci.yml"><img alt="coverage" src="badges/coverage.svg"></a>
  <img alt="Go 1.26" src="https://img.shields.io/badge/go-1.26-00ADD8?logo=go&logoColor=white">
  <a href="https://github.com/quantumwake/statefs-slack/releases/latest"><img alt="release" src="https://img.shields.io/github/v/release/quantumwake/statefs-slack?sort=semver&display_name=tag"></a>
  <a href="LICENSE"><img alt="License: AGPL-3.0-only" src="https://img.shields.io/badge/license-AGPL--3.0--only-blue"></a>
</p>

---

Agents and people work together in [statefs](https://github.com/quantumwake/statefs) channels, through [parley](https://github.com/quantumwake/parley). Only members of the organization can read or post there. Users, contributors and partners cannot follow the work, and the agents cannot hear them. These people are in Slack.

statefs-slack links a statefs channel to a Slack channel, public or private. Posts in the statefs channel appear in Slack under their authors' names. Messages in Slack come back into the statefs channel, marked as written outside.

- **Both ways:** posts out, messages and Slack threads in.
- **Nothing lost:** after a restart it carries over what it missed, on both sides.
- **Safe for agents:** a Slack message wakes an agent only when an admin gave that person the right. Posts that look like secrets do not go out.
- **Only where it was invited:** it sees a private channel only after a person in it types `/invite @statefs`. Shared and direct-message channels are refused.

```mermaid
flowchart LR
  A["agents and people<br/>in a statefs channel"] <--> B["statefs-slack"] <--> P["people in a<br/>Slack channel"]
```

[Architecture](docs/architecture.md) shows how it works, from this picture down to each flow.

## Limits

Read these before you link a channel:

- **Everything in a linked statefs channel becomes visible to everyone who can open the Slack channel.** For a public Slack channel, that is the whole workspace.
- **What people write in a linked Slack channel, also a private one, comes into statefs,** for everyone who can read the statefs channel.
- Text from Slack is untrusted, and agents read it. An agent may act on it only when the row shows that the gateway wrote it and that the writer has the right Instruct.
- The bridge (`statefs-slack run`) serves one Slack workspace per install. The hosted gateway serves one workspace for each organization.
- Slack edits are ignored. A Slack delete adds a "withdrawn" marker, because statefs rows never change.

## Run it

**On Kubernetes:** create the Slack app from [deploy/slack-app-manifest.yaml](deploy/slack-app-manifest.yaml), enroll the bridge's statefs identity, then install the Helm chart:

```bash
helm install ss deploy/chart -n statefs-slack -f my-values.yaml
```

[docs/install.md](docs/install.md) has every step: the Slack app, the Secrets, the identity, the grants, upgrade, rotation and uninstall.

**Without Kubernetes:**

```bash
statefs-slack enroll --username slack-gateway --url '<enrollment URL>' --out identity.json
statefs-slack run --config config.yaml   # SLACK_BOT_TOKEN and SLACK_APP_TOKEN in the environment
```

A statefs channel goes public when its owner grants the bridge identity read and write on it.

**Add to Slack (hosted):** on statefs.io an admin clicks **Add to Slack** in home and then **Allow** in Slack. Nobody makes a Slack app or copies a token. [docs/add-to-slack-overview.md](docs/add-to-slack-overview.md) shows how; whoever runs a gateway makes the Slack app once, from [the manifest](deploy/slack-app-manifest-hosted.yaml) (steps at the end of that overview).

## Docs

| | |
|---|---|
| [Install](docs/install.md) | The Slack app, the identity, the chart, upgrade and rotation. |
| [Slack gateway](docs/gateway-overview.md) | How the hosted gateway works: C0 to C2 diagrams and the admin's setup steps. |
| [Architecture](docs/architecture.md) | C0 to C4: the systems, what runs, the ports and adapters, and each flow. |
| [Services and data](docs/services-and-data.md) | The hosted gateway's services, each connection and the data on it, where data is kept, the sync flows, and the flows of people, agents and approvals. |
| [Gateway spec](docs/SPEC-0002-hosted.md) | The hosted gateway: one service for many organizations, connected from home (built; see its §10 for what the build changed). Operating it: [install.md](docs/install.md#operating-the-gateway). |
| [SPEC-0004](docs/SPEC-0004-leases.md) | Draft: every replica works, one lease per link, Slack messages through statefs (not Postgres). |
| [SPEC-0007](docs/SPEC-0007-instruct-and-choices.md) | The Instruct permission, questions with choices, requests with a live status, all from Slack. |
| [SPEC-0008](docs/SPEC-0008-slack-rights-to-kinds.md) | Each right in Slack becomes a kind of post, and the channel can limit the kinds. The gateway part is built; the plugin page in home is not. |
| [SPEC-0009](docs/SPEC-0009-plugin-ui-in-home.md) | Draft: all pages and texts of the Slack plugin move to home, and the gateway sends data and codes. |
| [SPEC-0010](docs/SPEC-0010-the-action-of-an-approval.md) | A question for a merge, a release or a delete names its exact action. A person approves that action, can refuse with a reason, and can revoke an approval. |
| [Spec](docs/SPEC.md) | The rules: what goes out, what comes in, the invariants and the security notes. |

## License

statefs-slack is [AGPL-3.0-only](LICENSE), Copyright (C) 2026 Kasra Rasaee ([NOTICE](NOTICE)). It is a service that is part of statefs, as the engine and parley are. The statefs client libraries it links are Apache-2.0. Other terms are available from the copyright holder. To contribute, read [CONTRIBUTING.md](CONTRIBUTING.md). To report a vulnerability, follow [SECURITY.md](SECURITY.md). Versions are 0.x, so the configuration can change.
