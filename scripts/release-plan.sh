#!/usr/bin/env bash
# Decides what the release workflow does for a commit on main that passed
# ci and e2e. It reads git only, and changes nothing.
#
# Usage: scripts/release-plan.sh <commit>
#
# It prints three lines, for $GITHUB_OUTPUT:
#   action=none|tag|bump
#   version=<x.y.z>      the version to release (empty with none)
#   reason=<one line>
#
#   none  the commit is already in a release, or it changes nothing that
#         goes into the image or the charts (docs, tests, CI, badges).
#   tag   a pull request set a new version in the charts: release it as is.
#         This is how a minor or major version is made.
#   bump  the charts still name a released version: release the next patch.
#
# Both charts must name the same appVersion, and version must equal it.
set -euo pipefail
sha=${1:?usage: scripts/release-plan.sh <commit>}

# Paths that do not change what a release ships.
ignore='^(docs/|badges/|\.github/|scripts/|test/|\.idea/)|\.md$|_test\.go$|/testdata/'

field() { # field <key> <chart dir>: the value of key in Chart.yaml at $sha
  git show "$sha:deploy/$2/Chart.yaml" | awk -v k="$1:" '$1 == k { gsub(/"/, "", $2); print $2; exit }'
}
out() { printf 'action=%s\nversion=%s\nreason=%s\n' "$1" "$2" "$3"; }
newer() { # newer a b: true when version a is above version b
  [ "$1" != "$2" ] && [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -1)" = "$1" ]
}

cur=$(field appVersion chart)
for c in chart gateway-chart; do
  for k in version appVersion; do
    v=$(field "$k" "$c")
    [ "$v" = "$cur" ] || { echo "deploy/$c/Chart.yaml $k is '$v', deploy/chart appVersion is '$cur': set both charts to one version" >&2; exit 1; }
  done
done
[[ $cur =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "appVersion '$cur' is not x.y.z" >&2; exit 1; }

latest=$(git tag -l 'v[0-9]*.[0-9]*.[0-9]*' --sort=-v:refname | head -1)
# A second run for the same commit (an e2e run again) finds it released.
if [ -n "$latest" ] && git merge-base --is-ancestor "$sha" "$latest^{commit}"; then
  out none "" "already in $latest"
  exit 0
fi

if ! git rev-parse -q --verify "refs/tags/v$cur" >/dev/null; then
  if [ -n "$latest" ] && ! newer "$cur" "${latest#v}"; then
    echo "the charts name $cur, which is not above the newest tag $latest" >&2
    exit 1
  fi
  out tag "$cur" "the charts name $cur, which has no tag yet"
  exit 0
fi

changed=$(git diff --name-only "v$cur" "$sha" | grep -vE "$ignore" || true)
if [ -z "$changed" ]; then
  out none "" "nothing since v$cur goes into a release"
  exit 0
fi
base=${latest#v}
newer "$cur" "$base" && base=$cur
IFS=. read -r major minor patch <<<"$base"
out bump "$major.$minor.$((patch + 1))" "$(printf '%s\n' "$changed" | wc -l | tr -d ' ') shipped files changed since v$cur"
