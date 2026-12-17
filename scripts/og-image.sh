#!/usr/bin/env sh
# Re-renders the link preview card (internal/web/static/og.png) from
# scripts/og-card.html, which is the card's source: edit the HTML, run
# this, commit both.
#
# The card is what Slack, Messenger, iMessage and the rest show when
# someone shares a hyllis link, so it has to be a raster image — an SVG
# is not rendered by any of them.
#
# Needs a Chrome or Chromium on PATH (or CHROME=/path/to/chromium).
set -eu

root="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
out="$root/internal/web/static/og.png"

chrome="${CHROME:-}"
if [ -z "$chrome" ]; then
  for candidate in chromium chromium-browser google-chrome \
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"; do
    if command -v "$candidate" >/dev/null 2>&1; then chrome="$candidate"; break; fi
  done
fi
if [ -z "$chrome" ]; then
  echo "no chrome/chromium found; set CHROME=/path/to/chromium" >&2
  exit 1
fi

# 1200x630 is the size every major platform crops its preview from.
"$chrome" --headless --disable-gpu --hide-scrollbars \
  --window-size=1200,630 \
  --screenshot="$out" \
  "file://$root/scripts/og-card.html"

echo "$out"
