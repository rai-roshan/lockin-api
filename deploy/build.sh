#!/bin/sh
# Builds the production (amd64) image as $1. Go's own amd64 tools crash when emulated on
# Apple silicon, so this cross-compiles outside Docker and adds the binary to the runtime stage,
# which is everything in the Dockerfile before the Go build stage.
set -eu
cd "$(dirname "$0")/.."

dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$dir/lockin-api" ./cmd/api
# An arm64 copy of the base can share its tag, and Docker's legacy builder then picks that one
# whatever --platform says. So pull the amd64 base and name it by its own digest.
BASE=debian:bookworm-slim
docker pull --platform linux/amd64 "$BASE"
digest=$(docker image inspect --platform linux/amd64 --format '{{.Id}}' "$BASE")
sed -e '/^FROM golang/,$d' -e "s|^FROM $BASE |FROM debian@$digest |" Dockerfile > "$dir/Dockerfile"
echo 'COPY lockin-api /usr/local/bin/lockin-api' >> "$dir/Dockerfile"
docker build --platform linux/amd64 -t "$1" "$dir"
# The build pulled the amd64 base under the shared tag. Drop it so that local builds pull their own.
docker image rm "$BASE" > /dev/null 2>&1 || true

arch=$(docker image inspect --format '{{.Architecture}}' "$1")
if [ "$arch" != amd64 ]; then
    echo "Built $1 for $arch, but Cloud Run needs amd64" >&2
    exit 1
fi
