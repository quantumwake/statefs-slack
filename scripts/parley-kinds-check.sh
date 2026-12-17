#!/usr/bin/env bash
# Compares the post kinds of parley with the list that the tests of
# internal/core use (internal/core/testdata/parley_post_kinds.txt). A kind
# that the gateway does not know stays out of Slack with no error, so a new
# kind of parley must fail a check here first.
#
# Usage: scripts/parley-kinds-check.sh [<parley's pkg/event/event.go>]
# With no file it reads the main branch of quantumwake/parley.
set -euo pipefail
cd "$(dirname "$0")/.."
list=internal/core/testdata/parley_post_kinds.txt
src=${1:-}
if [ -z "$src" ]; then
  src=$(mktemp)
  trap 'rm -f "$src"' EXIT
  curl -fsSL --retry 5 --retry-all-errors -o "$src" https://raw.githubusercontent.com/quantumwake/parley/main/pkg/event/event.go
fi
now=$(grep -oE 'Kind = "post\.[a-z_]+"' "$src" | grep -oE 'post\.[a-z_]+' | LC_ALL=C sort -u)
[ -n "$now" ] || { echo "no post kinds in $src: did parley move them?" >&2; exit 1; }
if ! diff <(grep -v '^#' "$list") <(printf '%s\n' "$now"); then
  echo "The post kinds of parley changed (< this repo, > parley). Update $list, then" >&2
  echo "put each new kind in TalkKinds, WorkKinds or LeftOutKinds (internal/core/render.go)." >&2
  exit 1
fi
echo "parley has the $(printf '%s\n' "$now" | wc -l | tr -d ' ') post kinds that the gateway knows"
