# Contributing to statefs-slack

Thank you for helping. This page says how to build and test statefs-slack,
what a pull request needs, and the license your contribution comes under.

**Before you start:** every contribution needs a signed Contributor License
Agreement (CLA). See [Contributor License Agreement](#contributor-license-agreement)
below.

## Build and test

You need Go (the version in [`go.mod`](go.mod)), and Helm for the chart
checks.

```bash
make build           # compile the binary into bin/
make fmt test        # gofmt check, then all tests with the race detector
make cover           # the coverage gate: 95% of statements in internal/
make lint            # go vet, and the chart renders and refusals
make license-check   # every dependency must be compatible with AGPL-3.0
```

`make test` also runs `internal/archtest`, the check of the hexagonal
boundaries. The Postgres adapter's tests need a Postgres: they start one
with Docker, or use the server in `STATEFS_SLACK_TEST_PG`, or skip with a
message.

The end-to-end test (`make e2e`, `make e2e-gateway`) needs Docker, kind and
Helm. It sends nothing off your machine. The tests must not need a Slack
account or a statefs account: [`test/fakeslack`](test/fakeslack) is the fake
Slack.

On `main`, CI also redraws the coverage badge in [`badges/`](badges).

## Layout

The code follows the hexagonal pattern: the core has the types, the ports
and the use cases, with no I/O. Each adapter implements a port. Each port
has a fake and a conformance suite.

```text
cmd/statefs-slack   the binary: run, check, enroll, gateway
internal/core       the domain: types, ports, use cases, one fake per port
internal/core/coretest  the conformance suites for the ports
internal/adapter    slack, statefs, postgres, gatewayhttp, seal, keyfile, kubesecret
internal/app        the runner, the supervisor, metrics
internal/archtest   the test of the boundaries
deploy/             the two Helm charts and the Slack app manifests
docs/               the specifications, the architecture and the install guide
```

[docs/architecture.md](docs/architecture.md) shows the code from the whole
system down to each flow. [docs/SPEC.md](docs/SPEC.md) has the rules.

## Pull requests

- **One topic per pull request.** For anything large, or anything that
  changes what goes to or from Slack, open an issue first so we can agree
  on the shape before you build it.
- **Describe it in plain words first:** what changes for someone using
  statefs-slack, with a small worked example. Then the detail, and what you
  ran to test it.
- **Tests come with the change.** A bug fix carries a test that failed
  before it; a new behavior carries tests for it and for what it refuses.
- **Run the checks yourself** (`make fmt test cover lint license-check`),
  and say in the pull request what you ran.
- **Do not change the version** unless a release must be a minor or a
  major one. A merge to main releases by itself: when ci and e2e pass on
  main, the release workflow sets both charts to the next patch and tags
  it (`.github/workflows/release.yml`, `scripts/release-plan.sh`). To make
  a minor or a major version, set `version` and `appVersion` in both
  `deploy/chart/Chart.yaml` and `deploy/gateway-chart/Chart.yaml` in the
  pull request; the workflow then releases that version.
- **Code style:** return early with guard clauses rather than nesting
  `if`s; give every package a doc comment; write comments that say *why*,
  for a reader with no context. Run `gofmt`.
- **Keep it public-safe:** no secrets, tokens, real email addresses, home
  paths or real hostnames of a deployment in code, tests or examples. Use
  `example.com` and `example.test`.

Security problems are not pull requests: see [SECURITY.md](SECURITY.md).

## Licensing

statefs-slack is open source under **AGPL-3.0-only** ([LICENSE](LICENSE)).
Your contribution is published under that license.

## Contributor License Agreement

Contributions to statefs-slack **require a signed Contributor License
Agreement** before they can be merged.

Why: the copyright holder, Kasra Rasaee ([NOTICE](NOTICE)), licenses
statefs-slack under the open-source license above **and also grants other
terms** (for example, a commercial license for someone who cannot use the
AGPL). To offer your contribution under those terms as well, the copyright
holder needs your permission to do so. The CLA gives that permission. You
keep the copyright in your work, and your contribution stays available
under the open-source license.

The agreement is in [CLA.md](CLA.md). It is currently a **draft** under
review; how to sign it will be described here once it is final. You are
welcome to open issues and pull requests in the meantime, but they cannot
be merged until the agreement is in force and signed.
