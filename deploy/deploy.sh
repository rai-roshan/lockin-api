#!/bin/sh
# The manual equivalent of .github/workflows/deploy.yml. Run it with `just deploy`,
# which runs the tests first.
set -eu
cd "$(dirname "$0")/.."

PROJECT=lock-in-app-517807
REGION=asia-south1
SERVICE=lockin-api
REGISTRY=$REGION-docker.pkg.dev
IMAGE=$REGISTRY/$PROJECT/lockin/lockin-api
ORIGIN=https://lockin-api-649224919277.asia-south1.run.app

git fetch --quiet origin main
sha=$(git rev-parse HEAD)
if [ "$sha" != "$(git rev-parse origin/main)" ] || [ -n "$(git status --porcelain)" ]; then
    echo "Deploy from a clean checkout of the latest main: git switch main && git pull" >&2
    exit 1
fi

gcloud auth configure-docker "$REGISTRY" --quiet
docker build --platform linux/amd64 -t "$IMAGE:$sha" .
docker push "$IMAGE:$sha"
ref=$(docker inspect --format='{{index .RepoDigests 0}}' "$IMAGE:$sha")

# Only the image changes. The service keeps its environment, secrets and limits.
gcloud run deploy "$SERVICE" --project "$PROJECT" --region "$REGION" --image "$ref" --quiet

body=$(mktemp)
trap 'rm -f "$body"' EXIT
for _ in $(seq 1 10); do
    health=$(curl -s --max-time 20 -o /dev/null -w '%{http_code}' "$ORIGIN/health") || health=
    status=$(curl -s --max-time 20 -o "$body" -w '%{http_code}' "$ORIGIN/v1/me") || status=
    if [ "$health" = 200 ] && [ "$status" = 401 ] && grep -q '"code":"INVALID_LOGIN"' "$body"; then
        echo "Deployed $sha to $ORIGIN"
        exit 0
    fi
    sleep 6
done
echo "Smoke test failed (last /health: $health, last /v1/me: $status)" >&2
exit 1
