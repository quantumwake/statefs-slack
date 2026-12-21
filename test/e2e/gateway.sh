#!/usr/bin/env bash
# gateway.sh: the kind end to end of the gateway (docs/SPEC-0002-hosted.md
# §9 step 5). It brings up statefs on its own kind cluster (the statefs
# repo's `make install`), a fake Slack with two workspaces (test/fakeslack
# Hub), and the gateway with its chart (deploy/gateway-chart: the API with
# two replicas, the worker, an in-release Postgres, an ingress), the image
# built from this checkout. There are TWO organizations: the rig's tenant
# "demo" (org A, Slack workspace acme) and a second tenant "globex" (org B,
# workspace globex), made with the operator token in the rig's state
# directory. Each has an admin with a real acting token from the kind
# directory. A third organization, "initech" (workspace initech), is
# SELF-SERVICE: an account made it, the way statefs.io makes every
# organization, through the rig's mock identity provider.
#
#   connect     for each org, as home will do it with the admin's acting token:
#               find the plugin's member, or add slack-gateway-<tenant> with
#               create_only, mint its enrollment URL for the name the
#               directory answered (the directory's member and enroll-token
#               routes), then POST /v1/slack/connect with that username;
#               list the channels; grant slack-gateway write on a
#               conversation; add a link, and see it run (one link to a
#               channel the bot is not in is refused)
#   selfservice the self-service org initech: a person signs up at the mock
#               provider, gets an account and creates the organization
#               (POST /api/v1/account/tenants); its admin (an account
#               session) connects as home does, the directory names the
#               member initech.slack-gateway-initech, the gateway takes that
#               name, the link runs, and v1's mirror works both ways; then
#               it disconnects
#   reconnect   a self-service org (hooli) with two admins. The rig's issuer
#               gets sponsor_max_idle 90s (a helm upgrade of the statefs
#               chart with a copy of the rig's directory values; the rig
#               itself is not changed). The first admin, who sponsors
#               slack-gateway, stops signing in: the directory answers 403
#               sponsor_inactive, the org is paused (state paused, reason
#               sponsor_inactive, sponsor named) and mirroring stops; when
#               that admin signs in again the org is connected again and the
#               held report arrives. The step then shows what the directory
#               answers to a SECOND admin who tries to take the seat over
#               (403: not possible in this directory version; see the PR).
#               Reconnect itself runs on org B (operator-made, no sponsor
#               rule): a new enrollment, a new sealed identity, the same
#               tokens and link, the old key revoked, mirroring both ways
#   mirror      v1's mirroring for each org: a post.report in the
#               conversation shows in that org's Slack channel under its
#               author's name, and a Slack message comes back as a
#               post.comment from slack:<name>; nothing crosses to the
#               other org
#   isolation   org A's admin gets 403 on org B (and a member of A on A);
#               401 for no token and a junk token; a workspace joined to
#               another org is refused (team_taken), and so are a bad token
#               and Socket Mode off, and an enrollment URL of another host
#               (bad_request); CORS allows home only; the secrets in
#               Postgres are sealed and no log holds a token
#   socket      org B has its own Slack app, so /statefs, its form and a
#               click on Approve go on its Socket Mode connection: connect,
#               ask and approve work there, and the statefs Slack app cannot
#               ask in that workspace
#   revoke      the bot token of org A is revoked: A's bridge stops and A is
#               marked disconnected, and B goes on mirroring
#   disconnect  org A disconnects: its rows are gone from Postgres (and B's
#               are not), and its bridge stops
#   uninstall   Slack sends app_uninstalled for org B: B is marked
#               disconnected
#   oauth       Add to Slack (docs/SPEC-0003-add-to-slack.md): a NEW
#               self-service org (oauthco, workspace oauthco) installs the
#               statefs Slack app: its admin makes the member and the
#               enrollment as for connect, POST /v1/slack/install, opens the
#               authorize_url (the fake Slack's Allow page), the fake Slack
#               sends the browser to /slack/oauth/callback through the
#               ingress, and the gateway sends it home with a finish handle
#               and asks Slack nothing; the admin's POST
#               /v1/slack/install/finish changes the code and connects.
#               The state and the handle are stored as hashes only and work
#               once; a cancelled install ends in result=cancelled; the org
#               holds a bot token and no app-level token; a link that names a
#               conversation_id of another name is refused (400
#               conversation_mismatch); a link by id to a channel that the bot
#               is not in runs (the worker joins the channel)
#   oauth-guard an admin of ANOTHER organization (B) calls the finish with
#               org E's handle: 403 install_not_yours, the fake Slack saw no
#               oauth.v2.access, and the handle is spent (410 for E's admin)
#   events      the org's events come over HTTPS: a message in the fake Slack
#               is signed and posted to /slack/events and becomes a post
#               through the inbox; a forged and a stale signature are refused
#               (401) and add nothing; a replayed event id is not posted twice
#   talk        talk to agents (docs/SPEC-0005-agents-in-slack.md), in that org:
#               two agents post; before anything is set, a reply in the
#               thread of one agent's message and a typed name address
#               nobody. A person of the org who is NOT an admin types
#               /statefs connect and confirms with their own acting token
#               (the real directory lists the members for them); an
#               account of another org is refused; the admin searches the
#               Slack users and selects the person. Then the same reply has
#               to = the full session id of that one agent, a typed name
#               finds the other agent, another Slack user still addresses
#               nobody, and it all stops when the admin removes the
#               connection. A thread that began with an agent's name goes on
#               without it, and /statefs ask opens a form whose question
#               becomes one message in Slack and one addressed post. An
#               agent asks for approval (docs/SPEC-0006-approval-gates.md):
#               its question has two buttons, a click counts only for a
#               person with Approve, and it becomes one answer to that
#               agent with the gateway's writer stamp. The worker reads the
#               members with the gateway's own seat. A post.ask_merge
#               (SPEC-0008) needs Merge, and an unknown ask has no buttons.
#               It names its action (SPEC-0010): an approval can be revoked,
#               and with no action there is only Refuse, with a reason.
#               With PARLEY_BIN set, the true parley asks, and its `approve
#               check` judges the click: yes, no, and no proof. Then the
#               channel gets kind rules (statefs RFC-0035): without the kinds
#               the gateway stores nothing, says so in private and does not
#               try again; with them, the same click and an instruction count
#   oauth-mirror  v1's mirroring for the org that Add to Slack installed, out
#               and in (in is through HTTPS events); then Slack sends
#               app_uninstalled over HTTPS: the org is marked disconnected
#
#   STATEFS_DIR=../statefs test/e2e/gateway.sh                  # every step but down
#   STATEFS_DIR=../statefs test/e2e/gateway.sh connect mirror   # some steps
#   STATEFS_DIR=../statefs test/e2e/gateway.sh down             # delete the cluster
#
# Steps: up dns image fake tenants chart connect selfservice reconnect mirror
# isolation socket revoke disconnect uninstall oauth oauth-guard events talk oauth-mirror (in that
# order), and logs (for a failed run) and down. The scenario steps share the cluster's state: run
# them in order.
#
# The up step takes the shared kind lock /tmp/statefs-e2e.lock (a
# directory, made with mkdir) while it builds statefs, unless
# STATEFS_E2E_LOCK_HELD=1 says the caller already holds it.
#
# SAFETY. This script never reads ~/.kube/config or the KUBECONFIG of the
# shell. Every kubectl and helm call goes through the wrappers below,
# pinned to the rig's own kubeconfig file AND its context by name, and the
# guard refuses any server that is not on 127.0.0.1 (a kind cluster). It
# uses only the fake Slack and made-up tokens, and calls no real service.
set -euo pipefail
cd "$(dirname "$0")/../.."
. test/e2e/home.sh

: "${STATEFS_DIR:?set STATEFS_DIR to a statefs checkout (it brings statefs up on kind)}"
STATEFS_DIR=$(cd "$STATEFS_DIR" && pwd)
NAME="${GW_E2E_NAME:-gw-e2e}"
PORT="${GW_E2E_PORT:-8503}"
case "$NAME" in ""|*[!a-z0-9-]*) echo "GW_E2E_NAME must be lowercase letters, digits and dashes" >&2; exit 1 ;; esac
case "$PORT" in ""|*[!0-9]*) echo "GW_E2E_PORT must be a port number" >&2; exit 1 ;; esac

STATE="$STATEFS_DIR/.statefs/$NAME"
KCFG="$STATE/kubeconfig"
CTX="kind-$NAME"
NS=statefs-slack-gateway  # the chart's namespace
FAKE_NS=slack-e2e         # the fake Slack's
RELEASE=gw
SEALING=statefs-slack-sealing
TAGFILE="$STATE/gw-image-tag"
RUNFILE="$STATE/gw-run"
GW_HOST=slack-gw.statefs.localhost
HOME_ORIGIN="http://home.statefs.localhost:$PORT"
# The conversations of one run carry its id, so a second run on the same
# cluster starts from empty conversations (the image step makes the id).
names() {
  RUN=$(cat "$RUNFILE" 2>/dev/null || echo 0)
  A_SUP=e2e-support-$RUN   # org A: linked to #support
  A_PRIV=e2e-private-$RUN  # org A: linked to a private channel in the mirror step
  A_RND=e2e-random-$RUN    # org A: linked to #random, where the bot is not a member
  B_OPS=e2e-ops-$RUN       # org B: linked to #ops
  C_GEN=e2e-general-$RUN   # org C: linked to #general
  E_GEN=e2e-oauth-$RUN     # org E: linked to #general of its workspace
}
names
# org A is the rig's tenant demo and workspace acme; org B is tenant globex
# and workspace globex.
A=demo;   A_TEAM=acme;   A_BOT=xoxb-acme-1;   A_APP=xapp-acme-1;   A_CH_SUP=C0ACMESUP; A_CH_RND=C0ACMERND; A_CH_PRIV=C0ACMEPRIV; A_CH_HID=C0ACMEHID; A_USER=U07DANA
B=globex; B_TEAM=globex; B_BOT=xoxb-globex-1; B_APP=xapp-globex-1; B_CH_OPS=C0GLXOPS;  B_USER=U07EVE
# org C is the self-service tenant initech (made by an account) and workspace initech.
C=initech; C_TEAM=initech; C_BOT=xoxb-initech-1; C_APP=xapp-initech-1; C_CH_GEN=C0INITGEN; C_USER=U07MILT
# org E is the self-service tenant oauthco (made by an account), which installs the
# statefs Slack app with Add to Slack (workspace oauthco; no app-level token).
E=oauthco; E_TEAM=oauthco; E_CH_GEN=C0OAUTHGEN; E_USER=U07OSCAR
FAKE_PORT=18510           # local ports of the port-forwards
WORKER_PORT=18511
PY="$STATE/venv/bin/python"

say() { printf '\n== %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
kubectl() { command kubectl --kubeconfig "$KCFG" --context "$CTX" "$@"; }
helm() { command helm --kubeconfig "$KCFG" --kube-context "$CTX" "$@"; }
gwadmin() { "$PY" -I test/e2e/gateway_admin.py "$STATE" "$PORT" "$@"; }

# guard: the kubeconfig is the rig's, its context is kind-<name>, and its
# server is local. Runs before any step that talks to the cluster.
guard() {
  [ -f "$KCFG" ] || fail "no kubeconfig at $KCFG; run the up step first"
  local server
  server=$(command kubectl --kubeconfig "$KCFG" config view -o jsonpath="{.clusters[?(@.name==\"$CTX\")].cluster.server}")
  case "$server" in https://127.0.0.1:*) ;; *) fail "context $CTX in $KCFG points at '$server', not a local kind cluster" ;; esac
}

# wait_until <seconds> <what> <command...>
wait_until() {
  local limit=$1 what=$2; shift 2
  for _ in $(seq "$limit"); do "$@" >/dev/null 2>&1 && return 0; sleep 1; done
  fail "gave up after ${limit}s waiting for $what"
}

# ---- JSON helpers (as run.sh) -------------------------------------------------
JQDEFS='def c: (.content | if type == "string" then (fromjson? // {}) else (. // {}) end);
def tg: (.tags | if type == "string" then split(",") else (. // []) end);'

# rows <tenant> <conversation>: every row as a JSON array.
rows() { gwadmin rows "$1" "$2" | jq -s . ; }
rows_q() { rows "$1" "$2" | jq -r "$JQDEFS $3"; }
rows_ok() { [ "$(rows_q "$1" "$2" "$3")" = true ]; }

# bridge <tenant>: the name of that organization's slack-gateway: the name
# the directory answered when home_connect added it (kept in
# $STATE/gw/<tenant>.bridge). A statefs username is global, so each
# organization's member has a name of its own: slack-gateway-<tenant>, or,
# in a self-service organization, <tenant>.slack-gateway-<tenant>.
bridge() { cat "$STATE/gw/$1.bridge" 2>/dev/null || echo "slack-gateway-$1"; }

ms() { echo $(( $(date +%s) * 1000 )); }
RUNID=$(date +%H%M%S)
eid() { printf '01J6E2E%s%013d' "${RUNID:0:6}" "$1" | cut -c1-26; }
# post_row <tenant> <conversation> <event id> <kind> <text>
post_row() {
  gwadmin post "$1" "$2" "{\"event_id\":\"$3\",\"seq\":1,\"ts_ms\":$(ms),\"source\":\"claude-code\",\"kind\":\"$4\",\"role\":\"assistant\",\"identity\":\"alice\",\"participant\":\"reporter\",\"content\":{\"text\":\"$5\"}}"
}

# ---- parley: the true program, as an agent runs it ----------------------------------
# parley <args>: PARLEY_BIN as the agent session PARLEY_SESSION, with a home of
# its own and nothing from this shell. It dials *.statefs.localhost at 127.0.0.1.
PARLEY_SESSION=44444444-dddd-4ddd-8ddd-000000000004
parley() {
  env -i PATH="$PATH" HOME="$STATE/gw/parley-$RUN" CLAUDE_CODE_SESSION_ID="$PARLEY_SESSION" "$PARLEY_BIN" "$@"
}
# parley_check <exit> <words> <what> <question> [--needs ...]: `parley approve
# check` ends with that code, its line starts as the code says, and the line has
# these words: a "no proof" for another reason than the one tested is a failure.
parley_check() {
  local want=$1 words=$2 what=$3 line code=0; shift 3
  line=$(parley approve check "$@" --channel "$PARLEY_CHANNEL") || code=$?
  [ "$code" = "$want" ] || fail "$what: parley approve check ended with $code, want $want: $line"
  case "$want,$line" in 0,"approved: "*|1,"refused: "*|1,"revoked: "*|2,"no proof, do not act: "*) ;; *) fail "$what: exit $code with the line: $line" ;; esac
  case "$line" in *"$words"*) ;; *) fail "$what: the line does not say '$words': $line" ;; esac
}
# gate_check <exit> <words> <what> <question> <command>: `parley gate check`, which
# an agent's hook runs before each command, ends with that code for this command
# with this approval, and its reason has these words. The command never runs.
gate_check() {
  local want=$1 words=$2 what=$3 line code=0
  line=$(parley gate check -- "PARLEY_APPROVAL=$4 PARLEY_CHANNEL=$PARLEY_CHANNEL $5") || code=$?
  [ "$code" = "$want" ] || fail "$what: parley gate check ended with $code, want $want: $line"
  [ "$(jq -r .allow <<<"$line")" = "$([ "$want" = 0 ] && echo true || echo false)" ] || fail "$what: exit $code with $line"
  case "$(jq -r .reason <<<"$line")" in *"$words"*) ;; *) fail "$what: the reason does not say '$words': $line" ;; esac
}

# ---- the fake Slack: a port-forward and its control API ---------------------------
PF_PIDS=()
fake_up() { curl -fsS "localhost:$FAKE_PORT/healthz" >/dev/null 2>&1; }
ensure_fake() {
  fake_up && return 0
  guard
  kubectl -n "$FAKE_NS" port-forward svc/fakeslack "$FAKE_PORT:8080" >/dev/null 2>&1 &
  PF_PIDS+=($!)
  wait_until 30 "the fake Slack's port-forward" fake_up
}
cleanup() { local p; for p in "${PF_PIDS[@]:-}"; do [ -z "$p" ] || { kill "$p" 2>/dev/null || true; wait "$p" 2>/dev/null || true; }; done; home_down; }
trap cleanup EXIT
# slack_get <team> <path>, slack_post <team> <path> [body]: the control API of one workspace.
slack_get() { curl -fsS "localhost:$FAKE_PORT/t/$1$2"; }
slack_post() {
  local body=${3:-}
  [ -n "$body" ] || body='{}'
  curl -fsS -X POST -H 'Content-Type: application/json' -d "$body" "localhost:$FAKE_PORT/t/$1$2"
}
slack_ok() { [ "$(slack_get "$1" "$2" | jq -r "$3")" = true ]; }
posted_q() { slack_get "$1" /control/posted | jq -r ".messages | $2"; }

# ---- the directory and the gateway, by curl, as home calls them -----------------------
# dir <token> <method> <path> [json body]: sets DIR_CODE and DIR_BODY.
http_call() {
  local host=$1 tok=$2 method=$3 path=$4 body=${5:-} out
  shift $(( $# < 5 ? $# : 5 ))
  out=$(mktemp)
  local args=(-sS -o "$out" -w '%{http_code}' --resolve "$host:$PORT:127.0.0.1" -X "$method")
  [ -z "$tok" ] || args+=(-H "Authorization: Bearer $tok")
  [ -z "$body" ] || args+=(-H 'Content-Type: application/json' -d "$body")
  HTTP_CODE=$(curl "${args[@]}" "$@" "http://$host:$PORT$path")
  HTTP_BODY=$(cat "$out")
  rm -f "$out"
}
dir() { http_call directory.statefs.localhost "$@"; }
gw() { http_call "$GW_HOST" "$@"; }
tok() { gwadmin token "$1" "$2"; }
# expect <code> <what>: the last call answered code.
expect() { [ "$HTTP_CODE" = "$1" ] || fail "$2: HTTP $HTTP_CODE, want $1: $HTTP_BODY"; }
# expect_code <code> <error code> <what>
expect_err() {
  expect "$1" "$3"
  [ "$(jq -r .code <<<"$HTTP_BODY")" = "$2" ] || fail "$3: error code $(jq -r .code <<<"$HTTP_BODY"), want $2: $HTTP_BODY"
}

# app_secrets: the client secret and the signing secret of the fake Slack app,
# made once for this rig (files, mode 600; never printed). The fake Slack and the
# gateway's Secret statefs-slack-app get the same two values.
app_secrets() {
  mkdir -p "$STATE/gw"
  local f
  for f in slack-client-secret slack-signing-secret; do
    [ -s "$STATE/gw/$f" ] || { (umask 077; printf %s "$(openssl rand -hex 24)" > "$STATE/gw/$f"); }  # no newline: the gateway trims its environment, so the fake must hold the same text
  done
}

# psql <sql>: one value from the gateway's Postgres.
psql() { kubectl -n "$NS" exec "sts/$RELEASE-postgres" -- psql -U gateway -d statefs_slack -tA -c "$1"; }

# ---- the gateway's worker metrics ---------------------------------------------------
worker_metrics() {
  local pf value
  kubectl -n "$NS" port-forward "svc/$RELEASE-worker" "$WORKER_PORT:8080" >/dev/null 2>&1 &
  pf=$!
  for _ in $(seq 20); do curl -fsS "localhost:$WORKER_PORT/healthz" >/dev/null 2>&1 && break; sleep 1; done
  value=$(curl -fsS "localhost:$WORKER_PORT/metrics" 2>/dev/null || true)
  kill "$pf" 2>/dev/null || true; wait "$pf" 2>/dev/null || true
  printf '%s\n' "$value"
}
orgs_running() { worker_metrics | awk '$1 == "statefs_slack_gateway_orgs_running" { print $2 }'; }
orgs_are() { [ "$(orgs_running)" = "$1" ]; }

# ---- up: statefs on kind (the statefs repo's make install) --------------------------------
step_up() {
  say "statefs on kind ($NAME, port $PORT)"
  if [ "${STATEFS_E2E_LOCK_HELD:-}" = 1 ]; then
    make -C "$STATEFS_DIR" install NAME="$NAME" PORT="$PORT"
    return
  fi
  # The lock that every statefs kind rig takes: one make install at a time.
  local lock="${STATEFS_E2E_LOCK:-/tmp/statefs-e2e.lock}"
  until mkdir "$lock" 2>/dev/null; do echo "waiting for $lock"; sleep 10; done
  trap 'rmdir "${STATEFS_E2E_LOCK:-/tmp/statefs-e2e.lock}" 2>/dev/null || true; cleanup' EXIT
  make -C "$STATEFS_DIR" install NAME="$NAME" PORT="$PORT"
  rmdir "$lock"; trap cleanup EXIT
}

# ---- dns: the rig's public names inside the cluster -----------------------------------------
step_dns() {
  guard
  say "in-cluster names for *.statefs.localhost"
  local corefile
  corefile=$(kubectl -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}')
  if ! grep -qF 'statefs\.localhost' <<<"$corefile"; then
    corefile=$(awk '{ print } /^\.:53 \{/ { print "    rewrite name regex (.*)\\.statefs\\.localhost ingress-nginx-controller.ingress-nginx.svc.cluster.local answer auto" }' <<<"$corefile")
    kubectl -n kube-system create configmap coredns --from-literal=Corefile="$corefile" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
    kubectl -n kube-system rollout restart deployment/coredns >/dev/null
    kubectl -n kube-system rollout status deployment/coredns --timeout=120s >/dev/null
  fi
  if [ "$PORT" != 80 ] && ! kubectl -n ingress-nginx get svc ingress-nginx-controller -o jsonpath='{.spec.ports[*].port}' | grep -qw "$PORT"; then
    kubectl -n ingress-nginx patch svc ingress-nginx-controller --type json \
      -p "[{\"op\":\"add\",\"path\":\"/spec/ports/-\",\"value\":{\"name\":\"e2e\",\"port\":$PORT,\"targetPort\":80,\"protocol\":\"TCP\"}}]" >/dev/null
  fi
}

# ---- image: the gateway and the fake Slack from this checkout ------------------------------------
step_image() {
  guard
  local tag="e2e-$(date +%s)"
  say "images statefs-slack:$tag and fakeslack:$tag"
  docker build -q -t "statefs-slack:$tag" . >/dev/null
  docker build -q -t "fakeslack:$tag" -f test/fakeslack/Dockerfile . >/dev/null
  docker image inspect postgres:16-alpine >/dev/null 2>&1 || docker pull -q postgres:16-alpine >/dev/null
  kind load docker-image "statefs-slack:$tag" "fakeslack:$tag" --name "$NAME" >/dev/null
  # postgres:16-alpine comes from Docker Hub as a multi-platform image. On
  # a Docker that keeps images in containerd (GitHub's runners), kind load
  # asks for every platform's layers, which were never pulled, and fails.
  # Preload it where that works; otherwise the node pulls it itself.
  if ! kind load docker-image postgres:16-alpine --name "$NAME" >/dev/null 2>&1; then
    echo "postgres:16-alpine was not preloaded; the kind node pulls it"
  fi
  echo "$tag" > "$TAGFILE"
  date +%H%M%S > "$RUNFILE"
  names
}
tag() { cat "$TAGFILE" 2>/dev/null || fail "no image built yet: run the image step"; }

# ---- fake: the fake Slack with two workspaces, their channels and people -----------------------------
step_fake() {
  guard
  say "fake Slack in $FAKE_NS: workspaces acme, globex, initech, hooli and oauthco"
  app_secrets
  kubectl create namespace "$FAKE_NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl -n "$FAKE_NS" create secret generic fakeslack-app --from-file=client-secret="$STATE/gw/slack-client-secret" --from-file=signing-secret="$STATE/gw/slack-signing-secret" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  sed -e "s#__IMAGE__#fakeslack:$(tag)#" -e "s#__RUN__#$RUN#" -e "s#:8503/#:$PORT/#" test/e2e/fakeslack-hub.yaml | kubectl apply -f - >/dev/null
  kubectl -n "$FAKE_NS" rollout status deployment/fakeslack --timeout=120s >/dev/null
  ensure_fake
  slack_post acme /control/channel "{\"id\":\"$A_CH_SUP\",\"name\":\"support\",\"is_member\":true}" >/dev/null
  slack_post acme /control/channel "{\"id\":\"$A_CH_RND\",\"name\":\"random\",\"is_member\":false}" >/dev/null
  slack_post acme /control/channel "{\"id\":\"$A_CH_PRIV\",\"name\":\"secret\",\"is_private\":true,\"is_member\":true}" >/dev/null
  slack_post acme /control/channel "{\"id\":\"$A_CH_HID\",\"name\":\"hidden\",\"is_private\":true,\"is_member\":false}" >/dev/null
  slack_post acme /control/user "{\"id\":\"$A_USER\",\"name\":\"dana\",\"real_name\":\"Dana Fox\",\"display_name\":\"dana\"}" >/dev/null
  slack_post globex /control/channel "{\"id\":\"$B_CH_OPS\",\"name\":\"ops\",\"is_member\":true}" >/dev/null
  slack_post globex /control/user "{\"id\":\"$B_USER\",\"name\":\"eve\",\"real_name\":\"Eve Lund\",\"display_name\":\"eve\"}" >/dev/null
  slack_post initech /control/channel "{\"id\":\"$C_CH_GEN\",\"name\":\"general\",\"is_member\":true}" >/dev/null
  slack_post initech /control/user "{\"id\":\"$C_USER\",\"name\":\"milton\",\"real_name\":\"Milton Waddams\",\"display_name\":\"milton\"}" >/dev/null
  # oauthco: the bot is NOT in #general: the worker joins it when a link is added (Add to Slack has channels:join)
  slack_post oauthco /control/channel "{\"id\":\"$E_CH_GEN\",\"name\":\"general\",\"is_member\":false}" >/dev/null
  slack_post oauthco /control/user "{\"id\":\"$E_USER\",\"name\":\"oscar\",\"real_name\":\"Oscar Martinez\",\"display_name\":\"oscar\"}" >/dev/null
  echo "acme: #support, #random (the bot is not in it), a private channel; globex: #ops; initech: #general; oauthco: #general (the bot is not in it)"
}

# ---- tenants: the second organization, and a member of the first ---------------------------------------
step_tenants() {
  guard
  say "organizations: $A (the rig's tenant) and $B (a second tenant, made with the operator token)"
  # The rig's tenant demo has its admin from the rig's own up script; give
  # this script its password file.
  mkdir -p "$STATE/gw"
  if [ ! -f "$STATE/gw/$A.admin.pw" ]; then
    grep '^ADMIN_PASSWORD=' "$STATE/secrets.env" | cut -d= -f2- > "$STATE/gw/$A.admin.pw"
    chmod 600 "$STATE/gw/$A.admin.pw"
  fi
  gwadmin tenant "$B" "Globex"
  gwadmin person "$A" sam
  for t in "$A" "$B"; do
    local claims
    claims=$(gwadmin claims "$t" admin)
    [ "$(jq -r .is_admin <<<"$claims")" = true ] || fail "the acting token of $t's admin is not an admin's: $claims"
    jq -e '.caps | index("manage")' <<<"$claims" >/dev/null || fail "the acting token of $t's admin has no manage cap: $claims"
    echo "$t: admin acting token: tenant $(jq -r .tenant <<<"$claims"), is_admin true, caps $(jq -c .caps <<<"$claims")"
  done
  [ "$(gwadmin claims "$A" sam | jq -r .is_admin)" != true ] || fail "sam is an admin"
}

# ---- chart: the gateway, installed with its chart -----------------------------------------------------------
step_chart() {
  guard
  say "chart: the gateway (API x2, worker, Postgres, ingress)"
  kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  # The sealing key: made here, at random, and never written to a file of
  # the repository. The chart reads the Secret by name.
  if ! kubectl -n "$NS" get secret "$SEALING" >/dev/null 2>&1; then
    kubectl -n "$NS" create secret generic "$SEALING" --from-literal=keyId=k1 --from-literal=keys="k1=$(openssl rand -base64 32)" >/dev/null
  fi
  # The statefs Slack app's two secrets (the fake's): the chart reads this Secret by name.
  app_secrets
  kubectl -n "$NS" create secret generic statefs-slack-app --from-file=client-secret="$STATE/gw/slack-client-secret" --from-file=signing-secret="$STATE/gw/slack-signing-secret" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  sed "s#localhost:8503#localhost:$PORT#" test/e2e/values-gateway-kind.yaml > "$STATE/gw/values.yaml"
  helm upgrade --install "$RELEASE" deploy/gateway-chart -n "$NS" --wait --timeout 6m \
    --set statefs.directory="http://directory.statefs.localhost:$PORT" \
    --set image.repository=statefs-slack --set image.tag="$(tag)" --set image.pullPolicy=Never \
    -f "$STATE/gw/values.yaml"
  kubectl -n "$NS" rollout status "deployment/$RELEASE-api" --timeout=120s >/dev/null
  kubectl -n "$NS" rollout status "deployment/$RELEASE-worker" --timeout=120s >/dev/null
  [ "$(kubectl -n "$NS" get pods -l app.kubernetes.io/component=api --field-selector=status.phase=Running -o name | wc -l | tr -d ' ')" = 2 ] || fail "the API does not run in 2 replicas"
  api_up() { gw "" GET /readyz; [ "$HTTP_CODE" = 200 ]; }
  wait_until 90 "the gateway behind the ingress at $GW_HOST:$PORT" api_up
  echo "gateway ready: API x2 behind http://$GW_HOST:$PORT, worker x1, Postgres"
  gw "" GET /v1/plugin
  expect 200 "GET /v1/plugin"
  [ "$(jq -r '[.advanced.settings[].name] | join(",")' <<<"$HTTP_BODY")" = "bot_token,app_token" ] || fail "the plugin description: $HTTP_BODY"
  [ "$(jq -c '.install' <<<"$HTTP_BODY")" = '{"label":"Add to Slack","method":"POST","path":"/v1/slack/install","body":["enroll_url","username"],"redirect":"authorize_url","help":"Slack asks you to allow statefs in your workspace. Then you come back here.","finish":{"method":"POST","path":"/v1/slack/install/finish","param":"finish"}}' ] || fail "the install action: $HTTP_BODY"
  [ "$(jq -c '[.link_actions.add.body[].name]' <<<"$HTTP_BODY")" = '["conversation","conversation_id","channel"]' ] || fail "the link body: $HTTP_BODY"
  echo "PASS chart: GET /v1/plugin describes the plugin (install: Add to Slack; advanced settings bot_token, app_token)"
}

# ---- connect ----------------------------------------------------------------------------------------------------
# home_connect <tenant> <bot token> <app token>: what home does on Connect,
# with the admin's acting token (the plugin description's member): find the
# plugin's member among the organization's members, or add
# slack-gateway-<tenant> with create_only (stop on identity_exists); mint the
# enrollment URL for the name the directory answered; send it, with that
# username, to POST /v1/slack/connect.
home_connect() {
  local t=$1 bot=$2 app=$3 token url user
  token=$(tok "$t" admin)
  dir "$token" GET /api/v1/tenant/members
  expect 200 "listing the members of $t"
  user=$(jq -r --arg a "slack-gateway-$t" --arg b "$t.slack-gateway-$t" \
    '[.members[] | select((.username == $a or .username == $b) and .kind == "service" and .retired_at == null)][0].username // ""' <<<"$HTTP_BODY")
  if [ -z "$user" ]; then
    dir "$token" POST /api/v1/tenant/members "{\"username\":\"slack-gateway-$t\",\"kind\":\"service\",\"create_only\":true}"
    case "$HTTP_CODE" in
      200|201) ;;
      409) fail "the name slack-gateway-$t is already used by another identity; remove it or ask an operator: $HTTP_BODY" ;;
      *) fail "adding slack-gateway to $t: HTTP $HTTP_CODE $HTTP_BODY" ;;
    esac
    user=$(jq -r .username <<<"$HTTP_BODY")
  fi
  echo "$user" > "$STATE/gw/$t.bridge"
  dir "$token" POST /api/v1/tenant/enroll-tokens "{\"username\":\"$user\",\"caps\":[\"read\",\"write\"]}"
  expect 200 "minting $user's enrollment in $t"
  url=$(jq -r .enroll_url <<<"$HTTP_BODY")
  [ -n "$url" ] && [ "$url" != null ] || fail "no enroll_url in $HTTP_BODY"
  gw "$token" POST /v1/slack/connect "$(jq -n --arg b "$bot" --arg a "$app" --arg u "$url" --arg n "$user" '{bot_token:$b,app_token:$a,enroll_url:$u,username:$n}')"
}

# home_link <tenant> <conversation> <channel>: grant slack-gateway write, then add the link.
home_link() {
  local t=$1 conv=$2 ch=$3 token
  gwadmin conversation "$t" "$conv" >/dev/null
  gwadmin grant "$t" "$conv" "$(bridge "$t")" >/dev/null
  token=$(tok "$t" admin)
  gw "$token" POST /v1/slack/links "$(jq -n --arg c "$conv" --arg ch "$ch" '{conversation:$c,channel:$ch}')"
}

step_connect() {
  guard
  ensure_fake
  say "connect: org $A (acme) and org $B (globex), through the gateway API with each admin's acting token"
  # A second run on the same cluster starts from nothing: disconnect (which
  # deletes the rows, links included) whatever an earlier run left.
  local t
  for t in "$A" "$B"; do gw "$(tok "$t" admin)" DELETE /v1/slack; expect 204 "disconnect $t before the run"; done
  home_connect "$A" "$A_BOT" "$A_APP"
  expect 200 "connect $A"
  [ "$(jq -r '[.connected, .team_name, .bot] | join(",")' <<<"$HTTP_BODY")" = "true,acme workspace,U0BOT" ] || fail "connect $A answered $HTTP_BODY"
  home_connect "$B" "$B_BOT" "$B_APP"
  expect 200 "connect $B"
  [ "$(jq -r .team_name <<<"$HTTP_BODY")" = "globex workspace" ] || fail "connect $B answered $HTTP_BODY"
  echo "PASS connect: both organizations connected: acme workspace and globex workspace"

  local ta tb
  ta=$(tok "$A" admin); tb=$(tok "$B" admin)
  gw "$ta" GET /v1/slack/channels; expect 200 "channels of $A"
  [ "$(jq -r '[.[] | select(.id == "'"$A_CH_SUP"'" and .member)] | length' <<<"$HTTP_BODY")" = 1 ] || fail "#support is not listed with the bot in it: $HTTP_BODY"
  [ "$(jq -r '[.[] | select(.id == "'"$A_CH_RND"'" or .id == "'"$A_CH_HID"'")] | length' <<<"$HTTP_BODY")" = 0 ] || fail "a channel that the bot is not in is listed: $HTTP_BODY"
  [ "$(jq -r '[.[] | select(.id == "'"$A_CH_PRIV"'" and .private)] | length' <<<"$HTTP_BODY")" = 1 ] || fail "the private channel that the bot is in is not listed: $HTTP_BODY"
  [ "$(jq -r '[.[] | select(.id == "'"$B_CH_OPS"'")] | length' <<<"$HTTP_BODY")" = 0 ] || fail "org B's channel is listed for org A: $HTTP_BODY"
  gw "$tb" GET /v1/slack/channels; expect 200 "channels of $B"
  [ "$(jq -r '[.[].id] | join(",")' <<<"$HTTP_BODY")" = "$B_CH_OPS" ] || fail "org B's channels: $HTTP_BODY"
  echo "PASS channels: each org lists the channels of its own workspace that the bot is in, a private one too, and no others"

  home_link "$A" "$A_SUP" "$A_CH_SUP"
  expect 200 "link $A_SUP"
  [ "$(jq -r .state <<<"$HTTP_BODY")" = running ] || fail "the link to #support does not run: $HTTP_BODY"
  home_link "$A" "$A_RND" "$A_CH_RND"
  expect 200 "link $A_RND"
  [ "$(jq -r '[.state, .reason] | join(",")' <<<"$HTTP_BODY")" = "refused,not_member" ] || fail "the link to #random (the bot is not in it) is not refused as not_member: $HTTP_BODY"
  home_link "$B" "$B_OPS" "$B_CH_OPS"
  expect 200 "link $B_OPS"
  [ "$(jq -r .state <<<"$HTTP_BODY")" = running ] || fail "the link to #ops does not run: $HTTP_BODY"
  gw "$ta" GET /v1/slack; expect 200 "state of $A"
  [ "$(jq -r '[.links[] | .state] | sort | join(",")' <<<"$HTTP_BODY")" = "refused,running" ] || fail "the links of $A: $HTTP_BODY"
  echo "PASS links: $A: #support runs and #random is refused (not_member); $B: #ops runs"
  wait_until 60 "two bridges" orgs_are 2
  echo "PASS worker: 2 organizations run (statefs_slack_gateway_orgs_running 2)"
}

# ---- selfservice ----------------------------------------------------------------------------------------------
step_selfservice() {
  guard
  ensure_fake
  say "selfservice: org $C, made by an account through the mock identity provider, as statefs.io makes every organization"
  gwadmin account "$C" "Initech"
  local claims tc
  claims=$(gwadmin claims "$C" admin)
  [ "$(jq -r '[.tenant, .is_admin] | join(",")' <<<"$claims")" = "$C,true" ] || fail "the account's acting token in $C: $claims"
  jq -e '.caps | index("manage")' <<<"$claims" >/dev/null || fail "the account's acting token in $C has no manage cap: $claims"
  echo "$C: an account session (sub $(jq -r .sub <<<"$claims")) is the admin: is_admin true, caps $(jq -c .caps <<<"$claims")"
  tc=$(tok "$C" admin)
  gw "$tc" DELETE /v1/slack; expect 204 "disconnect $C before the run"
  home_connect "$C" "$C_BOT" "$C_APP"
  expect 200 "connect the self-service org $C"
  [ "$(bridge "$C")" = "$C.slack-gateway-$C" ] || fail "the directory named $C's member '$(bridge "$C")', want $C.slack-gateway-$C (the self-service naming rule)"
  [ "$(jq -r '[.connected, .team_name] | join(",")' <<<"$HTTP_BODY")" = "true,initech workspace" ] || fail "connect $C answered $HTTP_BODY"
  echo "PASS selfservice connect: the directory named the member $(bridge "$C"); the gateway took that name and $C is connected to initech workspace"
  home_link "$C" "$C_GEN" "$C_CH_GEN"
  expect 200 "link $C_GEN"
  [ "$(jq -r .state <<<"$HTTP_BODY")" = running ] || fail "the link to #general of $C does not run (the bridge cannot sign in as $(bridge "$C")?): $HTTP_BODY"
  echo "PASS selfservice link: #general runs: the worker signs in as $(bridge "$C") with the identity file the gateway wrote for that name"
  wait_until 60 "three bridges" orgs_are 3
  mirror_org "$C" initech "$C_GEN" "$C_CH_GEN" "$C_USER" milton 4
  gw "$(tok "$C" admin)" DELETE /v1/slack; expect 204 "disconnect $C"
  wait_until 60 "two bridges again" orgs_are 2
  echo "PASS selfservice: the self-service org connected, linked and mirrored both ways, and disconnected (2 organizations run again)"
}

# ---- reconnect ---------------------------------------------------------------------------------------------------
# rig_sponsor_idle <duration>: sponsor_max_idle on the rig's issuer. The rig's
# own values file is copied with one line more and the statefs chart is
# upgraded with the copy (the same release, the same other values files, as
# deploy/kind/up.sh passes them); the directory restarts.
rig_sponsor_idle() {
  local idle=$1 vf="$STATE/values-directory-sponsor.yaml"
  if helm get values statefs -a 2>/dev/null | grep -q "sponsor_max_idle: $idle"; then return 0; fi
  awk -v idle="$idle" '{ print } /allow_insecure_http: true/ { match($0, /^ */); printf "%*ssponsor_max_idle: %s\n", RLENGTH, "", idle }' "$STATE/values-directory.yaml" > "$vf"
  grep -q "sponsor_max_idle: $idle" "$vf" || fail "could not add sponsor_max_idle to the rig's directory values"
  (cd "$STATEFS_DIR" && helm upgrade statefs deploy/charts/statefs -f deploy/charts/statefs/values-kind.yaml \
    -f "$STATE/values-port.yaml" -f "$vf" -f "$STATE/values-idp.yaml" --wait --timeout 10m >/dev/null)
  kubectl rollout restart deployment/directory >/dev/null
  kubectl rollout status deployment/directory --timeout=240s >/dev/null
  dir_up() { dir "" GET /api/v1/version; [ "$HTTP_CODE" = 200 ]; }
  wait_until 90 "the directory after the restart" dir_up
  # The upgrade also rolls the mock identity provider, and the directory's /version answers
  # before a sign-in works: a code exchange then timed out (run 49046764629). Wait for the
  # provider's rollout, and then for one full sign-in (a throwaway sign-up at the provider and
  # its code redeemed at the directory).
  local d
  for d in $(kubectl get deployments -o name | grep -i idp || true); do
    kubectl rollout status "$d" --timeout=240s >/dev/null
  done
  signin_works() { gwadmin idp_ready; }
  wait_until 180 "a full sign-in (the mock provider's code redeemed at the directory)" signin_works
}

step_reconnect() {
  guard
  ensure_fake
  say "reconnect: a sponsor who stops signing in pauses the org; a second admin takes it over"
  # A second run of this step on the same cluster starts from a conversation of its own.
  local RUN="$RUN-$(date +%H%M%S)"
  local D=hooli D_BOT=xoxb-hooli-1 D_APP=xapp-hooli-1 D_CH=C0HOOLIGEN D_USER=U07GAVIN D_CONV="e2e-hooli-$RUN" idle=90s
  rig_sponsor_idle "$idle"
  echo "the rig's issuer has sponsor_max_idle $idle (set by this step: a helm upgrade with a copy of the rig's directory values)"
  slack_post hooli /control/channel "{\"id\":\"$D_CH\",\"name\":\"general\",\"is_member\":true}" >/dev/null
  slack_post hooli /control/user "{\"id\":\"$D_USER\",\"name\":\"gavin\",\"real_name\":\"Gavin Belson\",\"display_name\":\"gavin\"}" >/dev/null
  gwadmin account "$D" "Hooli"
  gwadmin second_admin "$D"
  gw "$(tok "$D" admin)" DELETE /v1/slack; expect 204 "disconnect $D before the run"
  home_connect "$D" "$D_BOT" "$D_APP"
  expect 200 "connect $D"
  home_link "$D" "$D_CONV" "$D_CH"
  expect 200 "link $D_CONV"
  [ "$(jq -r .state <<<"$HTTP_BODY")" = running ] || fail "the link of $D does not run: $HTTP_BODY"
  mirror_org "$D" hooli "$D_CONV" "$D_CH" "$D_USER" gavin 21
  echo "PASS reconnect setup: $D (self-service, member $(bridge "$D")) is connected and mirrors; the first admin sponsors the member"

  # From here on, the first admin never signs in again. The second admin does.
  local t2 user
  t2=$(tok "$D" admin2)
  d_paused() { gw "$(tok "$D" admin2)" GET /v1/slack; [ "$(jq -r '[.state, .reason] | join(",")' <<<"$HTTP_BODY")" = "paused,sponsor_inactive" ]; }
  wait_until 300 "org $D to be paused (the sponsor_inactive of the directory)" d_paused
  [ "$(jq -r .connected <<<"$HTTP_BODY")" = true ] || fail "a paused org is not connected: $HTTP_BODY"
  [ -n "$(jq -r '.sponsor // empty' <<<"$HTTP_BODY")" ] || fail "no sponsor in the state of a paused org: $HTTP_BODY"
  [ "$(jq '.links | length' <<<"$HTTP_BODY")" = 1 ] || fail "the paused org lost its link: $HTTP_BODY"
  echo "PASS paused: the directory answered 403 sponsor_inactive to the bridge; GET /v1/slack: $(jq -c '{connected, state, reason, sponsor}' <<<"$HTTP_BODY")"
  # The first admin must not sign in now (a sign-in ends the pause): the post is made as the second admin.
  GW_ADMIN=2 post_row "$D" "$D_CONV" "$(eid 22)" post.report "held while paused $RUN"
  sleep 20
  [ "$(posted_q hooli '[.[] | select(.blocks[1].text == "held while paused '"$RUN"'")] | length')" = 0 ] || fail "a paused org mirrored a report"
  echo "PASS paused: a report posted while the org is paused is not in Slack"

  # Way out 1: the sponsor signs in again. Nothing else is needed: the worker
  # asks again every --paused-retry and the org is connected again.
  tok "$D" admin >/dev/null
  d_back() { gw "$t2" GET /v1/slack; [ "$(jq -r '[.state, (.links[0].state)] | join(",")' <<<"$HTTP_BODY")" = "connected,running" ]; }
  wait_until 120 "org $D to be connected again after its sponsor signed in" d_back
  [ "$(jq -r '.reason // ""' <<<"$HTTP_BODY")" = "" ] || fail "the reason stayed: $HTTP_BODY"
  has_held() { slack_ok hooli /control/posted '[.messages[] | select(.blocks[1].text == "held while paused '"$RUN"'")] | length == 1'; }
  wait_until 90 "the held report in Slack" has_held
  RUN="$RUN-again" mirror_org "$D" hooli "$D_CONV" "$D_CH" "$D_USER" gavin 23
  echo "PASS recovery: the sponsor signed in; the org went back to connected by itself, the held report arrived, and mirroring works both ways"

  # Way out 2 is Reconnect by another admin. In a self-service organization the
  # directory (this version) does not let a second admin mint an enrollment for
  # a seat that the first admin sponsors, and the seat cannot be removed (it
  # owns the journal), so the second admin cannot take over. The step shows the
  # directory's answer; it is the limit named in the PR.
  user=$(bridge "$D")
  dir "$t2" POST /api/v1/tenant/enroll-tokens "{\"username\":\"$user\",\"caps\":[\"read\",\"write\"]}"
  expect_err 403 identity_provider_session "a second admin mints an enrollment for a seat that the first admin sponsors"
  echo "LIMIT reconnect (self-service): the directory answers $(jq -c . <<<"$HTTP_BODY") to the second admin"
  dir "$t2" DELETE "/api/v1/tenant/members/$user"
  echo "LIMIT reconnect (self-service): removing the seat to make it again answers HTTP $HTTP_CODE $(jq -c '[.code, .error]' <<<"$HTTP_BODY")"
  gw "$t2" DELETE /v1/slack; expect 204 "disconnect $D"

  # Reconnect itself, on the real stack: org B (globex) has no sponsor rule (an
  # operator-made organization), so its admin mints a new enrollment of the
  # member as home does. The gateway enrolls a new key, replaces the identity,
  # keeps the tokens and the link, revokes the old key, and the worker
  # restarts that org at once.
  local tb keys_before keys_after
  tb=$(tok "$B" admin)
  user=$(bridge "$B")
  dir "$tb" GET "/api/v1/tenant/authenticators?username=$user"
  expect 200 "list the keys of $user"
  keys_before=$(jq '[.authenticators[] | select(.kind == "public_key")] | length' <<<"$HTTP_BODY")
  gw "$tb" GET /v1/slack; expect 200 "state of $B"
  [ "$(jq -r .state <<<"$HTTP_BODY")" = connected ] || fail "org $B is not connected: $HTTP_BODY"
  local id_before
  id_before=$(psql "SELECT md5(identity) FROM orgs WHERE tenant_slug = '$B'")
  dir "$tb" POST /api/v1/tenant/enroll-tokens "{\"username\":\"$user\",\"caps\":[\"read\",\"write\"]}"
  expect 200 "mint a new enrollment of $user"
  gw "$tb" POST /v1/slack/reconnect "$(jq -n --arg u "$(jq -r .enroll_url <<<"$HTTP_BODY")" --arg n "$user" '{enroll_url:$u,username:$n}')"
  expect 200 "reconnect $B"
  [ "$(jq -r '[.connected, .state, .old_key_revoked] | join(",")' <<<"$HTTP_BODY")" = "true,connected,true" ] || fail "reconnect answered $HTTP_BODY"
  [ "$(psql "SELECT md5(identity) FROM orgs WHERE tenant_slug = '$B'")" != "$id_before" ] || fail "the sealed identity did not change"
  dir "$tb" GET "/api/v1/tenant/authenticators?username=$user"
  keys_after=$(jq '[.authenticators[] | select(.kind == "public_key")] | length' <<<"$HTTP_BODY")
  [ "$keys_after" = "$keys_before" ] || fail "keys of $user: $keys_before before, $keys_after after (the old one must be revoked, one new one made)"
  gw "$tb" GET /v1/slack; expect 200 "state of $B after"
  [ "$(jq -r '[.state, (.links | length), .links[0].state] | join(",")' <<<"$HTTP_BODY")" = "connected,1,running" ] || fail "state of $B after reconnect: $HTTP_BODY"
  # Its own text: the mirror step posts in the same channel and looks for one message.
  RUN="reconnect-$RUN" mirror_org "$B" globex "$B_OPS" "$B_CH_OPS" "$B_USER" eve 24
  echo "PASS reconnect: org $B reconnected with a new enrollment: new sealed identity, same tokens and link, old key revoked ($keys_before key before, $keys_after after), the bridge restarted and mirrors both ways"
}

# ---- mirror -----------------------------------------------------------------------------------------------------
# mirror_org <tenant> <team> <conversation> <channel> <slack user> <name>
mirror_org() {
  local t=$1 team=$2 conv=$3 ch=$4 user=$5 handle=$6 n=$7 text="report of $2 $RUN"
  post_row "$t" "$conv" "$(eid "$n")" post.report "$text"
  has_report() { slack_ok "$team" /control/posted '[.messages[] | select(.channel == "'"$ch"'" and .username == "reporter (alice)" and .blocks[0].elements[0].text == "report" and (.blocks[1].text | test("'"$text"'")))] | length == 1'; }
  wait_until 90 "the report in $team's Slack" has_report
  local said
  said=$(slack_post "$team" /control/say "{\"channel\":\"$ch\",\"user\":\"$user\",\"text\":\"question from $team $RUN\"}")
  # An org that Add to Slack installed has no Socket Mode: the fake Slack signs the event and posts it over HTTPS.
  if [ -n "${VIA_HTTP:-}" ]; then
    [ "$(jq -r .status <<<"$(deliver_event "$team" "$ch" "$(jq -r .message.ts <<<"$said")" "EvMirror$RUN" valid)")" = 200 ] || fail "the fake Slack's event was not taken"
  fi
  has_row() { rows_ok "$t" "$conv" '[.[] | select((c|.text) == "question from '"$team $RUN"'")] | length == 1'; }
  wait_until 90 "the Slack message as a post in $t" has_row
  local ok
  ok=$(rows_q "$t" "$conv" '[.[] | select((c|.text) == "question from '"$team $RUN"'")][0] |
    (.kind == "post.comment" and .participant == "slack:'"$handle"'" and .identity == "slack:'"$user"'"
     and (tg | index("bridge") != null and index("slack") != null and index("external") != null)
     and ((.to // "") == "") and ((.cc // []) | length == 0) and ((.reply_to // "") == "") and ((.thread // "") == "")
     and ._by == "'"$(bridge "$t")"'" and .source == "statefs-slack")')
  [ "$ok" = true ] || fail "the post of $team's Slack message is wrong: $(rows_q "$t" "$conv" '[.[] | select((c|.text) == "question from '"$team $RUN"'")][0]')"
  echo "PASS mirror $t: the report is in $team's #$ch under reporter (alice) with the label report; the Slack message is a post.comment from slack:$handle (identity slack:$user), three tags, no address, written by slack-gateway-<tenant>"
}

step_mirror() {
  guard
  ensure_fake
  say "mirror: v1's out and in for each organization"
  mirror_org "$A" acme "$A_SUP" "$A_CH_SUP" "$A_USER" dana 1
  mirror_org "$B" globex "$B_OPS" "$B_CH_OPS" "$B_USER" eve 2
  # a private channel that the bot is in: the same, both ways
  local ta
  ta=$(tok "$A" admin)
  home_link "$A" "$A_PRIV" "$A_CH_PRIV"
  expect 200 "link a private channel"
  [ "$(jq -r .state <<<"$HTTP_BODY")" = running ] || fail "the link to the private channel does not run: $HTTP_BODY"
  mirror_org "$A" acme "$A_PRIV" "$A_CH_PRIV" "$A_USER" dana 5
  gw "$ta" DELETE "/v1/slack/links/$A_PRIV"; expect 204 "remove the link of the private channel"
  echo "PASS mirror private: the link to a private channel runs, and carries messages both ways"
  # nothing crosses
  [ "$(posted_q acme '[.[] | select(.blocks[1].text | test("report of globex"))] | length')" = 0 ] || fail "org B's report is in org A's Slack"
  [ "$(posted_q globex '[.[] | select(.blocks[1].text | test("report of acme"))] | length')" = 0 ] || fail "org A's report is in org B's Slack"
  [ "$(rows_q "$A" "$A_SUP" '[.[] | select((c|.text) | test("globex"))] | length')" = 0 ] || fail "org B's message is in org A's conversation"
  [ "$(rows_q "$B" "$B_OPS" '[.[] | select((c|.text) | test("acme"))] | length')" = 0 ] || fail "org A's message is in org B's conversation"
  # a post in the conversation that is linked to the channel the bot is not in stays out
  post_row "$A" "$A_RND" "$(eid 3)" post.report "must not appear: the bot is not in #random"
  sleep 5
  [ "$(slack_get acme "/control/messages?channel=$A_CH_RND" | jq '.messages | length')" = 0 ] || fail "something is in #random"
  echo "PASS mirror: nothing crossed between the organizations, and the refused link sent nothing"
}

# ---- isolation ----------------------------------------------------------------------------------------------------
step_isolation() {
  guard
  ensure_fake
  say "isolation: who may do what"
  local ta tb sam
  ta=$(tok "$A" admin); tb=$(tok "$B" admin); sam=$(tok "$A" sam)
  # org A's admin on org B
  for p in /v1/slack /v1/slack/channels; do
    gw "$ta" GET "$p?tenant=$B"; expect_err 403 forbidden "A's admin on B ($p)"
  done
  gw "$ta" POST "/v1/slack/links?tenant=$B" '{"conversation":"x","channel":"C1"}'; expect_err 403 forbidden "A's admin adds a link to B"
  gw "$ta" DELETE "/v1/slack?tenant=$B"; expect_err 403 forbidden "A's admin disconnects B"
  gw "$tb" GET /v1/slack; expect 200 "B's state after A's attempts"
  [ "$(jq -r .connected <<<"$HTTP_BODY")" = true ] || fail "org B was touched by A's admin: $HTTP_BODY"
  echo "PASS isolation: org A's admin gets 403 on org B (state, channels, links, disconnect), and org B is untouched"
  # a member who is not an admin
  gw "$sam" GET /v1/slack; expect_err 403 forbidden "a member reads the state"
  gw "$sam" POST /v1/slack/connect '{"bot_token":"xoxb-acme-1","app_token":"xapp-acme-1","enroll_url":"http://x/enroll#y"}'; expect_err 403 forbidden "a member connects"
  gw "" GET /v1/slack; expect_err 401 unauthorized "no token"
  gw "junk" GET /v1/slack; expect_err 401 unauthorized "a junk token"
  gw "a.b.c" GET /v1/slack; expect_err 401 unauthorized "a token that is no JWT of the directory's"
  echo "PASS auth: a member gets 403, no token and a junk token get 401"
  # a link may only name a channel of the org's own workspace
  gw "$ta" POST /v1/slack/links "{\"conversation\":\"$A_SUP\",\"channel\":\"$B_CH_OPS\"}"; expect_err 400 channel_not_found "A links B's channel"
  gw "$ta" POST /v1/slack/links "{\"conversation\":\"other-$RUN\",\"channel\":\"$A_CH_HID\"}"; expect_err 400 channel_not_found "a private channel without the bot"
  gw "$ta" POST /v1/slack/links "{\"conversation\":\"other-$RUN\",\"channel\":\"$A_CH_SUP\"}"; expect_err 409 channel_taken "a channel in another link"
  echo "PASS links: another workspace's channel and a private channel without the bot are refused (channel_not_found); a used channel is channel_taken"
  # connect refusals
  local url
  dir "$tb" POST /api/v1/tenant/enroll-tokens "{\"username\":\"$(bridge "$B")\",\"caps\":[\"read\",\"write\"]}"; url=$(jq -r .enroll_url <<<"$HTTP_BODY")
  gw "$tb" POST /v1/slack/connect "$(jq -n --arg u "$url" '{bot_token:"xoxb-acme-1",app_token:"xapp-acme-1",enroll_url:$u}')"; expect_err 409 team_taken "B connects with A's workspace"
  # the fake takes a token by its workspace slug (xoxb-<slug>-…): a token of no workspace is refused
  gw "$tb" POST /v1/slack/connect "$(jq -n --arg u "$url" '{bot_token:"xoxb-nobody-1",app_token:"xapp-globex-1",enroll_url:$u}')"; expect_err 400 token_invalid "a token of no workspace"
  gw "$tb" POST /v1/slack/connect "$(jq -n --arg u "$url" '{bot_token:"not-a-token",app_token:"xapp-globex-1",enroll_url:$u}')"; expect_err 400 token_invalid "a token of the wrong shape"
  slack_post globex "/control/socketmode?on=false" >/dev/null
  gw "$tb" POST /v1/slack/connect "$(jq -n --arg u "$url" '{bot_token:"xoxb-globex-1",app_token:"xapp-globex-1",enroll_url:$u}')"; expect_err 400 socket_mode_off "Socket Mode off"
  slack_post globex "/control/socketmode?on=true" >/dev/null
  gw "$tb" POST /v1/slack/connect "$(jq -n --arg u "http://directory.statefs.localhost:$PORT/enroll#en_spent_or_bad" '{bot_token:"xoxb-globex-1",app_token:"xapp-globex-1",enroll_url:$u}')"; expect_err 400 enroll_failed "a bad enrollment URL"
  # an enrollment URL of another host is refused before any request (the gateway enrolls at --directory only)
  gw "$tb" POST /v1/slack/connect '{"bot_token":"xoxb-globex-1","app_token":"xapp-globex-1","enroll_url":"http://fakeslack.slack-e2e.svc.cluster.local:8080/enroll#en_probe"}'; expect_err 400 bad_request "an enrollment URL of another host"
  grep -q "directory" <<<"$(jq -r .error <<<"$HTTP_BODY")" || fail "the refusal of another host does not say why: $HTTP_BODY"
  gw "$tb" GET /v1/slack; expect 200 "B's state"
  [ "$(jq -r '[.connected, .team_name] | join(",")' <<<"$HTTP_BODY")" = "true,globex workspace" ] || fail "a refused connect changed org B: $HTTP_BODY"
  echo "PASS connect refusals: team_taken, token_invalid (twice), socket_mode_off, enroll_failed, bad_request (an enrollment URL of another host); org B is unchanged"
  # CORS
  gw "" OPTIONS /v1/slack/connect "" -H "Origin: $HOME_ORIGIN" -H "Access-Control-Request-Method: POST" -D "$STATE/gw/cors.headers"
  expect 204 "preflight from home"
  grep -qi "^access-control-allow-origin: $HOME_ORIGIN" "$STATE/gw/cors.headers" || fail "no CORS header for home: $(cat "$STATE/gw/cors.headers")"
  gw "" OPTIONS /v1/slack/connect "" -H "Origin: https://evil.example" -H "Access-Control-Request-Method: POST" -D "$STATE/gw/cors.headers"
  expect 403 "preflight from a stranger"
  ! grep -qi "^access-control-allow-origin" "$STATE/gw/cors.headers" || fail "CORS header for a stranger"
  echo "PASS CORS: home's origin is allowed, another origin gets 403 and no header"
  # sealed at rest
  [ "$(psql "SELECT count(*) FROM orgs")" = 2 ] || fail "orgs in Postgres: $(psql "SELECT count(*) FROM orgs")"
  [ "$(psql "SELECT count(*) FROM orgs WHERE encode(bot_token,'escape') ~ 'xoxb' OR encode(app_token,'escape') ~ 'xapp' OR encode(identity,'escape') ~ '(slack-gateway|private)'")" = 0 ] || fail "a plain secret is in Postgres"
  [ "$(psql "SELECT min(length(bot_token)) > 40 AND min(length(identity)) > 100 FROM orgs")" = t ] || fail "the sealed values look too short"
  local pod logs
  logs=""
  for pod in $(kubectl -n "$NS" get pods -l app.kubernetes.io/name=statefs-slack-gateway -o name | grep -v postgres); do
    logs+=$(kubectl -n "$NS" logs "$pod" --tail=5000 2>&1)
  done
  grep -Eq 'xoxb-|xapp-|en_[A-Za-z0-9]{8}' <<<"$logs" && fail "a token is in a log of the gateway"
  echo "PASS sealed: 2 organizations in Postgres; no plain token, no identity in any row; no token or enrollment URL in any log of the API or the worker"
}

# ---- revoke ---------------------------------------------------------------------------------------------------------
step_revoke() {
  guard
  ensure_fake
  say "revoke: the bot token of org $A is revoked in Slack"
  local ta
  ta=$(tok "$A" admin)
  slack_post acme /control/revoke >/dev/null
  a_disconnected() { gw "$(tok "$A" admin)" GET /v1/slack; [ "$(jq -r '[.connected, .state] | join(",")' <<<"$HTTP_BODY")" = "false,disconnected" ]; }
  wait_until 120 "org A to be marked disconnected" a_disconnected
  gw "$ta" GET /v1/slack
  echo "org A's state: $(jq -c '{connected, state, reason}' <<<"$HTTP_BODY")"
  wait_until 60 "one bridge" orgs_are 1
  # org B goes on, in both directions
  post_row "$B" "$B_OPS" "$(eid 10)" post.report "after the revoke of acme $RUN"
  has_b() { slack_ok globex /control/posted '[.messages[] | select(.blocks[1].text == "after the revoke of acme '"$RUN"'")] | length == 1'; }
  wait_until 60 "org B's report in Slack" has_b
  slack_post globex /control/say "{\"channel\":\"$B_CH_OPS\",\"user\":\"$B_USER\",\"text\":\"still here $RUN\"}" >/dev/null
  has_b_in() { rows_ok "$B" "$B_OPS" '[.[] | select((c|.text) == "still here '"$RUN"'")] | length == 1'; }
  wait_until 60 "org B's Slack message as a post" has_b_in
  gw "$(tok "$B" admin)" GET /v1/slack; expect 200 "state of B"
  [ "$(jq -r .connected <<<"$HTTP_BODY")" = true ] || fail "org B is not connected: $HTTP_BODY"
  # and org A's API says so plainly
  gw "$ta" GET /v1/slack/channels; expect_err 409 not_connected "channels of a disconnected org"
  echo "PASS revoke: org A is disconnected (its bridge stopped: 1 organization runs); org B still mirrors both ways"
  [ "$(psql "SELECT count(*) FROM orgs WHERE state = 'connected'")" = 1 ] || fail "connected orgs in Postgres"
}

# ---- disconnect ---------------------------------------------------------------------------------------------------------
step_disconnect() {
  guard
  ensure_fake
  say "disconnect: org $A deletes its record"
  local ta tid
  ta=$(tok "$A" admin)
  tid=$(psql "SELECT tenant FROM orgs WHERE tenant_slug = '$A'")
  [ -n "$tid" ] || fail "no record for $A"
  [ "$(psql "SELECT count(*) FROM links WHERE tenant = '$tid'")" = 2 ] || fail "org A's links before: $(psql "SELECT count(*) FROM links WHERE tenant = '$tid'")"
  gw "$ta" DELETE /v1/slack; expect 204 "disconnect $A"
  [ "$(psql "SELECT count(*) FROM orgs WHERE tenant = '$tid'")" = 0 ] || fail "org A's record is still in Postgres"
  [ "$(psql "SELECT count(*) FROM links WHERE tenant = '$tid'")" = 0 ] || fail "org A's links are still in Postgres"
  [ "$(psql "SELECT count(*) FROM orgs")" = 1 ] || fail "org B's record is gone too"
  [ "$(psql "SELECT count(*) FROM links")" = 1 ] || fail "org B's link is gone too"
  gw "$ta" GET /v1/slack; expect 200 "state of A after the disconnect"
  [ "$(jq -r .connected <<<"$HTTP_BODY")" = false ] && [ "$(jq 'has("links")' <<<"$HTTP_BODY")" = false ] || fail "org A still has a state: $HTTP_BODY"
  echo "PASS disconnect: org A's rows are gone from Postgres (orgs and links), org B's remain"
  # A can connect again, with its own workspace (the workspace is free) -- not here: the bot token is revoked.
}

# ---- uninstall ------------------------------------------------------------------------------------------------------------
step_uninstall() {
  guard
  ensure_fake
  say "uninstall: Slack sends app_uninstalled for org $B"
  slack_post globex /control/uninstall >/dev/null
  b_disconnected() { gw "$(tok "$B" admin)" GET /v1/slack; [ "$(jq -r '[.connected, .state] | join(",")' <<<"$HTTP_BODY")" = "false,disconnected" ]; }
  wait_until 60 "org B to be marked disconnected" b_disconnected
  wait_until 60 "no bridge" orgs_are 0
  echo "PASS uninstall: app_uninstalled marked org B disconnected (reason: $(jq -r .reason <<<"$HTTP_BODY")); no bridge runs"
}


# ---- oauth: Add to Slack ----------------------------------------------------------------------------------------
# sha256 of stdin, as hex.
sha256() { if command -v sha256sum >/dev/null 2>&1; then sha256sum | cut -d' ' -f1; else shasum -a 256 | cut -d' ' -f1; fi; }

# browse <url>: the first request of a browser, with no redirect followed. It sets
# HTTP_CODE and LOCATION. The names of the gateway and of home resolve to the kind ingress.
browse() {
  local hdr
  hdr=$(mktemp)
  HTTP_CODE=$(curl -sS -o /dev/null -D "$hdr" -w '%{http_code}' --resolve "$GW_HOST:$PORT:127.0.0.1" --resolve "home.statefs.localhost:$PORT:127.0.0.1" "$1")
  LOCATION=$(awk 'tolower($1) == "location:" { sub(/\r$/, "", $2); print $2 }' "$hdr")
  rm -f "$hdr"
}
# query_of <url> <name>: one query parameter of a URL.
query_of() { sed -n "s/.*[?&]$2=\([^&]*\).*/\1/p" <<<"$1"; }

# deliver_event <team> <channel> <ts> <event id> [valid|forged|stale|none]: the fake
# Slack signs the event of a stored message and posts it to /slack/events.
deliver_event() {
  slack_post "$1" /control/event "$(jq -n --arg c "$2" --arg t "$3" --arg e "$4" --arg s "${5:-valid}" '{kind:"message",channel:$c,ts:$t,event_id:$e,signature:$s}')"
}

# home_install <tenant>: what home does on Add to Slack, with the admin's acting token: the
# plugin's member and its enrollment URL as for Connect, then POST /v1/slack/install.
home_install() {
  local t=$1 token url user
  token=$(tok "$t" admin)
  dir "$token" GET /api/v1/tenant/members
  expect 200 "listing the members of $t"
  user=$(jq -r --arg a "slack-gateway-$t" --arg b "$t.slack-gateway-$t" \
    '[.members[] | select((.username == $a or .username == $b) and .kind == "service" and .retired_at == null)][0].username // ""' <<<"$HTTP_BODY")
  if [ -z "$user" ]; then
    dir "$token" POST /api/v1/tenant/members "{\"username\":\"slack-gateway-$t\",\"kind\":\"service\",\"create_only\":true}"
    case "$HTTP_CODE" in 200|201) ;; *) fail "adding slack-gateway to $t: HTTP $HTTP_CODE $HTTP_BODY" ;; esac
    user=$(jq -r .username <<<"$HTTP_BODY")
  fi
  echo "$user" > "$STATE/gw/$t.bridge"
  dir "$token" POST /api/v1/tenant/enroll-tokens "{\"username\":\"$user\",\"caps\":[\"read\",\"write\"]}"
  expect 200 "minting $user's enrollment in $t"
  url=$(jq -r .enroll_url <<<"$HTTP_BODY")
  gw "$token" POST /v1/slack/install "$(jq -n --arg u "$url" --arg n "$user" '{enroll_url:$u,username:$n}')"
}

step_oauth() {
  guard
  ensure_fake
  say "oauth: Add to Slack for org $E (a new self-service organization), through the fake Slack's Allow page"
  gwadmin account "$E" "Oauthco"
  local te url state hash cb
  te=$(tok "$E" admin)
  gw "$te" DELETE /v1/slack; expect 204 "disconnect $E before the run"
  # a member of the org may not start an install, and nothing is stored by a refused call
  gw "" POST /v1/slack/install '{}'; expect_err 401 unauthorized "install with no token"
  [ "$(psql "SELECT count(*) FROM installs")" = 0 ] || fail "an install is stored after a refused call"

  home_install "$E"
  expect 200 "install $E"
  url=$(jq -r .authorize_url <<<"$HTTP_BODY")
  case "$url" in "http://localhost:$FAKE_PORT/t/oauthco/oauth/v2/authorize?"*) ;; *) fail "the authorize address is $url" ;; esac
  state=$(query_of "$url" state)
  [ "${#state}" = 43 ] || fail "the state is ${#state} characters, want 43 (32 random bytes)"
  [ "$(query_of "$url" client_id)" = "1111.2222" ] || fail "client_id in $url"
  [ "$(query_of "$url" redirect_uri)" = "http%3A%2F%2Fslack-gw.statefs.localhost%3A$PORT%2Fslack%2Foauth%2Fcallback" ] || fail "redirect_uri in $url"
  [ "$(query_of "$url" scope)" = "channels%3Aread%2Cchannels%3Ahistory%2Cchannels%3Ajoin%2Cgroups%3Aread%2Cgroups%3Ahistory%2Cchat%3Awrite%2Cchat%3Awrite.customize%2Cusers%3Aread%2Ccommands" ] || fail "scope in $url"
  hash=$(printf %s "$state" | sha256)
  [ "$(psql "SELECT count(*) FROM installs WHERE state_hash = '$hash'")" = 1 ] || fail "the pending install is not stored under the hash of the state"
  [ "$(psql "SELECT count(*) FROM installs WHERE state_hash = '$state'")" = 0 ] || fail "the state itself is stored"
  [ "$(psql "SELECT count(*) FROM installs WHERE encode(enroll_url,'escape') ~ 'en_'")" = 0 ] || fail "an enrollment URL is stored in the clear"
  echo "PASS install: POST /v1/slack/install answered the authorize_url (client id, redirect address, nine scopes, a state of 32 random bytes); only the SHA-256 of the state is in Postgres, and the enrollment URL is sealed"

  # the Allow page sends the browser to the callback, through the ingress
  browse "$url"
  [ "$HTTP_CODE" = 302 ] || fail "the Allow page answered $HTTP_CODE"
  cb=$LOCATION
  case "$cb" in "http://$GW_HOST:$PORT/slack/oauth/callback?"*) ;; *) fail "the Allow page sent the browser to $cb" ;; esac
  [ "$(query_of "$cb" state)" = "$state" ] || fail "the state changed on the way"
  local exchanges handle
  exchanges=$(slack_get oauthco /control/stats | jq '.calls["oauth.v2.access"] // 0')
  browse "$cb"
  [ "$HTTP_CODE" = 302 ] || fail "the callback answered $HTTP_CODE"
  case "$LOCATION" in "http://home.statefs.localhost:$PORT/?finish="*"&plugin=slack") ;; *) fail "the callback sent the browser to $LOCATION, want home with a finish handle" ;; esac
  handle=$(query_of "$LOCATION" finish)
  [ "${#handle}" = 43 ] || fail "the finish handle is ${#handle} characters, want 43"
  [ "$(slack_get oauthco /control/stats | jq '.calls["oauth.v2.access"] // 0')" = "$exchanges" ] || fail "the callback changed the code for the bot token: only the finish may"
  [ "$(psql "SELECT count(*) FROM installs WHERE stage = 'finish' AND state_hash = '$(printf %s "$handle" | sha256)'")" = 1 ] || fail "the finish is not stored under the hash of its handle"
  [ "$(psql "SELECT count(*) FROM installs WHERE state_hash = '$hash'")" = 0 ] || fail "the state stayed after the callback"
  [ "$(psql "SELECT count(*) FROM installs WHERE encode(code,'escape') ~ 'code-oauthco'")" = 0 ] || fail "the code is stored in the clear"
  gw "$te" GET /v1/slack; [ "$(jq -r .connected <<<"$HTTP_BODY")" = false ] || fail "the callback connected $E before the finish: $HTTP_BODY"
  echo "PASS callback: the browser went authorize -> /slack/oauth/callback -> home with a finish handle; Slack was not asked for the token, and the code is sealed under the hash of the handle"

  # the finish, as the admin who started the install
  gw "$te" POST /v1/slack/install/finish "$(jq -n --arg f "$handle" '{finish:$f}')"
  expect 200 "finish $E"
  [ "$(jq -c . <<<"$HTTP_BODY")" = '{"connected":true,"team_name":"oauthco workspace"}' ] || fail "the finish answered $HTTP_BODY"
  [ "$(slack_get oauthco /control/stats | jq '.calls["oauth.v2.access"] // 0')" = "$((exchanges + 1))" ] || fail "the finish did not change the code once"
  echo "PASS finish: POST /v1/slack/install/finish as the admin who started it changed the code once and answered {connected:true, team_name}"

  # single use
  browse "$cb"
  [ "$HTTP_CODE" = 302 ] && [ "$LOCATION" = "http://home.statefs.localhost:$PORT/?code=invalid_state&plugin=slack&result=error" ] || fail "the second callback with the same state: $HTTP_CODE $LOCATION"
  gw "$te" POST /v1/slack/install/finish "$(jq -n --arg f "$handle" '{finish:$f}')"; expect_err 410 finish_expired "a second finish with the same handle"
  [ "$(psql "SELECT count(*) FROM installs")" = 0 ] || fail "a pending install stayed after the finish"
  # no redirect to an address of the request, and no bearer needed
  browse "http://$GW_HOST:$PORT/slack/oauth/callback?code=x&state=y&redirect=https://evil.example/"
  case "$LOCATION" in "http://home.statefs.localhost:$PORT/"*) ;; *) fail "the callback redirected to $LOCATION" ;; esac
  echo "PASS state: the state and the handle work once (a second callback is result=error code=invalid_state, a second finish 410 finish_expired), and the callback goes only to home"

  gw "$te" GET /v1/slack; expect 200 "state of $E"
  [ "$(jq -r '[.connected, .state, .team_name] | join(",")' <<<"$HTTP_BODY")" = "true,connected,oauthco workspace" ] || fail "org $E: $HTTP_BODY"
  [ "$(psql "SELECT (app_token IS NULL) AND (bot_token IS NOT NULL) AND (identity IS NOT NULL) FROM orgs WHERE tenant_slug = '$E'")" = t ] || fail "the record of $E should hold a bot token and an identity and no app token"
  [ "$(psql "SELECT count(*) FROM orgs WHERE tenant_slug = '$E' AND (encode(bot_token,'escape') ~ 'xoxb' OR encode(identity,'escape') ~ '(slack-gateway|private)')")" = 0 ] || fail "a plain secret is in the record of $E"
  [ "$(bridge "$E")" = "$E.slack-gateway-$E" ] || fail "the member of $E is $(bridge "$E")"
  echo "PASS org: $E is connected to oauthco workspace with a sealed bot token and identity, and NO app-level token (member $(bridge "$E"))"

  # Cancel in Slack: the same Allow page, told to deny
  slack_post oauthco /control/oauth-deny >/dev/null
  home_install "$E"
  expect 200 "install $E again"
  url=$(jq -r .authorize_url <<<"$HTTP_BODY")
  browse "$url"
  case "$LOCATION" in *"error=access_denied"*) ;; *) fail "the denied Allow page sent the browser to $LOCATION" ;; esac
  browse "$LOCATION"
  [ "$HTTP_CODE" = 302 ] && [ "$LOCATION" = "http://home.statefs.localhost:$PORT/?plugin=slack&result=cancelled" ] || fail "the cancelled install: $HTTP_CODE $LOCATION"
  [ "$(psql "SELECT count(*) FROM installs")" = 0 ] || fail "a cancelled install stayed in Postgres"
  gw "$te" GET /v1/slack; [ "$(jq -r .connected <<<"$HTTP_BODY")" = true ] || fail "a cancelled install disconnected $E: $HTTP_BODY"
  echo "PASS cancel: access_denied from Slack is result=cancelled, the pending install is gone, and $E stays connected"

  # Links by id (home sends the namespace id with the name). An id of a channel of
  # another name is refused, and the link is not kept.
  local gen_id mm="e2e-oauthmm-$RUN"
  gen_id=$(gwadmin conversation "$E" "$E_GEN")
  gwadmin grant "$E" "$E_GEN" "$(bridge "$E")" >/dev/null
  gwadmin conversation "$E" "$mm" >/dev/null
  gwadmin grant "$E" "$mm" "$(bridge "$E")" >/dev/null
  gw "$te" POST /v1/slack/links "$(jq -n --arg c "$mm" --arg i "$gen_id" --arg ch "$E_CH_GEN" '{conversation:$c,conversation_id:$i,channel:$ch}')"
  expect_err 400 conversation_mismatch "a link whose conversation_id is of another name"
  gw "$te" GET /v1/slack; [ "$(jq '.links | length' <<<"$HTTP_BODY")" = 0 ] || fail "the refused link was kept: $HTTP_BODY"
  echo "PASS links by id: a conversation_id of a channel with another name is 400 conversation_mismatch, and the link is not kept"
  # A link by id to a channel that the bot is not in: the worker joins it (channels:join)
  gw "$te" POST /v1/slack/links "$(jq -n --arg c "$E_GEN" --arg i "$gen_id" --arg ch "$E_CH_GEN" '{conversation:$c,conversation_id:$i,channel:$ch}')"
  expect 200 "link $E_GEN"
  [ "$(jq -r .state <<<"$HTTP_BODY")" = running ] || fail "the link to #general of $E (the bot was not in it) is not running: $HTTP_BODY"
  [ "$(slack_get oauthco /control/stats | jq '.calls["conversations.join"] // 0')" -ge 1 ] || fail "the worker did not call conversations.join"
  gw "$te" GET /v1/slack
  [ "$(jq -r --arg c "$E_GEN" '.links[] | select(.conversation == $c) | .conversation_id' <<<"$HTTP_BODY")" = "$gen_id" ] || fail "GET /v1/slack does not name the conversation_id of the link: $HTTP_BODY"
  wait_until 60 "one bridge" orgs_are 1
  echo "PASS join: the bot was not in #general, the link runs: the worker joined the channel itself (conversations.join), no /invite; GET /v1/slack names the link's conversation_id"
}

# ---- oauth-guard: the finish is the starting admin's only ----------------------------------------------------
step_oauth-guard() {
  guard
  ensure_fake
  say "oauth-guard: an admin of org $B calls the finish of an install that org $E's admin started"
  local te tb url cb handle exchanges
  te=$(tok "$E" admin)
  tb=$(tok "$B" admin)
  home_install "$E"
  expect 200 "install $E"
  url=$(jq -r .authorize_url <<<"$HTTP_BODY")
  browse "$url"
  cb=$LOCATION
  exchanges=$(slack_get oauthco /control/stats | jq '.calls["oauth.v2.access"] // 0')
  browse "$cb"
  handle=$(query_of "$LOCATION" finish)
  [ "${#handle}" = 43 ] || fail "no finish handle in $LOCATION"
  gw "$tb" POST /v1/slack/install/finish "$(jq -n --arg f "$handle" '{finish:$f}')"
  expect_err 403 install_not_yours "the finish of org $E's install by org $B's admin"
  [ "$(slack_get oauthco /control/stats | jq '.calls["oauth.v2.access"] // 0')" = "$exchanges" ] || fail "Slack was asked for the token on a finish by another organization"
  gw "$tb" GET /v1/slack; [ "$(jq -r '.team_name // ""' <<<"$HTTP_BODY")" != "oauthco workspace" ] || fail "org $B holds workspace oauthco: $HTTP_BODY"
  # the refused finish spent the handle: it cannot be passed back and used
  gw "$te" POST /v1/slack/install/finish "$(jq -n --arg f "$handle" '{finish:$f}')"
  expect_err 410 finish_expired "org $E's finish after the refused one"
  [ "$(psql "SELECT count(*) FROM installs")" = 0 ] || fail "a pending install stayed"
  gw "$te" GET /v1/slack; [ "$(jq -r '[.connected, .team_name] | join(",")' <<<"$HTTP_BODY")" = "true,oauthco workspace" ] || fail "org $E: $HTTP_BODY"
  echo "PASS oauth-guard: org $B's admin got 403 install_not_yours on org $E's finish handle, the fake Slack saw no oauth.v2.access, and the handle is spent (410 finish_expired); $E stays connected"
}

step_events() {
  guard
  ensure_fake
  say "events: the org's Slack events come over HTTPS, signed, through the inbox"
  local text="over https $RUN" said ts out
  said=$(slack_post oauthco /control/say "{\"channel\":\"$E_CH_GEN\",\"user\":\"$E_USER\",\"text\":\"$text\"}")
  ts=$(jq -r .message.ts <<<"$said")
  has_post() { rows_ok "$E" "$E_GEN" '[.[] | select((c|.text) == "'"$text"'")] | length == 1'; }
  no_post() { rows_ok "$E" "$E_GEN" '[.[] | select((c|.text) == "'"$text"'")] | length == 0'; }
  # refused: a forged signature, a stale timestamp, no signature
  for mode in forged stale none; do
    out=$(deliver_event oauthco "$E_CH_GEN" "$ts" "Ev-$mode-$RUN" "$mode")
    [ "$(jq -r .status <<<"$out")" = 401 ] || fail "an event with signature $mode was answered $(jq -c . <<<"$out"), want 401"
  done
  sleep 3
  no_post || fail "an event that Slack did not sign became a post"
  [ "$(psql "SELECT count(*) FROM inbox")" = 0 ] || fail "an event that Slack did not sign is in the inbox"
  echo "PASS signature: a forged, a stale (10 minutes old) and an unsigned event are refused with 401 and add nothing"
  # accepted
  out=$(deliver_event oauthco "$E_CH_GEN" "$ts" "Ev-$RUN" valid)
  [ "$(jq -r .status <<<"$out")" = 200 ] || fail "a signed event was answered $(jq -c . <<<"$out")"
  wait_until 60 "the message as a post in $E" has_post
  inbox_empty() { [ "$(psql "SELECT count(*) FROM inbox")" = 0 ]; }
  wait_until 30 "the inbox to be empty" inbox_empty
  [ "$(psql "SELECT count(*) FROM inbox")" = 0 ] || fail "the handled event stayed in the inbox"
  ok=$(rows_q "$E" "$E_GEN" '[.[] | select((c|.text) == "'"$text"'")][0] |
    (.kind == "post.comment" and .participant == "slack:oscar" and .identity == "slack:'"$E_USER"'"
     and (tg | index("bridge") != null and index("slack") != null and index("external") != null) and ._by == "'"$(bridge "$E")"'" and .source == "statefs-slack")')
  [ "$ok" = true ] || fail "the post of the HTTPS event is wrong: $(rows_q "$E" "$E_GEN" '[.[] | select((c|.text) == "'"$text"'")][0]')"
  echo "PASS events: a signed message event was stored in the inbox, the worker made it a post.comment from slack:oscar (written by $(bridge "$E")), and the row was deleted"
  # replay: the same event id, twice more
  for _ in 1 2; do
    out=$(deliver_event oauthco "$E_CH_GEN" "$ts" "Ev-$RUN" valid)
    [ "$(jq -r .status <<<"$out")" = 200 ] || fail "a replay was answered $(jq -c . <<<"$out"): Slack would send it again"
  done
  sleep 8
  has_post || fail "a replayed event id made a second post: $(rows_q "$E" "$E_GEN" '[.[] | select((c|.text) == "'"$text"'")] | length')"
  echo "PASS replay: the same event id sent 3 times is ONE post"
  # Slack's check of the address
  out=$(slack_post oauthco /control/event '{"kind":"url_verification","challenge":"chal-'"$RUN"'"}')
  [ "$(jq -r .status <<<"$out")" = 200 ] && jq -e '.body | contains("chal-'"$RUN"'")' <<<"$out" >/dev/null || fail "the url_verification was answered $(jq -c . <<<"$out")"
  echo "PASS challenge: the signed url_verification is answered with its challenge"
}

# ---- talk: talk to agents (SPEC-0005) ----------------------------------------------------------------------------
# agent_row <tenant> <conversation> <event id> <handle> <session> <text> [kind] [tags as JSON] [action as JSON]: what an agent posts with parley.
agent_row() {
  gwadmin post "$1" "$2" "$(jq -nc --arg e "$3" --arg h "$4" --arg s "$5" --arg t "$6" --arg k "${7:-post.comment}" --argjson g "${8:-[]}" --argjson a "${9:-null}" --argjson ms "$(ms)" \
    '{event_id:$e,seq:1,ts_ms:$ms,source:"claude-code",kind:$k,tags:$g,role:"assistant",identity:"alice",participant:$h,session_id:$s,content:({text:$t} + (if $a then {action:$a} else {} end))}')"
}
# slack_says <user> <text> [thread ts]: a message in org E's channel, delivered as a signed event.
slack_says() {
  local said ts
  said=$(slack_post oauthco /control/say "$(jq -nc --arg c "$E_CH_GEN" --arg u "$1" --arg t "$2" --arg r "${3:-}" '{channel:$c,user:$u,text:$t,thread_ts:$r}')")
  ts=$(jq -r .message.ts <<<"$said")
  [ "$(jq -r .status <<<"$(deliver_event oauthco "$E_CH_GEN" "$ts" "EvTalk$ts")")" = 200 ] || fail "the event of '$2' was not taken"
}
# address_of <text>: to, the kind of address and the member of the post of that Slack message.
address_of() { rows_q "$E" "$E_GEN" '[.[] | select((c|.text) == "'"$1"'")][0] | [(.to // ""), (c|.slack.address // ""), (if (c|.slack.member // "") == "" then "" else "member" end)] | join(",")'; }
# says_to <user> <text> <thread ts or ""> <want>: the message becomes a post with exactly that address.
says_to() {
  slack_says "$1" "$2" "$3"
  local arrived_text=$2
  arrived() { rows_ok "$E" "$E_GEN" '[.[] | select((c|.text) == "'"$arrived_text"'")] | length == 1'; }
  wait_until 60 "the post of '$2'" arrived
  [ "$(address_of "$2")" = "$4" ] || fail "'$2' by $1 has the address '$(address_of "$2")', want '$4'"
}
whispers() { slack_get oauthco /control/whispers | jq -r ".whispers | $1"; }

step_talk() {
  guard
  ensure_fake
  say "talk: people in Slack talk to one agent, when an admin of $E lets them"
  local te tm s1=11111111-aaaa-4aaa-8aaa-000000000001 s2=22222222-bbbb-4bbb-8bbb-000000000002 other=U07ANGEL root out code perms="/v1/slack/links/$E_GEN/permissions" member
  te=$(tok "$E" admin)
  slack_post oauthco /control/user "{\"id\":\"$other\",\"name\":\"angela\",\"real_name\":\"Angela Martin\",\"display_name\":\"angela\"}" >/dev/null
  agent_row "$E" "$E_GEN" "$(eid 51)" "one-$RUN" "$s1" "agent one is here $RUN"
  agent_row "$E" "$E_GEN" "$(eid 52)" "two-$RUN" "$s2" "agent two is here $RUN"
  root_ts() { slack_get oauthco /control/posted | jq -r '[.messages[] | select((.text // "") | contains("agent one is here '"$RUN"'"))][0].ts // ""'; }
  has_root() { [ -n "$(root_ts)" ] && [ "$(posted_q oauthco '[.[] | select((.text // "") | contains("agent two is here '"$RUN"'"))] | length')" = 1 ]; }
  wait_until 60 "the agents' posts in Slack" has_root
  root=$(root_ts)

  # nothing is set: nobody is addressed
  gw "$te" GET "$perms"; expect 200 "the permissions of the link"
  [ "$(jq -r .talk.mode <<<"$HTTP_BODY")" = nobody ] || fail "the default of a link is $HTTP_BODY, want nobody"
  says_to "$E_USER" "before, in the thread $RUN" "$root" ",,"
  says_to "$E_USER" "@one-$RUN before, by name" "" ",,"
  [ "$(whispers '[.[] | select(.user == "'"$E_USER"'" and (.text | contains("/statefs connect")))] | length')" -ge 1 ] || fail "a typed name got no private answer: $(whispers .)"
  echo "PASS talk default: nobody is addressed, in a thread or by name, and the typed name got a private answer"

  # a person who is not an admin connects
  for mode in forged stale none; do
    out=$(slack_post oauthco /control/command "{\"user\":\"$E_USER\",\"text\":\"connect\",\"signature\":\"$mode\"}")
    [ "$(jq -r .status <<<"$out")" = 401 ] || fail "a command with signature $mode was answered $(jq -c . <<<"$out")"
  done
  out=$(slack_post oauthco /control/command "{\"user\":\"$E_USER\",\"text\":\"connect\"}")
  [ "$(jq -r .status <<<"$out")" = 200 ] || fail "/statefs connect was answered $(jq -c . <<<"$out")"
  code=$(jq -r '.body | fromjson | .text' <<<"$out" | sed -n 's/.*#code=\([A-Za-z0-9_-]*\).*/\1/p')
  [ "${#code}" = 43 ] || fail "no code in the answer of /statefs connect: $out"
  [ "$(psql "SELECT count(*) FROM connect_codes WHERE code_hash = '$code'")" = 0 ] || fail "the code itself is in Postgres"
  [ "$(psql "SELECT count(*) FROM connect_codes WHERE code_hash = '$(printf %s "$code" | sha256)'")" = 1 ] || fail "the code is not stored as its hash"
  gwadmin plain_member "$E"
  tm=$(tok "$E" member)
  gw "$tm" GET /v1/slack; expect_err 403 forbidden "the settings for a person who is not an admin"
  gw "$tm" GET "$perms"; expect_err 403 forbidden "the permissions for a person who is not an admin"
  gw "$(tok "$A" admin)" POST /v1/slack/people "{\"code\":\"$code\"}"; expect_err 403 wrong_tenant "connect with an account of another org"
  gw "$tm" POST /v1/slack/people/lookup "{\"code\":\"$code\"}"
  expect 200 "lookup by a person who is not an admin"
  [ "$(jq -r '[.slack_user, .name, .organization] | join(",")' <<<"$HTTP_BODY")" = "$E_USER,oscar,$E" ] || fail "lookup answered $HTTP_BODY"
  gw "$tm" POST /v1/slack/people "{\"code\":\"$code\"}"; expect 200 "connect"
  member=$(jq -r .member <<<"$HTTP_BODY")
  gw "$tm" POST /v1/slack/people "{\"code\":\"$code\"}"; expect_err 410 code_expired "the same link again"
  told() { [ "$(whispers '[.[] | select(.command and .user == "'"$E_USER"'")] | length')" -ge 1 ]; }
  wait_until 10 "the answer in Slack" told
  echo "PASS talk connect: $E_USER is $member, a person who is not an admin; the directory checked their own token; a forged, stale or unsigned command is 401; the link works once, and not for another org"

  # connected, and still nobody
  says_to "$E_USER" "connected, not allowed $RUN" "$root" ",,"

  # the admin finds and selects the person
  gw "$te" GET "${perms%/permissions}/users?q=osc"; expect 200 "search the people of the link's Slack channel"
  [ "$(jq -r '[.users[] | .slack_user + "=" + (.member // "")] | join(",")' <<<"$HTTP_BODY")" = "$E_USER=$member" ] || fail "the search answered $HTTP_BODY"
  gw "$te" PUT "$perms" "$(jq -nc --arg u "$E_USER" --arg m "$member" '{talk:{mode:"selected",users:[{slack_user:$u,member:$m}]}}')"
  expect 200 "select the person"
  says_to "$E_USER" "yes, do it $RUN" "$root" "$s1,thread,member"
  says_to "$E_USER" "@two-$RUN look at this" "" "$s2,name,member"
  says_to "$E_USER" "to all of you $RUN" "" ",,"
  says_to "$other" "me too $RUN" "$root" ",,"
  says_to "$other" "@two-$RUN me too" "" ",,"
  [ "$(rows_q "$E" "$E_GEN" '[.[] | select((c|.text) == "yes, do it '"$RUN"'")][0] | [.kind, .participant, .identity, (.reply_to // ""), ((.cc // [])|length|tostring)] | join(",")')" = "post.comment,slack:oscar,slack:$E_USER,$(eid 51),0" ] || fail "the addressed post is wrong: $(rows_q "$E" "$E_GEN" '[.[] | select((c|.text) == "yes, do it '"$RUN"'")][0]')"
  echo "PASS talk address: the reply has to = the full session id of agent one, the typed name finds agent two, a plain message and another Slack user address nobody"

  # a thread that a person started with an agent's name goes on without the name
  local two_ts
  two_ts=$(slack_get oauthco "/control/messages?channel=$E_CH_GEN" | jq -r '[.messages[] | select(.text == "@two-'"$RUN"' look at this")][0].ts // ""')
  [ -n "$two_ts" ] || fail "the message to agent two is not in the fake Slack"
  says_to "$E_USER" "and this too $RUN" "$two_ts" "$s2,thread,member"
  says_to "$other" "I join $RUN" "$two_ts" ",,"
  echo "PASS talk thread: a reply in a thread that began with an agent's name wakes that agent, and only for a person who may talk"

  # /statefs ask: the form, the question in Slack, and one addressed post
  cmd() { slack_post oauthco /control/command "$(jq -nc --arg u "$1" --arg c "$E_CH_GEN" --arg t "$2" '{user:$u,channel:$c,text:$t}')"; }
  listed() { cmd "$E_USER" agents | jq -r .body | grep -q "two-$RUN"; }
  wait_until 60 "the agents in /statefs agents" listed
  out=$(cmd "$other" ask); jq -r .body <<<"$out" | grep -q '/statefs connect' || fail "a person who is not connected was answered $out"
  out=$(cmd "$E_USER" "ask two-$RUN")
  [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "/statefs ask was answered $(jq -c . <<<"$out")"
  for mode in forged stale none; do
    out=$(slack_post oauthco /control/form "$(jq -nc --arg u "$E_USER" --arg a "two-$RUN" --arg s "$mode" '{user:$u,agent:$a,text:"no",signature:$s}')")
    [ "$(jq -r .status <<<"$out")" = 401 ] || fail "a form with signature $mode was answered $(jq -c . <<<"$out")"
  done
  out=$(slack_post oauthco /control/form "$(jq -nc --arg u "$E_USER" --arg a "two-$RUN" --arg t "picked from the list $RUN" '{user:$u,agent:$a,text:$t}')")
  [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "the form was answered $(jq -c . <<<"$out")"
  asked() { rows_ok "$E" "$E_GEN" '[.[] | select((c|.text) == "picked from the list '"$RUN"'")] | length == 1'; }
  wait_until 60 "the post of the question" asked
  [ "$(address_of "picked from the list $RUN")" = "$s2,picker,member" ] || fail "the question has the address $(address_of "picked from the list $RUN")"
  [ "$(posted_q oauthco '[.[] | select((.text // "") | contains("picked from the list '"$RUN"'"))] | length')" = 1 ] || fail "the question is not in Slack one time"
  [ "$(psql "SELECT count(*) FROM inbox")" = 0 ] || fail "the question is still in the inbox"
  echo "PASS talk ask: the form lists the agents, a forged, stale or unsigned form is 401, and the question is one message in Slack and one post to agent two"

  # an agent asks for approval: Talk does not give it, Approve does, and one question has one answer
  local q_ts
  agent_row "$E" "$E_GEN" "$(eid 53)" "one-$RUN" "$s1" "may I merge $RUN" post.question '["approve"]'
  q_of() { slack_get oauthco "/control/messages?channel=$E_CH_GEN" | jq -r '[.messages[] | select((.text // "") | contains("may I merge '"$RUN"'"))][0].ts // ""'; }
  has_q() { [ -n "$(q_of)" ]; }
  wait_until 60 "the question in Slack" has_q
  q_ts=$(q_of)
  click() { slack_post oauthco /control/click "$(jq -nc --arg u "$1" --arg b "$2" --arg s "${3:-}" --arg c "$E_CH_GEN" --arg ts "$q_ts" '{user:$u,button:$b,signature:$s,channel:$c,ts:$ts}')"; }
  for mode in forged stale none; do
    out=$(click "$E_USER" Approve "$mode")
    [ "$(jq -r .status <<<"$out")" = 401 ] || fail "a click with signature $mode was answered $(jq -c . <<<"$out")"
  done
  # refuse <reason>: the click on Refuse opens the form, and the form is sent
  refuse() {
    out=$(click "$E_USER" Refuse); [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "a click was answered $(jq -c . <<<"$out")"
    out=$(slack_post oauthco /control/form "$(jq -nc --arg u "$E_USER" --arg t "$1" '{user:$u,agent:"",text:$t}')")
    [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "the form of Refuse was answered $(jq -c . <<<"$out")"
  }
  told_no() { [ "$(whispers '[.[] | select(.user == "'"$1"'" and (.text | contains("'"$2"'")))] | length')" -ge 1 ]; }
  out=$(click "$E_USER" Approve); [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "a click was answered $(jq -c . <<<"$out")"
  wait_until 60 "the refusal for a person with Talk only" told_no "$E_USER" "cannot approve in this channel"
  gw "$te" PUT "$perms" "$(jq -nc --arg u "$E_USER" --arg m "$member" '{approve:{mode:"selected",users:[{slack_user:$u,member:$m}]}}')"
  expect 200 "give Approve"
  [ "$(jq -r '.talk.mode + "," + .approve.mode' <<<"$HTTP_BODY")" = "selected,selected" ] || fail "to set Approve changed Talk: $HTTP_BODY"
  click "$other" Approve >/dev/null
  wait_until 60 "the refusal for a person who is not connected" told_no "$other" "click did not count"
  answers() { rows_q "$E" "$E_GEN" '[.[] | select((.reply_to // "") == "'"$(eid 53)"'")]'; }
  [ "$(answers | jq length)" = 0 ] || fail "a click that must not count answered the agent: $(answers)"
  out=$(click "$E_USER" Approve); [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "a click was answered $(jq -c . <<<"$out")"
  answered() { [ "$(answers | jq length)" = 1 ]; }
  wait_until 60 "the answer to the agent" answered
  [ "$(rows_q "$E" "$E_GEN" '[.[] | select((.reply_to // "") == "'"$(eid 53)"'")][0] | [.kind, .to, ._by, (c|.slack.decision), (c|.slack.question), (c|.slack.user)] | join(",")')" = "post.answer,$s1,$(bridge "$E"),approved,$(eid 53),$E_USER" ] || fail "the answer is wrong: $(answers)"
  closed() { [ "$(posted_q oauthco '[.[] | select(.ts == "'"$q_ts"'")][0].blocks | tostring | (contains("\"actions\"") | not) and contains("Approved")')" = true ]; }
  wait_until 60 "the message without its buttons" closed
  [ "$(psql "SELECT count(*) FROM inbox")" = 0 ] || fail "a click is still in the inbox"
  echo "PASS talk approve: the question has two buttons; a forged, stale or unsigned click is 401; a person with Talk only and a person who is not connected are refused; the click of a person with Approve is one answer to agent one, with the gateway's own stamp"

  # the new form (SPEC-0008): the kind of the question says that it needs Merge, with no tag and no needs
  # (SPEC-0010), and its action says what is merged
  local merge_it='{"kind":"merge","repo":"acme/app","pr":42,"head":"543b7a1c0d9e8f7a6b5c4d3e2f1a0b9c8d7e6f50"}'
  agent_row "$E" "$E_GEN" "$(eid 54)" "one-$RUN" "$s1" "merge the new form $RUN" post.ask_merge '[]' "$merge_it"
  ask_of() { slack_get oauthco "/control/messages?channel=$E_CH_GEN" | jq -r '[.messages[] | select((.text // "") | contains("merge the new form '"$RUN"'"))][0].ts // ""'; }
  has_ask() { [ -n "$(ask_of)" ]; }
  wait_until 60 "the post.ask_merge in Slack" has_ask
  q_ts=$(ask_of) # click uses it
  [ "$(posted_q oauthco '[.[] | select(.ts == "'"$q_ts"'")][0].blocks | tostring | contains("Needs: Merge") and contains("https://github.com/acme/app/pull/42") and contains("543b7a1c0d") and contains("\"actions\"")')" = true ] || fail "the post.ask_merge does not say what it needs or what it merges, or has no buttons"
  out=$(click "$E_USER" Approve); [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "a click was answered $(jq -c . <<<"$out")"
  wait_until 60 "the refusal for a person with Approve and no Merge" told_no "$E_USER" "needs Merge"
  ask_answers() { rows_q "$E" "$E_GEN" '[.[] | select((.reply_to // "") == "'"$(eid 54)"'")]'; }
  [ "$(ask_answers | jq length)" = 0 ] || fail "Approve alone answered a post.ask_merge: $(ask_answers)"
  gw "$te" PUT "$perms" "$(jq -nc --arg u "$E_USER" --arg m "$member" '{mode:"selected",users:[{slack_user:$u,member:$m}]} | {instruct:., merge:.}')"
  expect 200 "give Instruct and Merge"
  out=$(click "$E_USER" Approve); [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "a click was answered $(jq -c . <<<"$out")"
  ask_answered() { [ "$(ask_answers | jq length)" = 1 ]; }
  wait_until 60 "the answer to the post.ask_merge" ask_answered
  [ "$(rows_q "$E" "$E_GEN" '[.[] | select((.reply_to // "") == "'"$(eid 54)"'")][0] | [.kind, .to, ._by, (c|.slack.decision), (c|.slack.question_kind), (c|.slack.needs // "no needs")] | join(",")')" = "post.decision,$s1,$(bridge "$E"),approved,post.ask_merge,no needs" ] || fail "the answer to the post.ask_merge is wrong: $(ask_answers)"
  # the decision names its time and the action of the question
  [ "$(rows_q "$E" "$E_GEN" '[.[] | select((.reply_to // "") == "'"$(eid 54)"'")][0] | (c|.slack) as $s | ($s.action | if type == "string" then fromjson else . end) == ('"$merge_it"') and ($s.decided_at | test("^20[0-9-]+T[0-9:]+[.][0-9]{3}Z$"))')" = true ] || fail "the decision does not name its action or its time: $(ask_answers)"
  # the same person takes it back: a second decision, and the message says so
  has_revoke() { [ "$(posted_q oauthco '[.[] | select(.ts == "'"$q_ts"'")][0].blocks | tostring | contains("\"revoke\"") and (contains("\"approve\"") | not)')" = true ]; }
  wait_until 60 "the button Revoke" has_revoke
  out=$(click "$E_USER" Revoke); [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "a click was answered $(jq -c . <<<"$out")"
  revoked() { [ "$(ask_answers | jq length)" = 2 ]; }
  wait_until 60 "the revocation" revoked
  [ "$(rows_q "$E" "$E_GEN" '[.[] | select((.reply_to // "") == "'"$(eid 54)"'")][1] | [.kind, .to, ._by, (c|.slack.decision), (c|.slack.question)] | join(",")')" = "post.decision,$s1,$(bridge "$E"),revoked,$(eid 54)" ] || fail "the revocation is wrong: $(ask_answers)"
  shows_revoked() { [ "$(posted_q oauthco '[.[] | select(.ts == "'"$q_ts"'")][0].blocks | tostring | contains("Revoked by") and (contains("\"actions\"") | not)')" = true ]; }
  wait_until 60 "the revocation in Slack" shows_revoked

  # a post.ask_merge that names no action cannot be approved, and is refused with a reason
  agent_row "$E" "$E_GEN" "$(eid 59)" "one-$RUN" "$s1" "merge something $RUN" post.ask_merge
  vague_of() { slack_get oauthco "/control/messages?channel=$E_CH_GEN" | jq -r '[.messages[] | select((.text // "") | contains("merge something '"$RUN"'"))][0].ts // ""'; }
  has_vague() { [ -n "$(vague_of)" ]; }
  wait_until 60 "the question with no action in Slack" has_vague
  q_ts=$(vague_of)
  [ "$(posted_q oauthco '[.[] | select(.ts == "'"$q_ts"'")][0].blocks | tostring | contains("No action named") and contains("\"refuse\"") and (contains("\"approve\"") | not)')" = true ] || fail "a question with no action can be approved"
  refuse "not without a number $RUN"
  vague_answers() { rows_q "$E" "$E_GEN" '[.[] | select((.reply_to // "") == "'"$(eid 59)"'") | [(c|.slack.decision), (c|.slack.reason)] | join(",")] | join(";")'; }
  has_reason() { [ "$(vague_answers)" = "refused,not without a number $RUN" ]; }
  wait_until 60 "the refusal with its reason" has_reason
  # an ask that the gateway does not know is shown, and nobody can answer it
  agent_row "$E" "$E_GEN" "$(eid 55)" "one-$RUN" "$s1" "deploy it $RUN" post.ask_deploy
  no_buttons() { [ "$(posted_q oauthco '[.[] | select((.text // "") | contains("deploy it '"$RUN"'"))][0].blocks | tostring | contains("No buttons") and (contains("\"actions\"") | not)')" = true ]; }
  wait_until 60 "the unknown ask with no buttons" no_buttons
  echo "PASS talk ask kinds: a post.ask_merge shows that it needs Merge; a person with Approve only is refused; a person with Instruct and Merge answers it with a post.decision that names post.ask_merge; an unknown ask has no buttons"
  echo "PASS talk action: the question shows the pull request and its commit, and the decision names them and its time; Revoke adds a second decision and ends the buttons; with no action there is no Approve, and Refuse stores the reason"

  if [ -n "${PARLEY_BIN:-}" ]; then talk_parley; else echo "SKIP talk parley, talk gate: PARLEY_BIN is not set"; fi
  talk_kinds

  # the admin ends it
  gw "$te" DELETE "/v1/slack/people/$E_USER"; expect 204 "remove the connection"
  says_to "$E_USER" "after the end $RUN" "$root" ",,"
  echo "PASS talk: an admin ended the connection, and the same reply addresses nobody"
}

# talk_parley: ask, click and check with the true parley. It is a part of
# step_talk and uses its names (te, click, q_ts): the person has Talk, Approve,
# Instruct and Merge, and not Release.
talk_parley() {
  local seat out url yes no forged
  mkdir -p "$STATE/gw/parley-$RUN"
  PARLEY_CHANNEL=$(gwadmin conversation "$E" "$E_GEN")
  dir "$te" POST /api/v1/tenant/members "{\"username\":\"parley-$RUN\",\"kind\":\"agent\",\"create_only\":true}"
  case "$HTTP_CODE" in 200|201) ;; *) fail "adding the seat of parley: HTTP $HTTP_CODE $HTTP_BODY" ;; esac
  seat=$(jq -r .username <<<"$HTTP_BODY")
  gwadmin grant "$E" "$E_GEN" "$seat" >/dev/null
  dir "$te" POST /api/v1/tenant/enroll-tokens "{\"username\":\"$seat\",\"caps\":[\"read\",\"write\"]}"
  expect 200 "minting the enrollment of $seat"
  url=$(jq -r .enroll_url <<<"$HTTP_BODY")
  parley enroll "$url" >/dev/null || fail "parley enroll failed"
  parley join "$PARLEY_CHANNEL" --as "asker-$RUN" >/dev/null || fail "parley join failed"
  parley gateway | grep -qF "$(bridge "$E")" || fail "parley join did not pin $(bridge "$E"): $(parley gateway)"

  # parley_asks <kind> <text> [action]: post the question; sets ASKED (its event id) and q_ts (its message in Slack)
  asked_ts() { slack_get oauthco "/control/messages?channel=$E_CH_GEN" | jq -r --arg t "$1" '[.messages[] | select((.text // "") | contains($t))][0].ts // ""'; }
  has_asked() { [ -n "$(asked_ts "$1")" ]; }
  parley_asks() {
    out=$(parley post "$PARLEY_CHANNEL" --kind "$1" --text "$2" ${3:+--action "$3"}) || fail "parley post --kind $1 failed: $out"
    ASKED=$(sed -n 's/.*(event \([0-9A-Z]*\)).*/\1/p' <<<"$out" | head -n 1)
    [ "${#ASKED}" = 26 ] || fail "no event id in: $out"
    wait_until 60 "the question of parley in Slack" has_asked "$2"
    q_ts=$(asked_ts "$2")
  }
  # Only decisions count: the gate of parley also answers the question, with a post.status that says the approval was used.
  answers_to() { rows_q "$E" "$E_GEN" '[.[] | select((.reply_to // "") == "'"$1"'" and (.kind == "post.decision" or .kind == "post.answer"))] | length'; }
  used_notes() { rows_q "$E" "$E_GEN" '[.[] | select((.reply_to // "") == "'"$1"'" and .kind == "post.status" and (c|.used_approval) == "'"$1"'")] | length'; }
  has_answer() { [ "$(answers_to "$1")" -ge 1 ]; }

  local head=543b7a1c0d9e8f7a6b5c4d3e2f1a0b9c8d7e6f50 wrong=0000000000000000000000000000000000000001
  local merge="gh pr merge 44 -R acme/app --squash --match-head-commit $head"
  parley_asks ask_merge "parley asks to merge $RUN" "repo=acme/app,pr=44,head=$head"; yes=$ASKED
  parley_check 2 "no answer with the gateway's stamp (0 without" "before the click" "$yes" --needs merge
  gate_check 1 "not approved: no proof" "the merge before the click" "$yes" "$merge"
  out=$(click "$E_USER" Approve); [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "a click was answered $(jq -c . <<<"$out")"
  wait_until 60 "the answer to the question of parley" has_answer "$yes"
  parley_check 0 "(needs merge)" "after Approve" "$yes" --needs merge
  parley_check 2 "use --needs merge" "a yes for a merge, with no --needs" "$yes"
  parley_check 2 "needs merge, not release" "a yes for a merge, for a release" "$yes" --needs release
  gate_check 1 "the approval is for PR 44, not PR 46" "another pull request" "$yes" "${merge/44/46}"
  gate_check 1 "the approval is for repo acme/app" "another repository" "$yes" "${merge/acme\/app/acme/web}"
  gate_check 1 "the head commit is not the approved head" "another commit" "$yes" "${merge/$head/$wrong}"
  gate_check 1 "not approved: no proof" "a release with the approval of a merge" "$yes" "gh release create v1.2.3 -R acme/app --target $head"
  PARLEY_SESSION=44444444-dddd-4ddd-8ddd-000000000005 gate_check 1 "posted by another session" "the merge in another session" "$yes" "$merge"
  gate_check 0 "approved merge" "the merge that the person approved" "$yes" "$merge"
  gate_check 1 "used before" "the same merge a second time" "$yes" "$merge"
  [ "$(used_notes "$yes")" = 1 ] || fail "the gate wrote $(used_notes "$yes") notes that the approval was used, want 1"
  out=$(click "$E_USER" Revoke); [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "a click was answered $(jq -c . <<<"$out")"
  two_answers() { [ "$(answers_to "$yes")" = 2 ]; }
  wait_until 60 "the revocation of the approval of parley" two_answers
  parley_check 1 "revoked: " "after Revoke" "$yes" --needs merge
  gate_check 1 "not approved: revoked" "the merge after Revoke" "$yes" "$merge"

  parley_asks ask_merge "parley asks to merge again $RUN" "repo=acme/app,pr=45,head=$head"; no=$ASKED
  refuse ""
  wait_until 60 "the refusal to the question of parley" has_answer "$no"
  parley_check 1 "refused: " "after Refuse" "$no" --needs merge
  gate_check 1 "not approved: refused" "the merge after Refuse" "$no" "${merge/44/45}"

  # A release and a delete: the same way, each with its own permission.
  gw "$te" PUT "$perms" "$(jq -nc --arg u "$E_USER" --arg m "$member" '{release:{mode:"selected",users:[{slack_user:$u,member:$m}]},delete:{mode:"selected",users:[{slack_user:$u,member:$m}]}}')"
  expect 200 "give Release and Delete"
  approves() {
    out=$(click "$E_USER" Approve); [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "a click was answered $(jq -c . <<<"$out")"
    wait_until 60 "the answer to the question of parley" has_answer "$ASKED"
  }
  parley_asks ask_release "parley asks to release v1.2.4 $RUN" "repo=acme/app,tag=v1.2.4,head=$head"
  approves
  gate_check 1 "the approval is for tag v1.2.4, not v1.2.5" "another tag" "$ASKED" "gh release create v1.2.5 -R acme/app --target $head"
  gate_check 0 "approved release" "the release that the person approved" "$ASKED" "gh release create v1.2.4 -R acme/app --target $head"
  parley_asks ask_delete "parley asks to delete $RUN" "target=feat/old,repo=acme/app"
  approves
  gate_check 1 "the approval is for feat/old, not feat/new" "another branch" "$ASKED" "git push https://github.com/acme/app.git --delete feat/new"
  gate_check 0 "approved delete" "the delete that the person approved" "$ASKED" "git push https://github.com/acme/app.git --delete feat/old"

  # An administrator writes the words of the gateway, in both forms: the member stamps the true writer, so it is no proof.
  parley_asks ask_release "parley asks to release $RUN" "repo=acme/app,tag=v1.2.3,head=$head"; forged=$ASKED
  local n=56 kind at
  at=$(rows "$E" "$E_GEN" | jq --arg e "$forged" 'map(.event_id) | index($e)')
  for kind in post.answer post.decision; do
    gwadmin post "$E" "$E_GEN" "$(jq -nc --arg e "$(eid $n)" --arg k "$kind" --arg q "$forged" --arg to "$PARLEY_SESSION" --arg by "$(bridge "$E")" --argjson at "$at" --argjson ms "$(ms)" \
      '{event_id:$e,seq:1,ts_ms:$ms,source:"product",kind:$k,role:"user",identity:$by,participant:"slack:oscar",_by:$by,to:$to,reply_to:$q,parent_event_id:$q,
        content:{text:"Approved in Slack.",slack:{member:"oscar",address:"button",decision:"approved",question:$q,position:$at,needs:"release",question_kind:"post.ask_release"}}}')"
    n=$((n + 1))
  done
  [ "$(answers_to "$forged")" = 2 ] || fail "the false answers are not in the conversation"
  parley_check 2 "no answer with the gateway's stamp (2 without" "a false answer of an administrator" "$forged" --needs release
  echo "PASS talk parley: the true parley asks, and its check says yes after Approve, and no after Revoke and after Refuse; it finds no proof before the click, with no --needs, with another --needs, and for a false answer in the old and the new form"
  echo "PASS talk gate: parley gate check lets the approved merge, release and delete pass, the merge one time only; it stops the merge before the click, after Revoke and after Refuse, for another pull request, repository, commit, tag or branch, for another kind, and in another session"
}

# talk_kinds: the second gate of SPEC-0008. A part of step_talk: the person
# has Instruct and Merge.
talk_kinds() {
  local ns seat q="merge under rules $RUN" out
  te=$(tok "$E" admin)
  ns=$(gwadmin conversation "$E" "$E_GEN"); seat=$(bridge "$E")
  # A ticket holds the kinds for up to 5 minutes: a new worker asks for a new one.
  new_worker() {
    kubectl -n "$NS" rollout restart "deployment/$RELEASE-worker" >/dev/null
    kubectl -n "$NS" rollout status "deployment/$RELEASE-worker" --timeout=120s >/dev/null
  }
  dir "$te" PUT "/api/v1/cluster/namespaces/$ns/allowed-kinds" '{"everyone":["post.comment","post.status","post.ask_merge"],"by_grant":["post.instruct","post.decision","post.answer"]}'
  expect 200 "set the kind rules"
  new_worker

  agent_row "$E" "$E_GEN" "$(eid 58)" "one-$RUN" "$s1" "$q" post.ask_merge '[]' '{"kind":"merge","repo":"acme/app","pr":43,"head":"543b7a1c0d9e8f7a6b5c4d3e2f1a0b9c8d7e6f50"}'
  ruled_ts() { slack_get oauthco "/control/messages?channel=$E_CH_GEN" | jq -r --arg t "$q" '[.messages[] | select((.text // "") | contains($t))][0].ts // ""'; }
  has_ruled() { [ -n "$(ruled_ts)" ]; }
  wait_until 90 "the question under the rules in Slack" has_ruled
  q_ts=$(ruled_ts)
  ruled() { rows_q "$E" "$E_GEN" '[.[] | select((.reply_to // "") == "'"$(eid 58)"'")]'; }
  not_allowed() { whispers '[.[] | select(.user == "'"$E_USER"'" and (.text | contains("does not allow this action")))] | length'; }
  out=$(click "$E_USER" Approve); [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "a click was answered $(jq -c . <<<"$out")"
  one_note() { [ "$(not_allowed)" = 1 ]; }
  wait_until 60 "the private note for the click" one_note
  slack_says "$E_USER" "@one-$RUN do it under rules $RUN" ""
  two_notes() { [ "$(not_allowed)" = 2 ]; }
  wait_until 60 "the private note for the instruction" two_notes
  sleep 10 # a click that was tried again would say it again
  [ "$(not_allowed)" = 2 ] || fail "the gateway tried a refused post again: $(not_allowed) notes"
  [ "$(psql "SELECT count(*) FROM inbox")" = 0 ] || fail "a refused click is still in the inbox"
  [ "$(ruled | jq length)" = 0 ] || fail "the rules let a decision through: $(ruled)"
  rows_ok "$E" "$E_GEN" '[.[] | select((c|.text // "") | contains("do it under rules '"$RUN"'"))] | length == 0' || fail "the rules let an instruction through"

  dir "$te" POST /api/v1/tenant/grants "$(jq -nc --arg u "$seat" --arg n "$ns" '{username:$u,namespace:$n,access:"write",kinds:["post.instruct","post.decision","post.answer"]}')"
  expect 200 "give the seat of the gateway its kinds"
  new_worker
  out=$(click "$E_USER" Approve); [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "a click was answered $(jq -c . <<<"$out")"
  has_ruled_answer() { [ "$(rows_q "$E" "$E_GEN" '[.[] | select((.reply_to // "") == "'"$(eid 58)"'") | [.kind, ._by, (c|.slack.decision)] | join(",")] | join(";")')" = "post.decision,$seat,approved" ]; }
  wait_until 90 "the decision after the grant" has_ruled_answer
  slack_says "$E_USER" "@one-$RUN do it with the grant $RUN" ""
  instructed() { rows_ok "$E" "$E_GEN" '[.[] | select((c|.text // "") | contains("do it with the grant '"$RUN"'")) | select(.kind == "post.instruct" and .to == "'"$s1"'" and (c|.slack.right) == "instruct")] | length == 1'; }
  wait_until 60 "the post.instruct" instructed

  dir "$te" DELETE "/api/v1/cluster/namespaces/$ns/allowed-kinds"
  case "$HTTP_CODE" in 200|204) ;; *) fail "remove the kind rules: HTTP $HTTP_CODE $HTTP_BODY" ;; esac
  new_worker
  echo "PASS talk kinds: with kind rules and no kinds for the gateway, a click and an instruction store nothing, each gives one private note and is not tried again; with the kinds, the click is a post.decision and the message is a post.instruct"
}

# ---- socket: /statefs, its form and the buttons of an org with its own Slack app ------------------------------------
# on_socket <path> <json object>: a control call whose command, form or click goes on the Socket Mode connection.
on_socket() { slack_post globex "$1" "$(jq -c '. + {via:"socket"}' <<<"$2")"; }
step_socket() {
  guard
  ensure_fake
  say "socket: /statefs, its form and the buttons for org $B, which has its own Slack app"
  local tb out code member s=33333333-cccc-4ccc-8ccc-000000000003 perms="/v1/slack/links/$B_OPS/permissions" q_ts
  tb=$(tok "$B" admin)
  b_cmd() { on_socket /control/command "$(jq -nc --arg u "$B_USER" --arg c "$B_CH_OPS" --arg t "$1" '{user:$u,channel:$c,text:$t}')"; }
  agent_row "$B" "$B_OPS" "$(eid 61)" "ops-$RUN" "$s" "agent ops is here $RUN"
  b_posted() { [ "$(posted_q globex '[.[] | select((.text // "") | contains("'"$1"'"))] | length')" = 1 ]; }
  wait_until 60 "the agent's post in Slack" b_posted "agent ops is here $RUN"

  out=$(b_cmd ask); [ "$(jq -r .status <<<"$out")" = 200 ] || fail "/statefs on the socket got no ack: $out"
  jq -r .body <<<"$out" | grep -q '/statefs connect' || fail "a person who is not connected was answered $out"
  out=$(b_cmd connect)
  code=$(jq -r '.body | fromjson | .text' <<<"$out" | sed -n 's/.*#code=\([A-Za-z0-9_-]*\).*/\1/p')
  [ "${#code}" = 43 ] || fail "no code in the answer of /statefs connect: $out"
  gw "$tb" POST /v1/slack/people "{\"code\":\"$code\"}"; expect 200 "connect"
  member=$(jq -r .member <<<"$HTTP_BODY")
  gw "$tb" PUT "$perms" "$(jq -nc --arg u "$B_USER" --arg m "$member" '{talk:{mode:"selected",users:[{slack_user:$u,member:$m}]},approve:{mode:"selected",users:[{slack_user:$u,member:$m}]}}')"
  expect 200 "give Talk and Approve"
  echo "PASS socket connect: /statefs connect is answered on the socket, and $B_USER is $member"

  b_listed() { b_cmd agents | jq -r .body | grep -q "ops-$RUN"; }
  wait_until 60 "the agent in /statefs agents" b_listed
  out=$(b_cmd "ask ops-$RUN"); [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "/statefs ask was answered $out"
  out=$(on_socket /control/form "$(jq -nc --arg u "$B_USER" --arg a "ops-$RUN" '{user:$u,agent:$a,text:" "}')")
  jq -r .body <<<"$out" | grep -q '"response_action":"errors"' || fail "an empty question was answered $out"
  out=$(on_socket /control/form "$(jq -nc --arg u "$B_USER" --arg a "ops-$RUN" --arg t "asked on the socket $RUN" '{user:$u,agent:$a,text:$t}')")
  [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "the form was answered $out"
  b_asked() { rows_ok "$B" "$B_OPS" '[.[] | select((c|.text) == "asked on the socket '"$RUN"'" and .to == "'"$s"'")] | length == 1'; }
  wait_until 60 "the question for the agent" b_asked
  # the same command, signed by the statefs Slack app, is for another app's workspace
  out=$(slack_post globex /control/command "$(jq -nc --arg u "$B_USER" --arg c "$B_CH_OPS" '{user:$u,channel:$c,text:"ask"}')")
  jq -r .body <<<"$out" | grep -q 'another Slack app' || fail "the statefs app opened a form in a workspace with its own app: $out"
  echo "PASS socket ask: the form keeps an empty question open with a reason; a sent question is one post to the agent; the statefs Slack app cannot ask there"

  agent_row "$B" "$B_OPS" "$(eid 62)" "ops-$RUN" "$s" "may I restart $RUN" post.question '["approve"]'
  q_ts() { slack_get globex "/control/messages?channel=$B_CH_OPS" | jq -r '[.messages[] | select((.text // "") | contains("may I restart '"$RUN"'"))][0].ts // ""'; }
  b_has_q() { [ -n "$(q_ts)" ]; }
  wait_until 60 "the question in Slack" b_has_q
  out=$(on_socket /control/click "$(jq -nc --arg u "$B_USER" --arg c "$B_CH_OPS" --arg ts "$(q_ts)" '{user:$u,button:"Approve",channel:$c,ts:$ts}')")
  [ "$(jq -r '[.status, .body] | join(",")' <<<"$out")" = "200," ] || fail "the click was answered $out"
  b_answered() { rows_ok "$B" "$B_OPS" '[.[] | select((.reply_to // "") == "'"$(eid 62)"'" and .kind == "post.answer" and (c|.slack.decision) == "approved" and .to == "'"$s"'")] | length == 1'; }
  wait_until 60 "the answer to the agent" b_answered
  [ "$(psql "SELECT count(*) FROM inbox")" = 0 ] || fail "a question or a click is still in the inbox"
  gw "$tb" DELETE "/v1/slack/people/$B_USER"; expect 204 "remove the connection"
  echo "PASS socket: for an org with its own Slack app, connect, ask and approve work on the Socket Mode connection, and the inbox is empty"
}

step_oauth-mirror() {
  guard
  ensure_fake
  say "oauth-mirror: v1's mirroring for org $E, out and in (in is over HTTPS events)"
  VIA_HTTP=1 mirror_org "$E" oauthco "$E_GEN" "$E_CH_GEN" "$E_USER" oscar 31
  # app_uninstalled arrives over HTTPS and goes through the inbox like a message
  local out te
  te=$(tok "$E" admin)
  out=$(slack_post oauthco /control/event '{"kind":"app_uninstalled"}')
  [ "$(jq -r .status <<<"$out")" = 200 ] || fail "app_uninstalled was answered $(jq -c . <<<"$out")"
  e_disconnected() { gw "$(tok "$E" admin)" GET /v1/slack; [ "$(jq -r '[.connected, .state] | join(",")' <<<"$HTTP_BODY")" = "false,disconnected" ]; }
  wait_until 60 "org $E to be marked disconnected" e_disconnected
  wait_until 60 "no bridge" orgs_are 0
  [ "$(psql "SELECT count(*) FROM inbox")" = 0 ] || fail "the inbox is not empty"
  # no secret of the Slack app, and no state, in any log of the gateway
  local pod logs
  logs=""
  for pod in $(kubectl -n "$NS" get pods -l app.kubernetes.io/name=statefs-slack-gateway -o name | grep -v postgres); do
    logs+=$(kubectl -n "$NS" logs "$pod" --tail=5000 2>&1)
  done
  grep -qF "$(cat "$STATE/gw/slack-client-secret")" <<<"$logs" && fail "the client secret of the Slack app is in a log of the gateway"
  grep -qF "$(cat "$STATE/gw/slack-signing-secret")" <<<"$logs" && fail "the signing secret of the Slack app is in a log of the gateway"
  grep -Eq 'xoxb-|xapp-|en_[A-Za-z0-9]{8}' <<<"$logs" && fail "a token is in a log of the gateway"
  # leave no record of org E behind: a second run starts as the first did
  gw "$te" DELETE /v1/slack; expect 204 "delete the record of $E"
  [ "$(psql "SELECT count(*) FROM orgs WHERE tenant_slug = '$E'")" = 0 ] || fail "the record of $E is still in Postgres"
  echo "PASS oauth-mirror: out and in both work for org $E (in over signed HTTPS events); app_uninstalled over HTTPS marked it disconnected and stopped its bridge; no secret of the Slack app is in a log"
}

# ---- logs: what a failed run needs ---------------------------------------------------------------------------------------------
step_logs() {
  guard
  local dir="${GW_E2E_LOGS:-test/e2e/logs}" ns pod
  say "logs into $dir"
  mkdir -p "$dir"
  kubectl get pods -A -o wide > "$dir/pods.txt" 2>&1 || true
  kubectl get events -A --sort-by=.lastTimestamp > "$dir/events.txt" 2>&1 || true
  for ns in "$NS" "$FAKE_NS" ingress-nginx default; do
    for pod in $(kubectl -n "$ns" get pods -o name 2>/dev/null); do
      kubectl -n "$ns" logs "$pod" --all-containers --prefix --tail=2000 > "$dir/$ns-${pod#pod/}.log" 2>&1 || true
    done
  done
  # statefs's S3 stand-in sometimes never gets ready: what its bucket loop does, and what the store says to it.
  { kubectl -n default exec deploy/s3 -c mkbucket -- ps -o pid,etime,args
    kubectl -n default exec deploy/s3 -c mkbucket -- sh -c 'echo s3.bucket.list | timeout 20 weed shell -master=localhost:9333'
    kubectl -n default logs group-a-0 --previous --tail=50
  } > "$dir/s3-stand-in.txt" 2>&1 || true
  helm -n "$NS" status "$RELEASE" > "$dir/helm-status.txt" 2>&1 || true
}

step_down() {
  say "delete the kind cluster $NAME"
  make -C "$STATEFS_DIR" down NAME="$NAME"
}

STEPS="${*:-up dns image fake tenants chart connect selfservice reconnect mirror isolation socket revoke disconnect uninstall oauth oauth-guard events talk oauth-mirror}"
for step in $STEPS; do
  case "$step" in
    up|dns|image|fake|tenants|chart|connect|selfservice|reconnect|mirror|isolation|socket|revoke|disconnect|uninstall|oauth|events|talk|logs|down) "step_$step" ;;
    oauth-mirror) step_oauth-mirror ;;
    oauth-guard) step_oauth-guard ;;
    *) fail "unknown step $step" ;;
  esac
done
case " $STEPS " in *" oauth-mirror "*) printf '\nPASS: every step\n' ;; esac
