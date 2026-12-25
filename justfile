export DOCKER_CONTEXT := "colima"
compose := if `docker compose version >/dev/null 2>&1 && echo plugin || echo standalone` == "plugin" { "docker compose" } else { "docker-compose" }

env:
    #!/bin/sh
    set -eu
    if [ ! -e .env ]; then
        umask 077
        password=$(openssl rand -hex 24)
        (set -C; sed -e "s|^POSTGRES_PASSWORD=$|POSTGRES_PASSWORD=$password|" .env.example > .env)
    fi

runtime:
    @command -v colima >/dev/null || { echo "Install Colima with brew install colima" >&2; exit 1; }
    @{{compose}} version >/dev/null || { echo "Install Docker Compose with brew install docker-compose" >&2; exit 1; }
    @colima status >/dev/null 2>&1 || colima start --runtime docker

postgres: env runtime
    {{compose}} pull postgres
    {{compose}} up -d --wait --wait-timeout 75 postgres

image: env runtime
    {{compose}} build api

seed: postgres image
    {{compose}} run --rm --no-deps api migrate

api: image
    {{compose}} up -d --wait --wait-timeout 75 api

setup: seed api verify

# Fills in the key_word of production categories. Pass --dry-run to only look.
backfill-categories *args:
    #!/bin/sh
    set -eu
    DATABASE_URL=$(gcloud secrets versions access latest --secret=lockin-database-url --project lock-in-app-517807)
    export DATABASE_URL
    go run ./cmd/api backfill-category-keys {{args}}

verify:
    #!/bin/sh
    set -eu
    endpoint=$({{compose}} port api 8080)
    body=$(mktemp)
    trap 'rm -f "$body"' EXIT
    for _ in $(seq 1 30); do
        status=$(curl -s --max-time 2 -o "$body" -w '%{http_code}' "http://$endpoint/v1/me") || status=
        if [ "$status" = 401 ] && grep -q '"code":"INVALID_LOGIN"' "$body"; then
            status=$(curl -s --max-time 2 -o "$body" -w '%{http_code}' "http://$endpoint/v1/focus-categories") || status=
            if [ "$status" != 401 ] || ! grep -q '"code":"INVALID_LOGIN"' "$body"; then
                sleep 1
                continue
            fi
            echo "API ready at http://$endpoint"
            exit 0
        fi
        sleep 1
    done
    {{compose}} logs --tail=30 api >&2
    exit 1

down:
    {{compose}} down

# Runs the Go tests against a separate lockin_test database.
test: postgres
    #!/bin/sh
    set -eu
    . ./.env
    user=${POSTGRES_USER:-lockin}
    endpoint=$({{compose}} port postgres 5432)
    {{compose}} exec -T postgres psql -U "$user" -d "${POSTGRES_DB:-lockin}" -Atc "SELECT 1 FROM pg_database WHERE datname='lockin_test'" | grep -q 1 ||
        {{compose}} exec -T postgres createdb -U "$user" lockin_test
    TEST_DATABASE_URL="postgres://$user:$POSTGRES_PASSWORD@$endpoint/lockin_test?sslmode=disable" go test -race -count=1 ./...

# Dumps the production database and uploads it to the backup bucket.
backup-production: runtime
    deploy/backup.sh

# Tests, builds and deploys the current main to production without GitHub Actions.
deploy: test
    deploy/deploy.sh
