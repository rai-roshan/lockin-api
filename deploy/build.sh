#!/bin/sh
# Builds the production (amd64) image as $1. Go's own amd64 tools crash when emulated on
# Apple silicon, so this cross-compiles outside Docker and adds the binary to the runtime stage,
# which is everything in the Dockerfile before the Go build stage.
set -eu
cd "$(dirname "$0")/.."

dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$dir/lockin-api" ./cmd/api
sed '/^FROM golang/,$d' Dockerfile > "$dir/Dockerfile"
echo 'COPY lockin-api /usr/local/bin/lockin-api' >> "$dir/Dockerfile"
# Pull the amd64 base explicitly: an arm64 copy left by a local build would otherwise be in the way.
docker pull --platform linux/amd64 debian:bookworm-slim
docker build --platform linux/amd64 -t "$1" "$dir"
# The build pulled the amd64 base under the shared tag. Drop it so that local builds pull their own.
docker image rm debian:bookworm-slim > /dev/null 2>&1 || true

arch=$(docker image inspect --format '{{.Architecture}}' "$1")
if [ "$arch" != amd64 ]; then
    echo "Built $1 for $arch, but Cloud Run needs amd64" >&2
    exit 1
fi
