#!/bin/sh
# Moves the sample dashboard that create-sample.sh made to the trash. It
# deletes nothing else. See README.md in this folder.
#
#   sh delete-sample.sh <dashboard ID>
#
# Needs DATABRICKS_HOST and an Azure CLI sign-in (az login). The Microsoft
# Entra token is kept in a shell variable, sent to curl on stdin, and never
# printed or written to a file.
set -eu
if (set -o pipefail) 2>/dev/null; then set -o pipefail; fi

id=${1:-${CM_DASHBOARD_ID:-}}
[ -n "$id" ] || { echo "usage: sh delete-sample.sh <dashboard ID>" >&2; exit 2; }
: "${DATABRICKS_HOST:?set DATABRICKS_HOST to the workspace URL}"
PY="${PY:-$(command -v python3 || command -v python)}"
# py runs Python, dropping the carriage returns Windows adds to its output.
py() { "$PY" "$@" | tr -d '\r'; }
host=$(printf '%s' "$DATABRICKS_HOST" | sed -e 's#/*$##' -e 's#^\([a-z]*://\)\{0,1\}#https://#')

T=$(az account get-access-token --resource 2ff814a6-3304-4ab8-85cb-cd0e6f879c1d --query accessToken -o tsv | tr -d '\r')
[ -n "$T" ] || { echo "no token from az; run az login" >&2; exit 1; }

api() {
  m=$1 p=$2
  shift 2
  printf 'Authorization: Bearer %s\n' "$T" |
    curl -sS --fail-with-body -X "$m" -H @- -H 'Content-Type: application/json' "$host$p" "$@"
}

# Only the sample is removed: check its name first.
name=$(api GET "/api/2.0/lakeview/dashboards/$id" | py -c 'import json,sys; print(json.load(sys.stdin).get("display_name", ""))')
if [ "$name" != "Countermark sample" ]; then
  echo "dashboard $id is \"$name\", not the sample; nothing deleted" >&2
  exit 1
fi
api DELETE "/api/2.0/lakeview/dashboards/$id" >/dev/null
echo "Moved the dashboard $id (Countermark sample) to the trash"
