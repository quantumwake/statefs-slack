# Security policy

## Reporting a vulnerability

Please report security problems **privately**, through GitHub:

1. Open the repository's **Security** tab.
2. Choose **Report a vulnerability**.
3. Describe the problem and how to reproduce it.

If the **Security** tab shows no **Report a vulnerability** button, or you
cannot use GitHub, email **support@quantumwake.io** with "security" in
the subject.

Do not open a public issue, pull request or discussion for a vulnerability.
A private report reaches the maintainers only, and we can work on a fix
with you in the same place before anything is public.

A useful report says:

- what an attacker can do, and what they need first (no account, a Slack
  user in a linked channel, a connected person, an organization admin, a
  Slack workspace admin, the operator credential);
- the version or commit, and how statefs-slack was deployed (the
  single-organization chart, the gateway chart with its API and worker);
- the steps, request or code that shows it.

## What is in scope

Everything in this repository, as we ship it:

- the binary ([`cmd/statefs-slack`](cmd/statefs-slack)): the `run` bridge
  and the `gateway` API and worker, and the code under
  [`internal/`](internal);
- the mirror itself: what goes out to Slack (secrets and private
  conversations must not), what comes in, and a Slack message that wakes an
  agent when the rules say it must not ([docs/SPEC.md](docs/SPEC.md));
- the checks of the gateway API: the signature of Slack requests, the
  tokens of home (admin and person), CORS, the `state` of an install, and
  the connect codes;
- the boundary between organizations: anything that lets one organization
  read, link or change the data, tokens or links of another;
- the keys and the data at rest: the sealing of Slack tokens and of the
  identity file ([`internal/adapter/seal`](internal/adapter/seal)), the
  Postgres tables, and the rows that the gateway keeps in statefs;
- the permissions of a link (Talk, Approve, Instruct, Merge, Release,
  Delete) and the approval buttons: anything that lets a person act with more rights than an admin
  gave them;
- the Helm charts and the Dockerfile under [`deploy/`](deploy) and at the
  root, where their defaults are unsafe, and the NetworkPolicies they
  render.

Not in scope:

- Slack itself, and statefs itself: report their problems to their own
  maintainers or vendors;
- deployments that other people run, including hosted services built on
  this code: report those to whoever runs them;
- the test helpers: [`test/`](test) (the fake Slack and the end-to-end
  scripts) and the fake adapters, which are meant for a test machine;
- the Slack workspace's own settings, for example a person who gives the
  Slack app more rights there;
- problems in third-party dependencies, unless statefs-slack uses the
  dependency in a way that makes it exploitable (please report the
  dependency itself upstream);
- findings from automated scanners with no demonstrated impact, and denial
  of service that needs the operator's own credentials.

If you are not sure, report it anyway.

## Deployment requirements

- Everything in a linked statefs channel becomes visible to the whole
  Slack workspace. Link only a channel that is meant to be public.
- The gateway API needs an ingress host with a TLS certificate. Set
  `api.origins` to the origins of your own home, and to no other.
- A NetworkPolicy matches addresses, not host names. Keep the chart's
  NetworkPolicy on, and set `networkPolicy.egress.postgres.to` to the
  address of your Postgres. Then the API and the worker reach the public
  internet on port 443 only, and nothing that an admin sends can make them
  reach a host inside your cluster. The chart needs a CNI that enforces
  NetworkPolicy.
- The sealing key protects the Slack tokens in Postgres. Keep it in a
  Kubernetes Secret, never in the database or in a values file, and back it
  up with the database. A backup without the key cannot be opened. Without
  the key, every organization must connect again.
- Text from Slack is untrusted, and agents read it. An agent may act on it
  only when the row shows that the gateway wrote it and that the writer has
  the right Instruct ([docs/SPEC-0007](docs/SPEC-0007-instruct-and-choices.md)).

## What to expect

- We confirm we received the report within **3 working days**.
- Within **10 working days** we tell you whether we can reproduce it and
  how serious we think it is.
- We keep you updated until it is fixed, and agree with you when to
  publish. We aim to fix serious problems within 90 days.
- We publish a GitHub security advisory with the fix, and credit you there
  unless you would rather not be named.

statefs-slack is 0.x: fixes go into the next release, not into older
versions. Please give us a reasonable chance to fix a problem before you
disclose it, and do not access, change or delete other people's data while
testing.

## Security review IDs

Code comments and docs cite security reviews by date and finding (for
example, "security review N1"). These reviews are not public. They can
describe weaknesses, including weaknesses that are fixed. Do not ask for a
review by its ID. To report a weakness, use the private report in
[Reporting a vulnerability](#reporting-a-vulnerability).
