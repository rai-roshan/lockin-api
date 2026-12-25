#!/bin/sh
# The manual equivalent of .github/workflows/backup.yml, without its restore check.
set -eu

PROJECT=lock-in-app-517807
BUCKET=lock-in-app-517807-lockin-backups

umask 077
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
file=$dir/lockin-$(date -u +%Y%m%dT%H%M%SZ).dump

DB_URL=$(gcloud secrets versions access latest --secret=lockin-database-url --project "$PROJECT")
export DB_URL
docker run --rm -e DB_URL postgres:17 \
    sh -c 'pg_dump --format=custom --schema=public --no-owner --no-privileges "$DB_URL"' > "$file"
test -s "$file"
gcloud storage cp "$file" "gs://$BUCKET/"
echo "Uploaded $(basename "$file") ($(wc -c < "$file" | tr -d ' ') bytes)"
