#!/usr/bin/env bash
# Assert that every place naming a Go version agrees with go.mod.
#
# This exists because they silently disagreed once: `go mod init` stamped the
# local toolchain's version into go.mod while the Dockerfiles pinned an older
# one. Nothing failed locally — the host toolchain was new enough — and the
# only symptom was `go mod download` exiting 1 inside a container build, with
# an error that names neither file.
#
# CI takes its version from go.mod directly (go-version-file), so this only has
# to police the Dockerfiles.

set -euo pipefail
cd "$(dirname "$0")/.."

# "go 1.25.0" -> "1.25"
mod_version=$(awk '/^go / {print $2; exit}' go.mod | cut -d. -f1,2)
if [ -z "$mod_version" ]; then
  echo "check-versions: could not read the go directive from go.mod" >&2
  exit 1
fi

status=0
for dockerfile in deploy/docker/*.Dockerfile; do
  # FROM golang:1.25-alpine AS build
  image_version=$(awk -F'[:-]' '/^FROM golang:/ {print $2; exit}' "$dockerfile")
  if [ -z "$image_version" ]; then
    continue
  fi
  if [ "$image_version" != "$mod_version" ]; then
    echo "check-versions: ${dockerfile} builds on golang:${image_version} but go.mod requires ${mod_version}" >&2
    status=1
  fi
done

if [ "$status" -ne 0 ]; then
  echo >&2
  echo "A builder older than the go directive cannot build the module: it tries to" >&2
  echo "fetch the newer toolchain and fails inside the image build." >&2
  exit 1
fi

echo "go version consistent: go.mod and all Dockerfiles on ${mod_version}"
