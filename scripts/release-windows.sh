#!/usr/bin/env bash
# Builds the Windows release of ebook_sync:
#
#   dist/ebook_sync-VERSION-windows-x64.zip   ebsync.exe, README-Windows.txt, LICENSE.txt,
#                                             THIRD-PARTY-NOTICES.txt
#   dist/SHA256SUMS.txt
#
# Usage: scripts/release-windows.sh VERSION      (like 1.0.0 or 1.1.0-rc.1)
#        scripts/release-windows.sh --check VERSION
#
# VERSION may start with a v, as a release tag does (v1.0.0). --check only
# checks VERSION and builds nothing; CI uses it to check a release tag before
# the build.
#
# Needs Go, zip, and the MinGW binutils (x86_64-w64-mingw32-windres; set
# WINDRES to use another) for the program's icon, manifest and version
# information. The build is reproducible: the same commit, v tag, Go version
# and VERSION give the same zip, byte for byte. The tag counts because Go
# writes the module version into the program from git (v1.2.3 on a commit
# tagged v1.2.3, otherwise a pseudo-version), so rebuild a release in a
# checkout of its tag. It refuses a working tree with uncommitted changes
# unless ALLOW_DIRTY=1.
set -euo pipefail

check=
if [[ "${1:-}" == --check ]]; then check=1; shift; fi
version="${1:?usage: scripts/release-windows.sh [--check] VERSION (like 1.0.0)}"
version="${version#v}"
if ! [[ "$version" =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "release-windows: VERSION must look like 1.2.3 or 1.2.3-rc.1, not \"$version\"" >&2
  exit 2
fi
if [[ -n "$check" ]]; then exit 0; fi
major="${BASH_REMATCH[1]}" minor="${BASH_REMATCH[2]}" patch="${BASH_REMATCH[3]}"
windres="${WINDRES:-x86_64-w64-mingw32-windres}"
for tool in go git zip sha256sum "$windres"; do
  if ! command -v "$tool" >/dev/null; then
    echo "release-windows: $tool not found" >&2
    exit 1
  fi
done

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"
if [[ -n "$(git status --porcelain)" && "${ALLOW_DIRTY:-}" != 1 ]]; then
  echo "release-windows: the working tree has uncommitted changes (ALLOW_DIRTY=1 builds anyway)" >&2
  exit 1
fi

name="ebook_sync-$version-windows-x64"
work="$(mktemp -d)"
syso="cmd/ebsync/rsrc_windows_amd64.syso" # linked into windows/amd64 builds only
trap 'rm -rf "$work" "$syso"' EXIT
stage="$work/$name"
mkdir -p "$stage" dist

# Icon, manifest and version information. windres runs without a C
# preprocessor, so the template's comment lines are dropped here.
grep -v '^[[:space:]]*//' build/windows/ebsync.rc.in | sed \
  -e "s|@ICON@|$root/build/windows/ebsync.ico|" \
  -e "s|@MANIFEST@|$root/build/windows/ebsync.manifest|" \
  -e "s|@MAJOR@|$major|g; s|@MINOR@|$minor|g; s|@PATCH@|$patch|g; s|@VERSION@|$version|g" \
  >"$work/ebsync.rc"
"$windres" --preprocessor=cat -i "$work/ebsync.rc" -O coff -o "$syso"

CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath \
  -ldflags "-s -w -X main.version=v$version" -o "$stage/ebsync.exe" ./cmd/ebsync

# Text files get Windows line endings for Notepad.
sed -e "s/@VERSION@/$version/g" -e 's/$/\r/' build/windows/README-Windows.txt >"$stage/README-Windows.txt"
sed -e 's/$/\r/' LICENSE >"$stage/LICENSE.txt"
sed -e 's/$/\r/' THIRD-PARTY-NOTICES.txt >"$stage/THIRD-PARTY-NOTICES.txt"

# Fixed modes and file times (the commit's), so the zip is reproducible.
chmod 0755 "$stage/ebsync.exe"
texts=(README-Windows.txt LICENSE.txt THIRD-PARTY-NOTICES.txt)
(cd "$stage" && chmod 0644 "${texts[@]}")
epoch="$(git log -1 --format=%ct)"
touch -d "@$epoch" "$stage"/*
rm -f "dist/$name.zip"
(cd "$stage" && TZ=UTC zip -X -q -9 "$root/dist/$name.zip" ebsync.exe "${texts[@]}")
(cd dist && sha256sum "$name.zip" >SHA256SUMS.txt)

go version -m "$stage/ebsync.exe" | sed -n '1p;/vcs\./p'
ls -l "dist/$name.zip"
cat dist/SHA256SUMS.txt
