#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Izusoft Technologies and the Countermark contributors
#
# Setup for the KQL live test on a Kusto database: a free Azure Data
# Explorer cluster (option A in README.md) or an Eventhouse's KQL database.
# This script WRITES to that database: it runs setup.kql blocks 1, then 3
# to 7, loads sales.csv.gz into SalesRaw, and sends the history.kql queries.
# Countermark itself never does this; it only reads.
#
#   az login
#   CLUSTER=https://<query URI> DATABASE=<database> bash testdata/kql/create-sample.sh <path to sales.csv.gz>
#
# sales.csv.gz comes from the kql-sample artifact (the kql-sample.yml
# workflow). The token stays in memory inside load-adx.py: it's never
# printed, written to a file or put on a command line.
set -euo pipefail

: "${CLUSTER:?set CLUSTER to the query URI, https://...}"
: "${DATABASE:?set DATABASE to the database name}"
CSV="${1:?give the path to sales.csv.gz: bash testdata/kql/create-sample.sh <path to sales.csv.gz>}"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# python3 may be the Microsoft Store stub on Windows, so check it runs.
if [ -z "${PY:-}" ]; then
  for c in python3 python; do
    if command -v "$c" > /dev/null 2>&1 && "$c" -c '' > /dev/null 2>&1; then PY="$c"; break; fi
  done
fi
[ -n "${PY:-}" ] || { echo "No working Python found. Set PY to one."; exit 1; }
export CLUSTER DATABASE

echo "== Tables, rows, functions and the materialized view"
"$PY" "$HERE/load-adx.py" load "$CSV"
echo "== History queries"
"$PY" "$HERE/load-adx.py" history
echo "== Row counts"
"$PY" "$HERE/load-adx.py" counts
mkdir -p out
printf 'KQL_CLUSTER=%s\nKQL_DATABASE=%s\n' "$CLUSTER" "$DATABASE" > out/kusto.env
echo "Wrote out/kusto.env. Next: bash testdata/kql/live.sh"
