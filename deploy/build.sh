#!/bin/sh
# Builds the production (amd64) image as $1. Go's own amd64 tools crash when emulated on
# Apple silicon, so this cross-compiles outside Docker and adds the binary to the runtime stage.
set -eu
cd "$(dirname "$0")/.."

RUNTIME=lockin-api-runtime:amd64
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$dir/lockin-api" ./cmd/api
docker build --platform linux/amd64 --target runtime -t "$RUNTIME" .
printf 'FROM %s\nCOPY lockin-api /usr/local/bin/lockin-api\n' "$RUNTIME" > "$dir/Dockerfile"
docker build --platform linux/amd64 -t "$1" "$dir"
# The build pulled the amd64 base under the shared tag. Drop it so that local builds pull their own.
docker image rm debian:bookworm-slim > /dev/null 2>&1 || true
