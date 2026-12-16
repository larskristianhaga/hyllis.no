#!/usr/bin/env sh
# Re-downloads the two browser libraries hyllis serves from its own origin
# into internal/web/static/js, where //go:embed picks them up.
#
# They are committed, so this is only needed when a version changes: bump
# the versions below, run it, and commit what it writes. Nothing else needs
# touching — layout.html and scan.html reference the files by name.
#
# Downloads come from the npm registry rather than a CDN, and each tarball
# is checked against the SHA-512 npm published for that exact version
# before anything is unpacked, so a tampered or truncated download fails
# here instead of being served to browsers.
set -eu

htmx_version="2.0.9"
qrcode_version="2.3.8"

dest="$(CDPATH= cd -- "$(dirname -- "$0")/../internal/web/static/js" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# fetch <name> <version> <path-inside-tarball> <output-file>
fetch() {
  name="$1"; version="$2"; member="$3"; out="$4"
  tarball="$work/$name.tgz"

  curl -fsSL "https://registry.npmjs.org/$name/-/$name-$version.tgz" -o "$tarball"

  want="$(curl -fsSL "https://registry.npmjs.org/$name/$version" |
    sed -n 's/.*"integrity":"\([^"]*\)".*/\1/p')"
  got="sha512-$(openssl dgst -sha512 -binary "$tarball" | openssl base64 -A)"
  if [ -z "$want" ] || [ "$want" != "$got" ]; then
    echo "$name@$version: integrity mismatch (want ${want:-<none>}, got $got)" >&2
    exit 1
  fi

  mkdir -p "$work/$name"
  tar -xzf "$tarball" -C "$work/$name" "package/$member"
  cp "$work/$name/package/$member" "$dest/$out"
  echo "$dest/$out  ($name@$version)"
}

fetch htmx.org "$htmx_version" dist/htmx.min.js htmx.min.js
fetch html5-qrcode "$qrcode_version" html5-qrcode.min.js html5-qrcode.min.js
