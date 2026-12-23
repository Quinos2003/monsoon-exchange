#!/usr/bin/env sh
# Starts a throwaway Postgres for integration tests on 127.0.0.1 and prints
# the env var to export. Local test database only; credentials are not
# secret. Stop it with: docker rm -f monsoon-pg-test
set -eu
PORT="${MONSOON_TEST_PG_PORT:-55432}"
PGUSER=monsoon
PGPASS="${MONSOON_TEST_PG_PASSWORD:-monsoon}"
if ! docker inspect monsoon-pg-test >/dev/null 2>&1; then
  docker run -d --name monsoon-pg-test \
    -e POSTGRES_USER="$PGUSER" -e POSTGRES_PASSWORD="$PGPASS" -e POSTGRES_DB=monsoon \
    -p "127.0.0.1:${PORT}:5432" postgres:17-alpine >/dev/null
fi
until docker exec monsoon-pg-test pg_isready -U "$PGUSER" >/dev/null 2>&1; do sleep 1; done
printf 'export MONSOON_TEST_DATABASE_URL=postgres://%s:%s@127.0.0.1:%s/monsoon?sslmode=disable\n' "$PGUSER" "$PGPASS" "$PORT"
