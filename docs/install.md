# Install statefs-slack

This page installs the bridge on Kubernetes with its Helm chart. To run the binary by hand, see "Without Kubernetes" at the end.

You need: a statefs tenant where you can mint an enrollment URL and where the owner of each conversation can grant access; a Slack workspace where you can create an app; a cluster with Helm 3.

Everything in a linked conversation becomes visible to everyone who can open the Slack channel: for a public channel, the whole workspace. What people write in the Slack channel, also in a private one, comes into the conversation.

## 1. The Slack app

Slack does not create an app from a manifest that has Socket Mode on, so the app is made first and Socket Mode is turned on after.

1. At <https://api.slack.com/apps>, choose **Create New App**, **From a manifest**, pick the workspace, and paste [deploy/slack-app-manifest.yaml](../deploy/slack-app-manifest.yaml) in the YAML tab. Choose **Create**. The scopes, the events, the command `/statefs` and the buttons come with the manifest. They are the same as in the app of Add to Slack.
2. **Settings → Socket Mode**: turn on **Enable Socket Mode**. Slack asks for an app-level token: name it `socket`, keep the scope `connections:write`, and generate it. Copy it (`xapp-…`). Do this before the next step: from now on, Slack sends everything over your bridge's own connection, and does not use the addresses in the manifest.
3. **Settings → Install App → Install to Workspace → Allow.** Copy the Bot User OAuth Token (`xoxb-…`).
4. In each channel to link, public or private, run `/invite @statefs`. The bot reads a channel only after it is invited. Copy the channel's id (channel details, at the bottom; it looks like `C0123456789`).

The bridge of this page mirrors only. It has no list of people: `/statefs` answers there that it is not set up. The hosted gateway has it ([SPEC-0005](SPEC-0005-agents-in-slack.md)).

### Update an app that was made before

An app made from an older manifest has no private channels, and perhaps no `/statefs`. Do this one time:

1. At <https://api.slack.com/apps>, open the app. **Features → App Manifest**: paste the new manifest. **Before you save, change `socket_mode_enabled: false` to `true`** in the text: the file has it off for a new app only, and saving it as it is turns Socket Mode off, so your bridge hears nothing and Slack sends your commands to the address in the file. Choose **Save Changes**.
2. **Settings → Socket Mode**: check that it is on. The app-level token stays the same.
3. **Settings → Install App → Reinstall to Workspace → Allow.** When the bot token stays the same, there is nothing to paste again. When Slack shows another one, connect again in home, or change the Secret.
4. In Slack, type `/statefs connect` (the gateway only).

## 2. The Secrets

The chart names two Secrets and never creates them with a real value.

```sh
kubectl create namespace statefs-slack
kubectl -n statefs-slack create secret generic statefs-slack-tokens \
  --from-literal=SLACK_BOT_TOKEN='xoxb-…' --from-literal=SLACK_APP_TOKEN='xapp-…'
```

The second Secret holds the bridge's statefs identity file. The enroll Job of the chart makes it (next step), or you make it by hand (see "Rotate the key").

## 3. The statefs identity

1. A tenant admin creates a service identity, for example `slack-gateway`, and mints an enrollment URL for it (single use, 15 minutes). The bridge's key gets the capabilities `read` and `write`, never `own` or `manage`.
2. Put the URL in a Secret that the enroll Job reads:

```sh
kubectl -n statefs-slack create secret generic statefs-slack-enroll --from-literal=url='https://directory.statefs.io/enroll#en_…'
```

3. The owner of each conversation to publish grants `slack-gateway` write access on it (a statefs grant of `write` includes read). **The grant is the switch that makes a conversation public.** Without it the link is refused.

## 4. Install

```sh
helm install ss deploy/chart -n statefs-slack \
  --set statefs.directory=https://directory.statefs.io \
  --set statefs.username=slack-gateway \
  --set 'links[0].conversation=statefs' --set 'links[0].channel=C0123456789'
```

The same with a values file: `helm install ss deploy/chart -n statefs-slack -f my-values.yaml`. The chart is not published as a package yet; the image is `ghcr.io/quantumwake/statefs-slack:<version>` (the release workflow builds it for each release: a merge to main that passes ci and e2e is released as the next patch, or as the version a pull request set in both charts; each chart's `appVersion` is the version of its image).

`statefs.directory` and at least one link are required; `helm install` fails with a message when they are missing. Before the Deployment starts, the enroll Job makes a key, enrolls it with the URL, and stores the identity file in the Secret `statefs-slack-identity`. It does nothing when that Secret already holds an identity. After it succeeds, delete the URL Secret.

A link may set `kinds` to opt in to work kinds, which stay out of Slack by default (request, claim, move, close, objective, assessment):

```yaml
links:
  - conversation: statefs
    channel: C0123456789
  - conversation: ops
    channel: C0987654321
    kinds: [post.report, post.status, post.claim]
```

Check it:

```sh
kubectl -n statefs-slack get pods
kubectl -n statefs-slack logs deploy/ss
```

The pod is ready when at least one link runs. A refused link is logged once with its reason (`no_access`, `not_found`, `private`, `direct_message`, `shared`, `archived`, `not_member`) and checked again every 5 minutes. `statefs-slack check --config config.yaml` runs the same checks and prints a table. Metrics are on `/metrics` of port 8080; the chart makes a Service, and a ServiceMonitor with `--set serviceMonitor.enabled=true`.

## Upgrade

```sh
helm upgrade ss deploy/chart -n statefs-slack -f my-values.yaml
```

The Deployment has one replica and the Recreate strategy, so two bridges never run at once. A config change rolls the pod. The journal is in statefs, so nothing is lost across an upgrade.

## Add or remove a link

Change `links` and upgrade. A link added starts at the head of its conversation and at the present in Slack: history before it is not copied. A link removed stops; its journal rows stay.

## Rotate

- **The Slack tokens.** Rotate them in Slack, update the Secret `statefs-slack-tokens`, and restart: `kubectl -n statefs-slack rollout restart deploy/ss`.
- **The statefs key.** Mint a new enrollment URL, put it in the URL Secret, and enroll into a new identity Secret: `helm upgrade ss deploy/chart -n statefs-slack --reuse-values --set identity.secretName=statefs-slack-identity-2`. Revoke the old key in the statefs console afterwards. Revoking a key stops the bridge at its next token exchange; revoking a conversation's grant stops that link within 5 minutes.
- **By hand.** `statefs-slack enroll --username slack-gateway --url '…' --out identity.json`, then `kubectl -n statefs-slack create secret generic statefs-slack-identity --from-file=identity=identity.json`, and set `enroll.enabled=false`.

## Uninstall

```sh
helm uninstall ss -n statefs-slack
```

Helm keeps the identity Secret (it is a hook resource), so a later install needs no new enrollment. Delete the Secrets, and revoke the key and the grants, when you remove the bridge for good. The journal namespace `statefs-slack/<team id>/journal` stays in statefs. The bridge never deletes a conversation.

## Without Kubernetes

```sh
statefs-slack enroll --username slack-gateway --url '<enrollment URL>' --out identity.json
export SLACK_BOT_TOKEN='xoxb-…' SLACK_APP_TOKEN='xapp-…'
statefs-slack check --config config.yaml
statefs-slack run   --config config.yaml
```

`config.yaml` is the file of SPEC §4.7; set `statefs.identityFile` to the identity file. Run one bridge for one workspace at a time.

## Operating the gateway

The gateway (docs/SPEC-0002-hosted.md) is one service for many organizations: the API that home calls (`statefs-slack gateway api`) and a worker that runs a bridge for each connected organization (`statefs-slack gateway worker`). An organization's admin connects Slack from home; an operator runs the gateway once. This section is for the operator. v1 (`statefs-slack run`, above) is unchanged and stays the way to run one workspace by yourself.

### What it needs

- **Postgres 16 or newer**, with a database of its own. The API applies the embedded migrations at start, under an advisory lock, so two replicas that start together do not race. Give the chart the DSN in a Secret (`postgres.mode: external`).
- **A sealing key.** The organizations' Slack tokens and `slack-gateway` keys are stored sealed with AES-256-GCM. The key comes from a Kubernetes Secret that you make; the chart never makes it, and it is never in a values file:

  ```sh
  kubectl -n statefs-slack create secret generic statefs-slack-sealing \
    --from-literal=keyId=k1 \
    --from-literal=keys="k1=$(openssl rand -base64 32)"
  ```

  `keys` holds one `<id>=<base64 of 32 bytes>` per line, and `keyId` names the key that seals. Every sealed value carries the id of the key that sealed it.
- **The directory's URL** (`statefs.directory`). The API asks it whether it accepts an acting token (`GET /api/v1/tenant/members` with the bearer), then reads `is_admin` and the `manage` capability from the token's claims itself; it takes only the directory's own kind of JWT. It reads the organization's members with the same token on connect, and enrolls each organization's key there: an enrollment URL of any other host is refused. The worker signs in to it as each organization's `slack-gateway`.
- **An ingress host** that home's browsers reach, with a TLS certificate (`ingress.tlsSecretName`: the chart refuses an ingress without one), and home's origin in `api.origins`: the API answers CORS for those origins and no other.

### Install

```sh
kubectl create namespace statefs-slack
kubectl -n statefs-slack create secret generic statefs-slack-database --from-literal=dsn='postgres://gateway:…@db.example:5432/statefs_slack?sslmode=require'
# the sealing Secret, as above
helm install gw deploy/gateway-chart -n statefs-slack \
  --set statefs.directory=https://directory.statefs.io \
  --set ingress.enabled=true --set ingress.className=nginx --set ingress.host=slack-gw.statefs.io \
  --set ingress.tlsSecretName=slack-gw-tls \
  --set 'api.origins={https://statefs.io}' \
  --set 'networkPolicy.egress.postgres.to[0].ipBlock.cidr=10.20.30.40/32'   # the DSN host's address
```

`postgres.mode=internal` runs a single Postgres in the release, with a throwaway password (`postgres.internal.password`): it is for tests and trials, not for production. The chart makes:

| Part | What | Notes |
|---|---|---|
| API | Deployment, 2 replicas, a Service and the Ingress | no state; `/healthz`, and `/readyz` (the database answers) |
| worker | Deployment, 1 replica, Recreate, a Service for `/metrics` | one bridge per organization; no ingress |
| NetworkPolicy | for the API, the worker and an in-release Postgres | the API takes ingress from the ingress controller only; the worker from `metrics.from` only (none by default); egress is DNS, Postgres, and the directory and Slack on 443 |

**The NetworkPolicies, and what to set.** A NetworkPolicy matches addresses, not host names. By default the API and the worker reach Slack and the directory as "the public internet on 443": `0.0.0.0/0` without the private (`10/8`, `172.16/12`, `192.168/16`), carrier-grade NAT (`100.64/10`), link-local (`169.254/16`, the cloud metadata service) and loopback ranges, so nothing an admin sends can make them reach a host inside the cluster or the VPC. Set:

- `networkPolicy.egress.postgres.to`: required with an external Postgres; the peer of the DSN's host (an `ipBlock` of its address, or a selector when it runs in the cluster). The chart does not render without it, rather than allow `0.0.0.0/0:5432`. An in-release Postgres is reached by its pods only.
- `networkPolicy.egress.statefs.to`: when the directory runs in the same cluster, the namespace of the ingress controller that serves the directory's public URL (for example `namespaceSelector` of `ingress-nginx`). `--directory` must be exactly the directory's public URL (scheme, host and port), because the gateway enrolls only at that origin; so in-cluster traffic goes through the ingress, not straight to the directory's pods. With any other value, every connect answers `400 bad_request`.
- `metrics.from`: the peers that may scrape the worker's `/metrics`, for example your Prometheus (`namespaceSelector` of `monitoring`). With none, the worker takes no ingress and its pod does not carry the `prometheus.io/scrape` annotation.

Both Deployments run as non-root user 65532 with a read-only root file system, no capabilities and no ServiceAccount token, as v1 does. The chart takes `values.schema.json`: a missing directory, an ingress with no host and an internal Postgres with no password do not render.

### Check it

```sh
kubectl -n statefs-slack get pods
kubectl -n statefs-slack logs deploy/gw-worker
curl -s https://slack-gw.statefs.io/v1/plugin | head -c 300     # the plugin description; no token needed
kubectl -n statefs-slack port-forward svc/gw-worker 8080 &
curl -s localhost:8080/metrics | grep statefs_slack_gateway
```

`statefs_slack_gateway_orgs_running` says how many organizations have a bridge that runs now. The worker logs one line when an organization's bridge starts, stops by itself, or is disconnected because Slack no longer accepts its tokens. It never logs a token, an enrollment URL or a body.

### What an admin sees, and what you may be asked

- **`token_invalid`**: a Slack token was refused. **`socket_mode_off`**: the app-level token cannot open Socket Mode. **`team_taken`**: the Slack workspace is joined to another organization (one workspace, one organization). **`enroll_failed`**: the enrollment URL is spent or older than 15 minutes; home mints a new one.
- **An organization that shows disconnected** with the reason "Slack no longer accepts the tokens": the admin removed the app, or revoked its tokens. Nothing is lost: the links stay. The admin connects again with new tokens. Slack's `app_uninstalled` and `tokens_revoked` events do the same at once; the app must subscribe to them (the manifest comment lists the events).
- **The member's name.** Each organization's bridge is the statefs member `slack-gateway-<tenant slug>` (a statefs username is global, and the directory will not mint credentials for an identity that has a seat in another tenant); in a self-service organization (every statefs.io organization) the directory names it `<tenant slug>.slack-gateway-<tenant slug>`. home adds it with `create_only` and mints its enrollment URL for the name the directory answered. **`identity_exists`** on that add: the name is already used by another identity; remove it, or ask an operator. **`bridge_member`**: the organization has no such service member, or the URL was minted for another identity (revoke that new key in the console). **`bad_request`** with "not a URL of this gateway's directory": the URL came from another directory. Do not remove the member while the organization is connected: its journal belongs to it, and a member with another name cannot take the journal over.
- **A link that is refused** shows its reason in `GET /v1/slack` (`not_member`: type `/invite @statefs` in the channel; `private`: the workspace approved the app before it could read private channels, so add it again, or update your own app as in §1; `no_access`: the grant of `slack-gateway` on the conversation was removed).

### Rotate the sealing key

1. Add a line to the Secret: `kubectl -n statefs-slack edit secret statefs-slack-sealing` (`keys`: add `k2=<new base64 key>`), and set `keyId` to `k2`. Keep the `k1` line.
2. Restart the API and the worker: `kubectl -n statefs-slack rollout restart deploy/gw-api deploy/gw-worker`. They open old values with `k1` and seal new ones with `k2`.
3. Values sealed with `k1` stay until an organization connects again (which seals everything anew). Drop the `k1` line only when no organization is left that connected before the rotation, or when you accept that those organizations must connect again. A worker that cannot open an organization's secrets logs it and retries; it does not disconnect the organization.

### Back up, restore, delete

Postgres holds the gateway's whole state: back it up like any database, and the sealing Secret with it (a backup without the key cannot be opened). The journals of the bridges are in statefs, in each organization's tenant, as in v1. When an admin disconnects, the organization's rows and sealed secrets are deleted for good; removing the member `slack-gateway` in home revokes its key.

### Upgrade

`helm upgrade gw deploy/gateway-chart -n statefs-slack -f my-values.yaml`. The API rolls; the worker is recreated, so for a few seconds no bridge runs, and each bridge catches up from the journal and Slack's history when it starts, as v1 does after a restart.

### Test it

`make e2e-gateway` (the script is `test/e2e/gateway.sh`) brings up statefs on a kind cluster, a fake Slack with two workspaces, and this chart with an in-release Postgres, then runs two organizations through connect, mirror, isolation, a revoked token, a disconnect and an uninstall. It reads no kubeconfig of yours and calls no real Slack or statefs service (docs/SPEC-0002-hosted.md §10).
