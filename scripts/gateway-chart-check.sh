#!/usr/bin/env bash
# gateway-chart-check.sh: what the gateway chart's NetworkPolicies and
# scrape annotations must say (make lint-gateway). It renders the chart
# with helm and reads the result with yq (mikefarah v4).
#
#  1. Egress. Slack and the directory are reached on their ports only, and
#     the default peers are the public internet without the private,
#     link-local (cloud metadata) and loopback ranges. Postgres is reached
#     only at the in-release service or at the peer the operator names for
#     the DSN's host: an external Postgres with no peer does not render.
#  2. Scraping. The worker's NetworkPolicy takes ingress from metrics.from
#     only, and the worker's pod asks to be scraped only when someone may
#     reach it (a metrics.from peer, or no NetworkPolicy at all).
set -euo pipefail
cd "$(dirname "$0")/.."

chart=deploy/gateway-chart
base=(--set statefs.directory=https://directory.example.com)
pg=(--set 'networkPolicy.egress.postgres.to[0].ipBlock.cidr=10.20.30.40/32')
failed=0
fail() { echo "FAIL: $*" >&2; failed=1; }
render() { helm template gw "$chart" "${base[@]}" "$@"; }
np() { yq "select(.kind == \"NetworkPolicy\" and .metadata.name == \"gw-$1\") | .spec"; }
# scrape <component>: the worker's or the API's prometheus.io/scrape, or "none".
scrape() {
	local v
	v=$(yq "select(.kind == \"Deployment\" and .metadata.name == \"gw-$1\") | .spec.template.metadata.annotations[\"prometheus.io/scrape\"]")
	case "$v" in "" | null) echo none ;; *) echo "$v" ;; esac
}

# 1. An external Postgres with no peer for its host does not render.
if render >/dev/null 2>&1; then
	fail "an external Postgres with no networkPolicy.egress.postgres.to rendered (it would allow 0.0.0.0/0:5432)"
fi
out=$(render "${pg[@]}")
for c in api worker; do
	spec=$(np "$c" <<<"$out")
	# No rule reaches everything on the Postgres port.
	[ "$(yq '[.egress[] | select(.ports[].port == 5432) | .to[] | select(.ipBlock.cidr == "0.0.0.0/0")] | length' <<<"$spec")" = 0 ] ||
		fail "$c: Postgres egress reaches 0.0.0.0/0"
	[ "$(yq '[.egress[] | select(.ports[].port == 5432) | .to[].ipBlock.cidr] | join(",")' <<<"$spec")" = "10.20.30.40/32" ] ||
		fail "$c: Postgres egress is not the named peer: $(yq -o=json -I=0 '.egress' <<<"$spec")"
	# Every rule to 0.0.0.0/0 is on 443 and leaves out the private ranges.
	[ "$(yq '[.egress[] | select(.to[].ipBlock.cidr == "0.0.0.0/0") | .ports[].port | select(. != 443)] | length' <<<"$spec")" = 0 ] ||
		fail "$c: a rule to 0.0.0.0/0 on a port other than 443"
	for private in 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 169.254.0.0/16 127.0.0.0/8 100.64.0.0/10; do
		[ "$(yq "[.egress[] | .to[] | select(.ipBlock.cidr == \"0.0.0.0/0\") | select((.ipBlock.except // []) | contains([\"$private\"]) | not)] | length" <<<"$spec")" = 0 ] ||
			fail "$c: a rule to 0.0.0.0/0 does not leave out $private"
	done
done
# The in-release Postgres is reached by its pods only.
out=$(render --set postgres.mode=internal --set postgres.internal.password=trial)
[ "$(np worker <<<"$out" | yq '[.egress[] | select(.ports[].port == 5432) | .to[] | select(.ipBlock)] | length')" = 0 ] ||
	fail "an in-release Postgres is reached by an ipBlock"

# 2. Scraping: no peer, no ingress and no scrape annotation.
out=$(render "${pg[@]}")
[ "$(np worker <<<"$out" | yq '.ingress | length')" = 0 ] || fail "the worker takes ingress with no metrics.from"
[ "$(scrape worker <<<"$out")" != "true" ] ||
	fail "the worker asks to be scraped while its NetworkPolicy lets no one in"
# A peer: its ingress on the metrics port, and the annotation.
out=$(render "${pg[@]}" --set 'metrics.from[0].namespaceSelector.matchLabels.kubernetes\.io/metadata\.name=monitoring')
spec=$(np worker <<<"$out")
[ "$(yq '.ingress[0].from[0].namespaceSelector.matchLabels."kubernetes.io/metadata.name"' <<<"$spec")" = monitoring ] ||
	fail "the worker's ingress is not the metrics.from peer: $(yq -o=json -I=0 '.ingress' <<<"$spec")"
[ "$(yq '.ingress[0].ports[0].port' <<<"$spec")" = 8080 ] || fail "the worker's metrics ingress is not on its port"
[ "$(scrape worker <<<"$out")" = "true" ] || fail "a worker with a scrape peer is not annotated"
# No NetworkPolicy: anyone may scrape, so the annotation stays.
out=$(render --set networkPolicy.enabled=false)
[ "$(scrape worker <<<"$out")" = "true" ] || fail "a worker with no NetworkPolicy is not annotated"

# 3. Slack counts the calls of all API replicas together, so each takes its part.
for n in 1 2 4; do
	grep -qF -- "--slack-names-per-minute=$((80 / n))" <<<"$(render --set "api.replicas=$n" "${pg[@]}")" || fail "$n API replicas do not share 80 Slack names a minute"
done

[ "$failed" = 0 ] && echo "gateway chart: NetworkPolicy egress, scraping and the Slack limit of each replica as documented"
exit "$failed"
