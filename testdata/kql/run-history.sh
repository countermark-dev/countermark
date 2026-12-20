#!/usr/bin/env bash
# Sends every query in history.kql to the live-test database once, so
# .show queries lists them as queries people ran. Each one only reads, and
# is sent with request_readonly. Run it yourself, signed in with az login.
#
#   CLUSTER=https://<query URI> DATABASE=<database> ./run-history.sh
set -euo pipefail
: "${CLUSTER:?set CLUSTER to the query URI}"
: "${DATABASE:?set DATABASE to the database name}"
token=$(az account get-access-token --resource https://kusto.kusto.windows.net --query accessToken -o tsv)
n=0
while IFS= read -r q; do
  case "$q" in ""|//*) continue ;; esac
  body=$(jq -n --arg db "$DATABASE" --arg csl "$q" \
    '{db: $db, csl: $csl, properties: {Options: {request_readonly: true, request_app_name: "live-test-history"}}}')
  curl -fsS -o /dev/null -X POST "$CLUSTER/v2/rest/query" \
    -H "Authorization: Bearer $token" -H "Content-Type: application/json" -H "x-ms-app: live-test-history" \
    -d "$body" || echo "failed: $q" >&2
  n=$((n + 1))
done < "$(dirname "$0")/history.kql"
echo "$n queries sent"
