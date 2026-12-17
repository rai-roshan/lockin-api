export DOCKER_CONTEXT := "colima"
compose := if `docker compose version >/dev/null 2>&1 && echo plugin || echo standalone` == "plugin" { "docker compose" } else { "docker-compose" }

env:
    #!/bin/sh
    set -eu
    if [ ! -e .env ]; then
        umask 077
        password=$(openssl rand -hex 24)
        retry_key=$(openssl rand -base64 32)
        (set -C; sed -e "s|^POSTGRES_PASSWORD=$|POSTGRES_PASSWORD=$password|" -e "s|^RETRY_KEY=$|RETRY_KEY=$retry_key|" .env.example > .env)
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
