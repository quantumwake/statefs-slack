#!/usr/bin/env bash
# The binary may link only licenses this project accepts. This project is
# AGPL-3.0-only, so every module must be compatible with AGPL-3.0.
# Permissive licenses (MIT, ISC, BSD, Apache-2.0) are.
#
# 1. statefs: only the Apache-2.0 packages of statefs (statefs
#    LICENSING.md: the Go client and the packages it imports). The gateway
#    is a client of statefs, and the Apache-2.0 packages are the client
#    layer. The engine, the cluster and the other AGPL-3.0 packages of
#    statefs do not belong in this binary. (Their license would be
#    compatible. The rule keeps the client boundary.)
# 2. Every other module that the binary links must be in the list below,
#    with its license checked by a person when it was added. It must be
#    compatible with AGPL-3.0. A new module fails this check until it is
#    listed, so a new dependency is always looked at.
set -euo pipefail

allowed='^github.com/quantumwake/statefs/(client|pkg/assertion|pkg/identityfile|pkg/oidcauth|pkg/procsession|pkg/ticket|pkg/types)$'

bad=$(go list -deps ./cmd/... | grep '^github.com/quantumwake/statefs/' | grep -Ev "$allowed" || true)
if [ -n "$bad" ]; then
	echo "links statefs packages that are not in the Apache-2.0 client layer:" >&2
	echo "$bad" >&2
	exit 1
fi

# license_of <module>: the SPDX license of a module this project accepts
# (compatible with AGPL-3.0).
# Plain case, so that the script runs on bash 3 (macOS) too.
license_of() {
	case "$1" in
	github.com/coder/websocket) echo ISC ;;
	github.com/jackc/pgx/v5 | github.com/jackc/pgpassfile | github.com/jackc/pgservicefile | github.com/jackc/puddle/v2) echo MIT ;;
	golang.org/x/sync | golang.org/x/text) echo BSD-3-Clause ;;
	gopkg.in/yaml.v3) echo "MIT AND Apache-2.0" ;;
	github.com/quantumwake/statefs) echo Apache-2.0 ;;
	esac
}
self=$(go list -m)
mods=$(go list -deps -f '{{with .Module}}{{.Path}}{{end}}' ./cmd/... | sort -u | grep -v '^$' | grep -vx "$self" || true)
status=0
for m in $mods; do
	if [ -z "$(license_of "$m")" ]; then
		echo "links $m, whose license is not listed in scripts/license-check.sh: check it and add it" >&2
		status=1
	fi
done
[ "$status" = 0 ] || exit 1

echo "license-check ok: only Apache-2.0 statefs packages are linked; every other module is a listed license, compatible with AGPL-3.0"
for m in $mods; do printf '  %-40s %s\n' "$m" "$(license_of "$m")"; done
