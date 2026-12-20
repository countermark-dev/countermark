#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Izusoft Technologies and the Countermark contributors
#
# Cleanup for the report visuals live test. This script WRITES to Fabric: it
# deletes the report and the semantic model create-sample.sh made, by the
# IDs in out/created.env, and nothing else. It never prints a token.
#
#   bash testdata/report-visuals/delete-sample.sh
set -euo pipefail

[ -f out/created.env ] || { echo "No out/created.env: nothing to delete."; exit 1; }
# shellcheck disable=SC1091
. out/created.env
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
chmod 700 "$TMP"
# The token stays in memory and reaches curl through a pipe: never in a file.
FABRIC_TOKEN="$(az account get-access-token --resource https://api.fabric.microsoft.com --query accessToken -o tsv)"
for kind in reports:"$CM_REPORT_ID" semanticModels:"$CM_MODEL_ID"; do
  code="$(printf 'Authorization: Bearer %s\n' "$FABRIC_TOKEN" | curl -sS -X DELETE -H @- -o /dev/null -w '%{http_code}' \
    "https://api.fabric.microsoft.com/v1/workspaces/$CM_WORKSPACE_ID/${kind%%:*}/${kind#*:}")"
  echo "Deleted ${kind%%:*} ${kind#*:}: HTTP $code"
done
