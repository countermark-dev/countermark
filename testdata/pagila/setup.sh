#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
#
# Sets up a Pagila database for a discovery run, on a PostgreSQL 17 server
# started with pg_stat_statements:
#
#   docker run -d --name pagila -p 5432:5432 -e POSTGRES_PASSWORD=... \
#     postgres:17 -c shared_preload_libraries=pg_stat_statements
#   PGHOST=127.0.0.1 PGPASSWORD=... READER_PASSWORD=... ANALYST_PASSWORD=... \
#     testdata/pagila/setup.sh
#
# It loads Pagila 3.1.0 (MIT licence, https://github.com/devrimgunduz/pagila),
# adds the three views in views.sql, and runs queries.sql as the analyst
# role, so query history has evidence. Countermark then reads it as
# countermark_reader, which can only read.
#
# Needs psql, curl and sha256sum. PGHOST, PGPORT and PGPASSWORD are the
# postgres superuser's, for setting up only.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
: "${READER_PASSWORD:?set READER_PASSWORD for the countermark_reader role}"
: "${ANALYST_PASSWORD:?set ANALYST_PASSWORD for the analyst role}"
export PGUSER=postgres

# Pagila 3.1.0. Later releases need PostgreSQL 18 and pgvector.
commit=fef9675714cfba1756df4719b5e36075a7ddf90e
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
for f in pagila-schema.sql pagila-data.sql LICENSE.txt; do
  curl -fsSL -o "$work/$f" "https://raw.githubusercontent.com/devrimgunduz/pagila/$commit/$f"
done
(cd "$work" && sha256sum -c - <<'SUMS'
8ce358e4c8014087b85296694a0893887bd7a4190e3ce407f2721b86b98e5707  pagila-schema.sql
fb81bec377687c83e11d2a24916ae28656d85550bf0ada798305bf7e2af9823b  pagila-data.sql
516e7dac679ac1eeb62d5614b01c4e7318154e9a147377d6264954215997ff38  LICENSE.txt
SUMS
)

psql -v ON_ERROR_STOP=1 -q -d postgres -c "DROP DATABASE IF EXISTS pagila" -c "CREATE DATABASE pagila"
psql -v ON_ERROR_STOP=1 -q -d pagila -f "$work/pagila-schema.sql" > /dev/null
psql -v ON_ERROR_STOP=1 -q -d pagila -f "$work/pagila-data.sql" > /dev/null
psql -v ON_ERROR_STOP=1 -q -d pagila -f "$here/views.sql"

# Two roles: an analyst who runs reports, and Countermark's own, which can
# read the tables, views and query history and nothing else.
psql -v ON_ERROR_STOP=1 -q -d pagila \
  -v reader="$READER_PASSWORD" -v analyst="$ANALYST_PASSWORD" <<'SQL'
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
REFRESH MATERIALIZED VIEW public.rental_by_category;
ANALYZE;
DROP ROLE IF EXISTS analyst;
DROP ROLE IF EXISTS countermark_reader;
CREATE ROLE analyst LOGIN PASSWORD :'analyst';
CREATE ROLE countermark_reader LOGIN PASSWORD :'reader';
GRANT USAGE ON SCHEMA public, reporting TO analyst, countermark_reader;
GRANT SELECT ON ALL TABLES IN SCHEMA public, reporting TO analyst, countermark_reader;
GRANT pg_read_all_stats TO countermark_reader;
ALTER ROLE countermark_reader SET default_transaction_read_only = on;
SELECT pg_stat_statements_reset();
SQL

PGUSER=analyst PGPASSWORD="$ANALYST_PASSWORD" psql -v ON_ERROR_STOP=1 -q -d pagila -f "$here/queries.sql" > /dev/null

psql -q -d pagila -At -c "SELECT count(*) || ' query shapes, run ' || sum(calls) || ' times, in pg_stat_statements' FROM pg_stat_statements s JOIN pg_roles r ON r.oid = s.userid WHERE r.rolname = 'analyst' AND s.query ILIKE 'select%'"
