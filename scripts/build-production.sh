#!/usr/bin/env bash
# Produce everything PM2 runs: three static Go binaries and the Next.js
# standalone server.
#
# Idempotent, and safe to run on the host that is currently serving: it writes
# artefacts but starts nothing. `pm2 reload` is a separate, deliberate step.

set -euo pipefail

cd "$(dirname "$0")/.."
root=$(pwd)

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
echo "building aicost ${VERSION}"

# ── Go ───────────────────────────────────────────────────────────────────────
# CGO off so the binaries are static and depend on nothing installed on the
# host; -trimpath so the build is reproducible and stack traces carry no
# builder paths.
echo
echo "→ go binaries"
mkdir -p bin
for cmd in enricher apiserver migrate; do
  CGO_ENABLED=0 go build \
    -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o "bin/${cmd}" "./cmd/${cmd}"
  echo "  bin/${cmd}"
done

# ── Dashboard ────────────────────────────────────────────────────────────────
echo
echo "→ dashboard"
cd "${root}/web"

# npm ci, not npm install: the lockfile is the build input, and a production
# build that silently resolves a different dependency tree than CI tested is
# not the artefact anyone reviewed.
npm ci --no-audit --no-fund
npm run build

# Next's standalone output ships server.js and the modules it reaches, but
# leaves static assets and public/ behind — it expects the deployment to place
# them. Without this the dashboard renders with no CSS and no assets, and the
# failure looks like a broken stylesheet rather than a missing build step.
echo "  copying static assets into the standalone tree"
mkdir -p .next/standalone/.next
cp -r .next/static .next/standalone/.next/static
if [ -d public ]; then
  cp -r public .next/standalone/public
fi

cd "${root}"

echo
echo "built ${VERSION}"
echo
echo "next:"
echo "  ./bin/migrate                                       # apply schema"
echo "  pm2 start deploy/pm2/ecosystem.config.js            # first run"
echo "  pm2 reload deploy/pm2/ecosystem.config.js           # subsequent deploys"
