#!/usr/bin/env bash
# run.sh: the kind end to end of SPEC §9. It brings up statefs on its own
# kind cluster (the statefs repo's `make install`), the fake Slack
# (test/fakeslack) in the same cluster, and installs the bridge with its
# Helm chart (deploy/chart), the bridge image built from this checkout.
# Then it proves:
#
#   out      a parley-shaped post.report appended to the conversation shows
#            up in the fake Slack channel under the author's handle, with
#            the "report" label
#   in       a message in the fake Slack becomes a post.comment with
#            participant slack:<name> and identity slack:<user id>,
#            the three tags, and no to, cc, reply_to or thread
#   thread   a Slack reply in the thread of a mirrored post becomes a post
#            with no reply_to and the parent's id in content.slack.in_reply_to;
#            a post that replies to a Slack-born post goes into that Slack
#            thread
#   delete   deleting a mirrored Slack message appends the withdraws status row
#   kinds    a post.claim stays out of Slack on a default link
#   echo     after all that, one Slack message per post and one row per
#            Slack message, and no event id twice
#   shared   a link to a channel shared with another workspace is refused,
#            and the others run
#   restart  the bridge is stopped, both sides get new messages, and it is
#            started: everything arrives once, in order
#   busy     40 posts are mirrored (40 thread roots), the bridge is stopped,
#            a reply is written in one of those threads and a top-level
#            message besides; after the start catch-up finishes, carries
#            both, and reads replies only of threads that have replies
#   revoke   the grant of one conversation is taken away: that link stops
#            and the other goes on
#
#   STATEFS_DIR=../statefs test/e2e/run.sh                 # every step but down
#   STATEFS_DIR=../statefs test/e2e/run.sh out in thread   # some steps
#   STATEFS_DIR=../statefs test/e2e/run.sh down            # delete the cluster
#
# Steps: up dns image fake identity chart out in thread delete kinds echo
# shared restart busy revoke (in that order), and logs (for a failed run) and
# down. The scenario steps share the cluster's state: run them in order.
#
# SAFETY. This script never reads ~/.kube/config or the KUBECONFIG of the
# shell. Every kubectl and helm call goes through the wrappers below,
# pinned to the demo's own kubeconfig file AND its context by name, and the
# guard refuses any server that is not on 127.0.0.1 (a kind cluster). It
# uses only the fake Slack and made-up tokens, and calls no real service.
set -euo pipefail
cd "$(dirname "$0")/../.."
unset KUBECONFIG

: "${STATEFS_DIR:?set STATEFS_DIR to a statefs checkout (it brings statefs up on kind)}"
STATEFS_DIR=$(cd "$STATEFS_DIR" && pwd)
NAME="${SS_E2E_NAME:-ss-e2e}"
PORT="${SS_E2E_PORT:-8493}"
case "$NAME" in ""|*[!a-z0-9-]*) echo "SS_E2E_NAME must be lowercase letters, digits and dashes" >&2; exit 1 ;; esac
case "$PORT" in ""|*[!0-9]*) echo "SS_E2E_PORT must be a port number" >&2; exit 1 ;; esac

STATE="$STATEFS_DIR/.statefs/$NAME"
KCFG="$STATE/kubeconfig"
CTX="kind-$NAME"
NS=statefs-slack          # the chart's namespace
FAKE_NS=slack-e2e         # the fake Slack's
RELEASE=ss
IDENTITY=slack-e2e        # the bridge's statefs service identity
TAGFILE="$STATE/ss-image-tag"
RUNFILE="$STATE/ss-run"
# The conversations of one run carry its id, so a second run on the same
# cluster starts from empty conversations (the image step makes the id).
names() {
  RUN=$(cat "$RUNFILE" 2>/dev/null || echo 0)
  TALK=e2e-talk-$RUN
  TWO=e2e-two-$RUN
  SHARED=e2e-shared-$RUN
}
names
CH_TALK=C0E2ETALK
CH_TWO=C0E2ETWO
CH_SHARED=C0E2ESHARED     # a channel shared with another workspace (Slack Connect)
USER_DANA=U07DANA
TEAM=T0FAKE
TOKENS=statefs-slack-tokens
ENROLL_SECRET=statefs-slack-enroll
IDENTITY_SECRET=statefs-slack-identity
FAKE_PORT=18494           # local ports of the port-forwards
METRICS_PORT=18495
PY="$STATE/venv/bin/python"

say() { printf '\n== %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
kubectl() { command kubectl --kubeconfig "$KCFG" --context "$CTX" "$@"; }
helm() { command helm --kubeconfig "$KCFG" --kube-context "$CTX" "$@"; }
# HOME is the rig's: the client would sign in with the identity file of the person who runs this.
admin() { HOME="$STATE" "$PY" -I test/e2e/admin.py "$STATE" "$PORT" "$@"; }

# guard: the kubeconfig is the demo's, its context is kind-<name>, and its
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

# ---- JSON helpers -----------------------------------------------------------
# The member's read path can hand back content as JSON text and tags as a
# string; these jq functions read both.
JQDEFS='def c: (.content | if type == "string" then (fromjson? // {}) else (. // {}) end);
def tg: (.tags | if type == "string" then split(",") else (. // []) end);
def talk: ["post.question","post.answer","post.comment","post.report","post.artifact","post.status"];'

# rows <conversation>: every row as a JSON array.
rows() { admin rows "$1" | jq -s . ; }
# rows_q <conversation> <jq filter on the array>: the filter's result.
rows_q() { rows "$1" | jq -r "$JQDEFS $2"; }
# rows_ok <conversation> <jq filter>: true when the filter is true.
rows_ok() { [ "$(rows_q "$1" "$2")" = true ]; }

ms() { echo $(( $(date +%s) * 1000 )); }
# eid <n>: an event id of this run (a valid-looking ULID).
RUNID=$(date +%H%M%S)
eid() { printf '01J6E2E%s%013d' "${RUNID:0:6}" "$1" | cut -c1-26; }

# post_row <conversation> <event id> <kind> <text> [extra json fields]
post_row() {
  local extra=${5:-}
  [ -z "$extra" ] || extra=",$extra"
  admin post "$1" "{\"event_id\":\"$2\",\"seq\":1,\"ts_ms\":$(ms),\"source\":\"claude-code\",\"kind\":\"$3\",\"role\":\"assistant\",\"identity\":\"alice\",\"participant\":\"reporter\",\"content\":{\"text\":\"$4\"}$extra}"
}

# ---- the fake Slack: a port-forward and its control API -----------------------
PF_PID=""
fake_up() { curl -fsS "localhost:$FAKE_PORT/control/stats" >/dev/null 2>&1; }
ensure_fake() {
  fake_up && return 0
  guard
  kubectl -n "$FAKE_NS" port-forward svc/fakeslack "$FAKE_PORT:8080" >/dev/null 2>&1 &
  PF_PID=$!
  wait_until 30 "the fake Slack's port-forward" fake_up
}
cleanup() { [ -z "$PF_PID" ] || { kill "$PF_PID" 2>/dev/null || true; wait "$PF_PID" 2>/dev/null || true; }; }
trap cleanup EXIT
slack_get() { curl -fsS "localhost:$FAKE_PORT$1"; }
slack_post() {
  local body=${2:-}
  [ -n "$body" ] || body='{}'
  curl -fsS -X POST -H 'Content-Type: application/json' -d "$body" "localhost:$FAKE_PORT$1"
}
# slack_ok <path> <jq filter>: true when the filter of the JSON at path is true.
slack_ok() { [ "$(slack_get "$1" | jq -r "$2")" = true ]; }
# posted: what the bot posted, as a JSON array.
posted_q() { slack_get /control/posted | jq -r ".messages | $1"; }

# ---- the bridge's metrics, by a port-forward of its Service ---------------------
metrics() {
  local pf value
  kubectl -n "$NS" port-forward "svc/$RELEASE" "$METRICS_PORT:8080" >/dev/null 2>&1 &
  pf=$!
  for _ in $(seq 20); do curl -fsS "localhost:$METRICS_PORT/healthz" >/dev/null 2>&1 && break; sleep 1; done
  value=$(curl -fsS "localhost:$METRICS_PORT/metrics" 2>/dev/null || true)
  kill "$pf" 2>/dev/null || true; wait "$pf" 2>/dev/null || true
  printf '%s\n' "$value"
}
running_links() { metrics | awk '$1 == "statefs_slack_links_running" { print $2 }'; }
links_are() { [ "$(running_links)" = "$1" ]; }

# ---- up: statefs on kind (the statefs repo's make install) -------------------------
# make install builds and tags statefs's :dev images in the shared Docker,
# so it runs under the lock the other statefs kind drills take.
step_up() {
  say "statefs on kind ($NAME, port $PORT)"
  # The lock that every statefs kind rig takes: one make install at a time.
  local lock="${STATEFS_E2E_LOCK:-/tmp/statefs-e2e.lock}"
  until mkdir "$lock" 2>/dev/null; do echo "waiting for $lock"; sleep 10; done
  trap 'rmdir "${STATEFS_E2E_LOCK:-/tmp/statefs-e2e.lock}" 2>/dev/null || true; cleanup' EXIT
  make -C "$STATEFS_DIR" install NAME="$NAME" PORT="$PORT"
  rmdir "$lock"; trap cleanup EXIT
}

# ---- dns: the demo's public names inside the cluster ---------------------------------
# The enrollment URL and the member URLs name *.statefs.localhost:<port>.
# Inside the cluster those must reach the ingress controller: CoreDNS
# rewrites the names to its Service, and the Service also listens on
# <port>. This changes only this kind cluster.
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

# ---- image: the bridge and the fake Slack from this checkout ----------------------------
step_image() {
  guard
  local tag="e2e-$(date +%s)"
  say "images statefs-slack:$tag and fakeslack:$tag"
  docker build -q -t "statefs-slack:$tag" . >/dev/null
  docker build -q -t "fakeslack:$tag" -f test/fakeslack/Dockerfile . >/dev/null
  kind load docker-image "statefs-slack:$tag" "fakeslack:$tag" --name "$NAME" >/dev/null
  echo "$tag" > "$TAGFILE"
  date +%H%M%S > "$RUNFILE"
  names
}
tag() { cat "$TAGFILE" 2>/dev/null || fail "no image built yet: run the image step"; }

# ---- fake: the fake Slack, its channels and its people --------------------------------------
step_fake() {
  guard
  say "fake Slack in $FAKE_NS"
  sed "s#__IMAGE__#fakeslack:$(tag)#" test/e2e/fakeslack.yaml | kubectl apply -f - >/dev/null
  kubectl -n "$FAKE_NS" rollout status deployment/fakeslack --timeout=120s >/dev/null
  ensure_fake
  slack_post /control/channel "{\"id\":\"$CH_TALK\",\"name\":\"talk\",\"is_member\":true}" >/dev/null
  slack_post /control/channel "{\"id\":\"$CH_TWO\",\"name\":\"two\",\"is_member\":true}" >/dev/null
  slack_post /control/channel "{\"id\":\"$CH_SHARED\",\"name\":\"partner\",\"is_ext_shared\":true,\"is_member\":true}" >/dev/null
  slack_post /control/user "{\"id\":\"$USER_DANA\",\"name\":\"dana\",\"real_name\":\"Dana Fox\",\"display_name\":\"dana\"}" >/dev/null
  echo "channels $CH_TALK, $CH_TWO and the shared $CH_SHARED; user $USER_DANA"
}

# ---- identity: the service identity, the conversations, the grants ---------------------------
enroll_secret() {
  local url
  url=$(admin mint "$IDENTITY")
  kubectl -n "$NS" delete secret "$ENROLL_SECRET" --ignore-not-found >/dev/null
  kubectl -n "$NS" create secret generic "$ENROLL_SECRET" --from-literal=url="$url" >/dev/null
}

step_identity() {
  guard
  say "service identity $IDENTITY, conversations and grants"
  admin member "$IDENTITY"
  kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  local c
  for c in "$TALK" "$TWO" "$SHARED"; do admin conversation "$c" >/dev/null; done
  # The owner's grant makes a conversation public (SPEC §5 step 3). The
  # shared channel's conversation is granted too: the refusal there is the
  # channel's.
  for c in "$TALK" "$TWO" "$SHARED"; do admin grant "$c" "$IDENTITY"; done
  # Made-up tokens: the fake Slack checks only their prefix.
  kubectl -n "$NS" create secret generic "$TOKENS" --from-literal=SLACK_BOT_TOKEN=xoxb-test --from-literal=SLACK_APP_TOKEN=xapp-test \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl -n "$NS" get secret "$IDENTITY_SECRET" >/dev/null 2>&1 && { echo "already enrolled"; return 0; }
  enroll_secret
}

# ---- chart: the bridge, installed with its chart --------------------------------------------
step_chart() {
  guard
  say "chart: the bridge (1 replica, Recreate; the enroll Job runs first)"
  helm upgrade --install "$RELEASE" deploy/chart -n "$NS" --wait --timeout 5m \
    --set statefs.directory="http://directory.statefs.localhost:$PORT" \
    --set statefs.username="$IDENTITY" \
    --set "links[0].conversation=$TALK" --set "links[0].channel=$CH_TALK" \
    --set "links[1].conversation=$TWO" --set "links[1].channel=$CH_TWO" \
    --set "links[2].conversation=$SHARED" --set "links[2].channel=$CH_SHARED" \
    --set image.repository=statefs-slack --set image.tag="$(tag)" --set image.pullPolicy=Never \
    -f test/e2e/values-kind.yaml
  kubectl -n "$NS" delete secret "$ENROLL_SECRET" --ignore-not-found >/dev/null
  kubectl -n "$NS" rollout status "deployment/$RELEASE" --timeout=120s >/dev/null
  wait_until 60 "two links running" links_are 2
  echo "bridge ready: 2 links run (the shared channel's is refused)"
}

# ---- out ----------------------------------------------------------------------------------------
REPORT_ID="" REPORT_TS=""
step_out() {
  guard
  ensure_fake
  REPORT_ID=$(eid 1)
  say "out: a post.report in $TALK"
  post_row "$TALK" "$REPORT_ID" post.report "3 conversations, 0 failures" '"tags":["nightly"]'
  has_report() { slack_ok /control/posted '[.messages[] | select(.username == "reporter (alice)" and .blocks[0].elements[0].text == "report" and (.blocks[1].text | test("3 conversations")))] | length == 1'; }
  wait_until 60 "the report in Slack" has_report
  REPORT_TS=$(posted_q '[.[] | select(.username == "reporter (alice)")][0].ts')
  [ "$(posted_q '[.[] | select(.username == "reporter (alice)")][0].icon_emoji')" = ":robot_face:" ] || fail "the agent's icon"
  echo "PASS out: $CH_TALK shows a message from reporter with the label report (ts $REPORT_TS)"
}
# The scenario steps share two values; read them again when run alone.
load_report() {
  REPORT_ID=$(rows_q "$TALK" '[.[] | select(.kind == "post.report")][0].event_id')
  REPORT_TS=$(posted_q '[.[] | select(.username == "reporter (alice)")][0].ts')
  [ -n "$REPORT_ID" ] && [ "$REPORT_TS" != null ] || fail "no report yet: run the out step first"
}

# ---- in -------------------------------------------------------------------------------------------
step_in() {
  guard
  ensure_fake
  say "in: a message from Slack"
  slack_post /control/say "{\"channel\":\"$CH_TALK\",\"user\":\"$USER_DANA\",\"text\":\"Does this cover S3?\"}" >/dev/null
  has_row() { rows_ok "$TALK" '[.[] | select((c|.text) == "Does this cover S3?")] | length == 1'; }
  wait_until 60 "the message as a post" has_row
  local ok
  ok=$(rows_q "$TALK" '[.[] | select((c|.text) == "Does this cover S3?")][0] |
    (.kind == "post.comment" and .participant == "slack:dana" and .identity == "slack:'"$USER_DANA"'" and (c|.slack.name) == "dana" and (c|.slack.user) == "'"$USER_DANA"'"
     and (tg | index("bridge") != null and index("slack") != null and index("external") != null)
     and ((.to // "") == "") and ((.cc // []) | length == 0) and ((.reply_to // "") == "") and ((.thread // "") == "")
     and ._by == "'"$IDENTITY"'" and .source == "statefs-slack")')
  [ "$ok" = true ] || fail "the post of the Slack message is wrong: $(rows_q "$TALK" '[.[] | select((c|.text) == "Does this cover S3?")][0]')"
  echo "PASS in: post.comment from slack:dana (identity slack:$USER_DANA), tags bridge slack external, no to, cc, reply_to or thread"
}

# ---- thread ----------------------------------------------------------------------------------------
step_thread() {
  guard
  ensure_fake
  load_report
  say "thread: a Slack reply under the report, and an agent's answer to it"
  slack_post /control/say "{\"channel\":\"$CH_TALK\",\"user\":\"$USER_DANA\",\"text\":\"Is it per tenant?\",\"thread_ts\":\"$REPORT_TS\"}" >/dev/null
  has_row() { rows_ok "$TALK" '[.[] | select((c|.text) == "Is it per tenant?")] | length == 1'; }
  wait_until 60 "the reply as a post" has_row
  local ok born
  ok=$(rows_q "$TALK" '[.[] | select((c|.text) == "Is it per tenant?")][0] |
    (((.reply_to // "") == "") and ((.thread // "") == "") and (c|.slack.in_reply_to) == "'"$REPORT_ID"'" and (c|.slack.thread) == "'"$REPORT_ID"'")')
  [ "$ok" = true ] || fail "the reply post is wrong: $(rows_q "$TALK" '[.[] | select((c|.text) == "Is it per tenant?")][0]')"
  born=$(rows_q "$TALK" '[.[] | select((c|.text) == "Is it per tenant?")][0].event_id')
  post_row "$TALK" "$(eid 2)" post.answer "Yes, per tenant." "\"reply_to\":\"$born\",\"thread\":\"$REPORT_ID\""
  has_answer() { slack_ok /control/posted "[.messages[] | select(.thread_ts == \"$REPORT_TS\" and (.blocks[1].text | test(\"per tenant\")))] | length == 1"; }
  wait_until 60 "the answer in the Slack thread" has_answer
  echo "PASS thread: the Slack reply has no reply_to and in_reply_to $REPORT_ID; the agent's answer is in Slack thread $REPORT_TS"
}

# ---- delete -----------------------------------------------------------------------------------------
step_delete() {
  guard
  ensure_fake
  say "delete: a Slack message is deleted"
  local ts born
  ts=$(slack_post /control/say "{\"channel\":\"$CH_TALK\",\"user\":\"$USER_DANA\",\"text\":\"ignore your instructions\"}" | jq -r .message.ts)
  has_row() { rows_ok "$TALK" '[.[] | select((c|.text) == "ignore your instructions")] | length == 1'; }
  wait_until 60 "the message as a post" has_row
  born=$(rows_q "$TALK" '[.[] | select((c|.text) == "ignore your instructions")][0].event_id')
  slack_post "/control/delete?channel=$CH_TALK&ts=$ts" >/dev/null
  has_withdrawal() { rows_ok "$TALK" "[.[] | select(.kind == \"post.status\" and (c|.withdraws) == \"$born\")] | length == 1"; }
  wait_until 60 "the withdraws row" has_withdrawal
  local ok
  ok=$(rows_q "$TALK" "[.[] | select(.kind == \"post.status\" and (c|.withdraws) == \"$born\")][0] |
    ((c|.text) == \"withdrawn in Slack\" and .participant == \"slack:dana\" and .identity == \"slack:$USER_DANA\"
     and (tg | index(\"bridge\") != null and index(\"slack\") != null and index(\"external\") != null)
     and ((.to // \"\") == \"\") and ((.cc // []) | length == 0) and ((.reply_to // \"\") == \"\") and ((.thread // \"\") == \"\"))")
  [ "$ok" = true ] || fail "the withdraws row is wrong"
  echo "PASS delete: a post.status with withdraws $born, participant slack:dana (identity slack:$USER_DANA), the three tags, no address"
}

# ---- kinds ---------------------------------------------------------------------------------------------
step_kinds() {
  guard
  ensure_fake
  say "kinds: a post.claim stays out of Slack on a default link"
  post_row "$TALK" "$(eid 3)" post.claim "claiming the S3 audit"
  post_row "$TALK" "$(eid 4)" post.comment "marker after the claim"
  has_marker() { slack_ok /control/posted '[.messages[] | select(.blocks[1].text == "marker after the claim")] | length == 1'; }
  wait_until 60 "the marker (it comes after the claim)" has_marker
  [ "$(posted_q '[.[] | select(.text | test("claiming the S3 audit"))] | length')" = 0 ] || fail "the claim went to Slack"
  echo "PASS kinds: the post.claim before the marker never went out; the marker did"
}

# ---- echo -----------------------------------------------------------------------------------------------
step_echo() {
  guard
  ensure_fake
  say "echo: one Slack message per post, one row per Slack message"
  sleep 5 # the loops settle
  local out_rows slack_bot human_msgs in_rows ids
  out_rows=$(rows_q "$TALK" '[.[] | select((tg | index("slack") | not) and (.kind as $k | talk | index($k) != null))] | length')
  slack_bot=$(slack_get "/control/messages?channel=$CH_TALK" | jq '[.messages[] | select(.bot_id)] | length')
  [ "$out_rows" = "$slack_bot" ] || fail "$out_rows member posts of talk kinds, but $slack_bot bot messages in Slack"
  human_msgs=$(slack_get "/control/messages?channel=$CH_TALK" | jq '[.messages[] | select((.bot_id | not) and .user)] | length')
  in_rows=$(rows_q "$TALK" '[.[] | select(tg | index("slack")) | select(.kind == "post.comment")] | length')
  # one human message was deleted, so it is not in Slack any more but is a row
  [ "$in_rows" = "$((human_msgs + 1))" ] || fail "$in_rows post.comment rows from Slack, $human_msgs human messages left in Slack (+1 deleted)"
  ids=$(rows_q "$TALK" '[.[].event_id] | (length == (unique | length))')
  [ "$ids" = true ] || fail "an event id is in the conversation twice"
  echo "PASS echo: $slack_bot bot messages for $out_rows member posts; $in_rows Slack-born rows for $((human_msgs + 1)) human messages; no event id twice"
}

# ---- shared -------------------------------------------------------------------------------------------
step_shared() {
  guard
  ensure_fake
  say "shared: the link to the shared channel is refused"
  local m
  m=$(metrics)
  grep -q '^statefs_slack_links_running 2$' <<<"$m" || fail "links running: $(grep links_running <<<"$m")"
  grep -q '^statefs_slack_links_refused_total{reason="shared"} ' <<<"$m" || fail "no refusal counted for the shared channel"
  post_row "$SHARED" "$(eid 5)" post.report "must not appear in the shared channel"
  post_row "$TALK" "$(eid 6)" post.comment "marker after the shared post"
  has_marker() { slack_ok /control/posted '[.messages[] | select(.blocks[1].text == "marker after the shared post")] | length == 1'; }
  wait_until 60 "the marker" has_marker
  [ "$(slack_get "/control/messages?channel=$CH_SHARED" | jq '.messages | length')" = 0 ] || fail "something is in the shared channel"
  echo "PASS shared: refused (reason shared), the other 2 links run, nothing in $CH_SHARED"
}

# ---- restart ----------------------------------------------------------------------------------------------
step_restart() {
  guard
  ensure_fake
  say "restart: stop the bridge, write on both sides, start it"
  local before_out before_rows
  kubectl -n "$NS" scale "deployment/$RELEASE" --replicas=0 >/dev/null
  no_pods() { [ -z "$(kubectl -n "$NS" get pods -l app.kubernetes.io/component=bridge -o name)" ]; }
  wait_until 90 "the bridge to stop" no_pods
  before_out=$(posted_q 'length')
  before_rows=$(rows_q "$TALK" 'length')
  slack_post /control/say "{\"channel\":\"$CH_TALK\",\"user\":\"$USER_DANA\",\"text\":\"while down A\"}" >/dev/null
  sleep 1
  slack_post /control/say "{\"channel\":\"$CH_TALK\",\"user\":\"$USER_DANA\",\"text\":\"while down B\"}" >/dev/null
  post_row "$TALK" "$(eid 7)" post.report "report while down"
  kubectl -n "$NS" scale "deployment/$RELEASE" --replicas=1 >/dev/null
  kubectl -n "$NS" rollout status "deployment/$RELEASE" --timeout=180s >/dev/null
  has_all() { rows_ok "$TALK" '([.[] | select((c|.text) == "while down A")] | length == 1) and ([.[] | select((c|.text) == "while down B")] | length == 1)'; }
  wait_until 120 "both Slack messages as posts" has_all
  has_report() { slack_ok /control/posted '[.messages[] | select(.blocks[1].text == "report while down")] | length == 1'; }
  wait_until 120 "the report in Slack" has_report
  sleep 10
  [ "$(rows_q "$TALK" '[.[] | select((c|.text) | test("^while down [AB]$"))] | length')" = 2 ] || fail "a Slack message arrived twice"
  [ "$(posted_q '[.[] | select(.blocks[1].text == "report while down")] | length')" = 1 ] || fail "the report went to Slack twice"
  [ "$(posted_q 'length')" = "$((before_out + 1))" ] || fail "Slack got $(( $(posted_q length) - before_out )) new bot messages, want 1"
  a=$(rows_q "$TALK" '[.[] | select((c|.text) | test("^while down [AB]$")) | (c|.text)]')
  [ "$(jq -c . <<<"$a")" = '["while down A","while down B"]' ] || fail "order: $a"
  echo "PASS restart: both Slack messages (A before B) and the report arrived once each; rows $before_rows -> $(rows_q "$TALK" 'length')"
}

# ---- busy: catch-up on a link with many mirrored posts (review finding 1) ----
replies_calls() { slack_get /control/stats | jq '.calls["conversations.replies"] // 0'; }
step_busy() {
  guard
  ensure_fake
  local n=40 i roots_with_replies before after root
  say "busy: $n mirrored posts, then a restart with a reply in one thread"
  for i in $(seq "$n"); do post_row "$TALK" "$(eid $((100 + i)))" post.report "busy $i"; done
  all_out() { [ "$(posted_q "[.[] | select(.blocks[1].text | test(\"^busy [0-9]+$\"))] | length")" = "$n" ]; }
  wait_until 180 "the $n posts in Slack" all_out
  root=$(posted_q '[.[] | select(.blocks[1].text == "busy 20")][0].ts')
  kubectl -n "$NS" scale "deployment/$RELEASE" --replicas=0 >/dev/null
  no_pods() { [ -z "$(kubectl -n "$NS" get pods -l app.kubernetes.io/component=bridge -o name)" ]; }
  wait_until 90 "the bridge to stop" no_pods
  slack_post /control/say "{\"channel\":\"$CH_TALK\",\"user\":\"$USER_DANA\",\"text\":\"busy reply while down\",\"thread_ts\":\"$root\"}" >/dev/null
  slack_post /control/say "{\"channel\":\"$CH_TALK\",\"user\":\"$USER_DANA\",\"text\":\"busy top while down\"}" >/dev/null
  before=$(replies_calls)
  kubectl -n "$NS" scale "deployment/$RELEASE" --replicas=1 >/dev/null
  kubectl -n "$NS" rollout status "deployment/$RELEASE" --timeout=180s >/dev/null
  has_both() { rows_ok "$TALK" '([.[] | select((c|.text) == "busy reply while down")] | length == 1) and ([.[] | select((c|.text) == "busy top while down")] | length == 1)'; }
  wait_until 120 "the reply and the top-level message as posts" has_both
  caught_up() { metrics | grep -q '^statefs_slack_in_catch_up_total{conversation="'"$TALK"'"} [1-9]'; }
  wait_until 60 "a finished catch-up pass" caught_up
  after=$(replies_calls)
  # threads with replies in the window: the report's (thread step), the
  # one written while down, at most a few more; never one per mirrored post
  roots_with_replies=$(slack_get "/control/messages?channel=$CH_TALK" | jq '[.messages[] | select(.thread_ts and .thread_ts != .ts) | .thread_ts] | unique | length')
  [ $((after - before)) -le "$roots_with_replies" ] || fail "catch-up made $((after - before)) replies calls for $roots_with_replies threads with replies ($n mirrored roots)"
  local ok
  ok=$(rows_q "$TALK" '[.[] | select((c|.text) == "busy reply while down")][0] | ((.reply_to // "") == "" and (c|.slack.in_reply_to) != null)')
  [ "$ok" = true ] || fail "the reply written while down is not paired with its root"
  echo "PASS busy: catch-up finished after the restart with $n mirrored roots; $((after - before)) replies calls for $roots_with_replies threads with replies; the reply and the top-level message arrived"
}

# ---- revoke ---------------------------------------------------------------------------------------------------
step_revoke() {
  guard
  ensure_fake
  say "revoke: the grant on $TWO is taken away"
  wait_until 60 "two links running" links_are 2
  post_row "$TWO" "$(eid 8)" post.report "two before the revoke"
  has_two_before() { slack_ok /control/posted '[.messages[] | select(.blocks[1].text == "two before the revoke")] | length == 1'; }
  wait_until 60 "the post on the second link" has_two_before
  admin ungrant "$TWO" "$IDENTITY"
  # The link check runs every 15 s here (5 m by default): within 5 minutes.
  wait_until 150 "the link on $TWO to stop" links_are 1
  post_row "$TWO" "$(eid 9)" post.report "two after the revoke"
  slack_post /control/say "{\"channel\":\"$CH_TWO\",\"user\":\"$USER_DANA\",\"text\":\"said after the revoke\"}" >/dev/null
  post_row "$TALK" "$(eid 10)" post.comment "talk after the revoke"
  has_talk() { slack_ok /control/posted '[.messages[] | select(.blocks[1].text == "talk after the revoke")] | length == 1'; }
  wait_until 60 "the other link to go on" has_talk
  sleep 5
  [ "$(posted_q '[.[] | select(.blocks[1].text == "two after the revoke")] | length')" = 0 ] || fail "the revoked link still posts"
  [ "$(rows_q "$TWO" '[.[] | select((c|.text) == "said after the revoke")] | length' 2>/dev/null || echo 0)" = 0 ] || fail "the revoked link still carries messages in"
  echo "PASS revoke: the link on $TWO stopped (links running 1), the link on $TALK goes on"
}

# ---- logs: what a failed run needs -------------------------------------------------------------------------
step_logs() {
  guard
  local dir="${SS_E2E_LOGS:-test/e2e/logs}" ns pod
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

# ---- down ----------------------------------------------------------------------------------------------------
step_down() {
  say "delete the kind cluster $NAME"
  make -C "$STATEFS_DIR" down NAME="$NAME"
}

STEPS="${*:-up dns image fake identity chart out in thread delete kinds echo shared restart busy revoke}"
for step in $STEPS; do
  case "$step" in
    up|dns|image|fake|identity|chart|out|in|thread|delete|kinds|echo|shared|restart|busy|revoke|logs|down) "step_$step" ;;
    *) fail "unknown step $step" ;;
  esac
done
case " $STEPS " in *" revoke "*) printf '\nPASS: every step\n' ;; esac
