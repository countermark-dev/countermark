#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Izusoft Technologies and the Countermark contributors
#
# Cleanup for the KQL live test on a Kusto database. By default it deletes
# nothing: it says how to delete the free cluster, which only you can do,
# on its own page. With --drop it WRITES to the database: it drops the
# materialized view LoadedDaily, the functions NetSales and
# NetSalesBySegment, and the tables Sales, Customers and SalesRaw, which
# create-sample.sh made, and nothing else.
#
#   bash testdata/kql/delete-sample.sh            # tells you how to delete the cluster
#   CLUSTER=https://<query URI> DATABASE=<database> bash testdata/kql/delete-sample.sh --drop
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [ "${1:-}" = --drop ]; then
  if [ -f out/kusto.env ]; then
    # shellcheck disable=SC1091
    . out/kusto.env
    CLUSTER="${CLUSTER:-$KQL_CLUSTER}" DATABASE="${DATABASE:-$KQL_DATABASE}"
  fi
  : "${CLUSTER:?set CLUSTER to the query URI, https://...}"
  : "${DATABASE:?set DATABASE to the database name}"
  if [ -z "${PY:-}" ]; then
    for c in python3 python; do
      if command -v "$c" > /dev/null 2>&1 && "$c" -c '' > /dev/null 2>&1; then PY="$c"; break; fi
    done
  fi
  [ -n "${PY:-}" ] || { echo "No working Python found. Set PY to one."; exit 1; }
  export CLUSTER DATABASE
  "$PY" "$HERE/load-adx.py" drop
  exit 0
fi
cat <<'TXT'
Nothing was deleted.

A free Azure Data Explorer cluster is deleted by its owner, on its own page:
  1. Open https://dataexplorer.azure.com/freecluster, signed in as the
     account that made the cluster.
  2. Under My cluster, choose Delete cluster and confirm. This deletes the
     cluster and every database in it, and can't be undone.

To keep the cluster and drop only what create-sample.sh made (the tables
Sales, Customers and SalesRaw, the functions NetSales and NetSalesBySegment
and the materialized view LoadedDaily):
  CLUSTER=https://<query URI> DATABASE=<database> bash testdata/kql/delete-sample.sh --drop

For an Eventhouse in Fabric: delete the Eventhouse from the workspace.
TXT
