#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Izusoft Technologies and the Countermark contributors
#
# Setup for the KQL live test on a Fabric Eventhouse (option B in
# README.md). This script WRITES to your Fabric tenant: on a Fabric
# capacity you're an admin of, it makes a workspace, an Eventhouse in it
# (which comes with a KQL database of the same name), and then runs
# create-sample.sh on that database. Countermark itself never does this;
# it only reads.
#
#   az login
#   CAPACITY=<capacity name> bash testdata/kql/create-eventhouse.sh <path to sales.csv.gz>
#
# Settings by environment variable: CAPACITY (required: the Fabric
# capacity's name; it must be running), WORKSPACE (default "Countermark KQL
# Test") and EVENTHOUSE (default CountermarkKQL). Running it again uses the
# workspace and Eventhouse that are there. It writes out/kusto.env, for
# live.sh, and out/eventhouse.env, with the workspace's ID and name, for
# delete-eventhouse.sh. No secrets.
#
# A Fabric capacity bills while it runs: pause it when the test is done.
set -euo pipefail

: "${CAPACITY:?set CAPACITY to the Fabric capacity name}"
WORKSPACE="${WORKSPACE:-Countermark KQL Test}"
EVENTHOUSE="${EVENTHOUSE:-CountermarkKQL}"
CSV="${1:?give the path to sales.csv.gz: bash testdata/kql/create-eventhouse.sh <path to sales.csv.gz>}"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [ -z "${PY:-}" ]; then
  for c in python3 python; do
    if command -v "$c" > /dev/null 2>&1 && "$c" -c '' > /dev/null 2>&1; then PY="$c"; break; fi
  done
fi
[ -n "${PY:-}" ] || { echo "No working Python found. Set PY to one."; exit 1; }
export PY

echo "== Workspace $WORKSPACE and Eventhouse $EVENTHOUSE on capacity $CAPACITY"
OUTV="$("$PY" "$HERE/fabric-eventhouse.py" create "$CAPACITY" "$WORKSPACE" "$EVENTHOUSE")"
CLUSTER="$(printf '%s\n' "$OUTV" | sed -n 's/^KQL_CLUSTER=//p')"
DATABASE="$(printf '%s\n' "$OUTV" | sed -n 's/^KQL_DATABASE=//p')"
WSID="$(printf '%s\n' "$OUTV" | sed -n 's/^FABRIC_WORKSPACE_ID=//p')"
[ -n "$CLUSTER" ] && [ -n "$DATABASE" ] || { echo "No query URI or database came back."; exit 1; }
mkdir -p out
printf 'FABRIC_WORKSPACE_ID=%s\nFABRIC_WORKSPACE_NAME=%s\n' "$WSID" "$WORKSPACE" > out/eventhouse.env
echo "Query URI and database found."

CLUSTER="$CLUSTER" DATABASE="$DATABASE" bash "$HERE/create-sample.sh" "$CSV"
echo "Wrote out/eventhouse.env. Next: bash testdata/kql/live.sh, then pause the capacity."
