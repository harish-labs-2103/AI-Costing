#!/usr/bin/env bash
# Every locale-dependent format in the dashboard must be deterministic.
#
# The dashboard renders on the server and again in the browser. The server runs
# UTC in a container; the viewer runs whatever they run. An unpinned locale or
# timezone therefore produces two different strings for the same instant, React
# throws away the server tree, and the console fills with hydration errors.
#
# The correctness half matters more than the hydration half. ClickHouse buckets
# on a UTC column, so a "day" is a UTC day. Rendering it in the viewer's zone
# puts the wrong label on the right number: an IST viewer saw an hourly bucket
# for 19:00 UTC labelled "12 AM", off by five and a half hours.
#
# The rule: all such formatting lives in lib/format.ts, where the locale and the
# timezone are pinned once.

set -euo pipefail
cd "$(dirname "$0")/.."

status=0
formatters='toLocaleDateString|toLocaleTimeString|toLocaleString'

# 1. No locale-dependent formatting outside the one module that pins it.
stray=$(grep -rnE "\.($formatters)\(" web/app web/components web/lib \
          --include='*.ts' --include='*.tsx' 2>/dev/null \
          | grep -v '^web/lib/format.ts:' || true)
if [ -n "$stray" ]; then
  echo "check-web-dates: locale-dependent formatting outside web/lib/format.ts:" >&2
  echo "$stray" | sed 's/^/  /' >&2
  echo "  Route it through a helper in lib/format.ts, which pins locale and timezone." >&2
  status=1
fi

# 2. Inside that module, every call must name a locale.
bare=$(grep -nE "\.($formatters)\(\s*\)" web/lib/format.ts 2>/dev/null || true)
if [ -n "$bare" ]; then
  echo "check-web-dates: a formatter is called with no locale, so it follows the runtime's:" >&2
  echo "$bare" | sed 's/^/  /' >&2
  status=1
fi

# 3. And every date formatter must pin the zone.
undated=$(grep -nE "\.(toLocaleDateString|toLocaleTimeString)\(" web/lib/format.ts 2>/dev/null \
            | grep -v 'UTC' || true)
if [ -n "$undated" ]; then
  echo "check-web-dates: a date formatter does not pin a timezone:" >&2
  echo "$undated" | sed 's/^/  /' >&2
  echo "  Spread ...UTC into the options; the buckets are UTC and the label must say so." >&2
  status=1
fi

if [ "$status" -ne 0 ]; then
  exit 1
fi

echo "web date formatting is deterministic: locale and timezone pinned in lib/format.ts"
