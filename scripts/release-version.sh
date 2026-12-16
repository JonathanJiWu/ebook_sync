#!/usr/bin/env bash
# Prints the version that main is to be released as, or nothing: the newest
# version with release notes (docs/releases/v1.2.3.md, or v1.2.3-rc.1.md for
# a pre-release), if the repository has no tag for it yet. On every push to
# main, CI runs it, and publishes that version once all the tests pass.
#
# Usage: scripts/release-version.sh [NOTES_DIR]
#
# NOTES_DIR is docs/releases unless given. The tags come from origin, or
# from TAGS (separated by spaces) when it is set.
set -euo pipefail
cd "$(dirname "$0")/.."
notes="${1:-docs/releases}"

if [[ -n "${TAGS+set}" ]]; then
  tags="$TAGS"
else
  tags="$(git ls-remote --tags --refs origin 'v*' | sed 's|.*refs/tags/||')"
fi

# The newest version by the rules of semantic versioning: 1.10.0 comes after
# 1.9.0, and 1.2.0 after its pre-releases, such as 1.2.0-rc.1. Each line is
# the version without its pre-release part, 1 for a release or 0 for a
# pre-release, the pre-release part, and the whole version.
newest="$(
  for f in "$notes"/v*.md; do
    [[ -e "$f" ]] || continue
    v="${f##*/}"
    v="${v#v}"
    v="${v%.md}"
    scripts/release-windows.sh --check "$v" 2>/dev/null || continue
    core="${v%%-*}" pre=""
    if [[ "$v" == *-* ]]; then pre="${v#*-}"; fi
    printf '%s\t%d\t%s\t%s\n' "$core" "$([[ -z "$pre" ]] && echo 1 || echo 0)" "$pre" "$v"
  done | sort -t $'\t' -k1,1V -k2,2n -k3,3V | tail -n 1 | cut -f 4
)"

if [[ -n "$newest" ]] && ! grep -qxF "v$newest" <<<"${tags// /$'\n'}"; then
  echo "$newest"
fi
