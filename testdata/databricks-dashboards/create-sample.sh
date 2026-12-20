#!/bin/sh
# Creates the sample AI/BI dashboard for the live test, on the public
# samples catalog (samples.tpch.orders), and gives the test's service
# principal Can View (CAN_READ) on it. It changes nothing else: no table,
# no warehouse, no grant on data. See README.md in this folder.
#
#   sh create-sample.sh
#
# Needs DATABRICKS_HOST, CM_DATABRICKS_WAREHOUSE and CM_SP_APP_ID (the
# service principal's application ID), and an Azure CLI sign-in (az login)
# that can create dashboards in the workspace. The Microsoft Entra token is
# kept in a shell variable, sent to curl on stdin, and never printed or
# written to a file.
set -eu

: "${DATABRICKS_HOST:?set DATABRICKS_HOST to the workspace URL}"
: "${CM_DATABRICKS_WAREHOUSE:?set CM_DATABRICKS_WAREHOUSE to the SQL warehouse ID}"
: "${CM_SP_APP_ID:?set CM_SP_APP_ID to the service principal application ID}"
PY="${PY:-$(command -v python3 || command -v python)}"
# py runs Python, dropping the carriage returns Windows adds to its output.
py() { "$PY" "$@" | tr -d '\r'; }
here=$(cd "$(dirname "$0")" && pwd)
host=$(printf '%s' "$DATABRICKS_HOST" | sed -e 's#/*$##' -e 's#^\([a-z]*://\)\{0,1\}#https://#')

# 2ff814a6-... is the Azure Databricks resource in Microsoft Entra ID.
T=$(az account get-access-token --resource 2ff814a6-3304-4ab8-85cb-cd0e6f879c1d --query accessToken -o tsv | tr -d '\r')
[ -n "$T" ] || { echo "no token from az; run az login" >&2; exit 1; }

# api METHOD PATH [curl arguments]: one call to the workspace REST API.
api() {
  m=$1 p=$2
  shift 2
  printf 'Authorization: Bearer %s\n' "$T" |
    curl -sS --fail-with-body -X "$m" -H @- -H 'Content-Type: application/json' "$host$p" "$@"
}

# The dashboard goes in the signed-in user's home folder.
me=$(api GET /api/2.0/preview/scim/v2/Me | py -c 'import json,sys; print(json.load(sys.stdin)["userName"])')

body=$(py -c '
import json, sys
with open(sys.argv[1], encoding="utf-8") as f:
    dash = json.load(f)
print(json.dumps({
    "display_name": "Countermark sample",
    "warehouse_id": sys.argv[2],
    "parent_path": "/Users/" + sys.argv[3],
    "serialized_dashboard": json.dumps(dash),
}))
' "$here/sample.lvdash.json" "$CM_DATABRICKS_WAREHOUSE" "$me")

id=$(api POST /api/2.0/lakeview/dashboards --data-binary "$body" |
  py -c 'import json,sys; print(json.load(sys.stdin)["dashboard_id"])')
echo "Created the dashboard Countermark sample in /Users/$me" >&2

acl=$(py -c '
import json, sys
print(json.dumps({"access_control_list": [
    {"service_principal_name": sys.argv[1], "permission_level": "CAN_READ"}]}))
' "$CM_SP_APP_ID")
api PATCH "/api/2.0/permissions/dashboards/$id" --data-binary "$acl" >/dev/null
echo "Gave the service principal $CM_SP_APP_ID Can View on it" >&2

echo "Set it as a repository variable:" >&2
echo "  gh variable set CM_DASHBOARD_ID -R countermark-dev/countermark --body $id" >&2
echo "$id"
