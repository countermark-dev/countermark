#!/bin/sh
# Live test for Databricks AI/BI dashboards. Reads one dashboard, works out
# the right answers on a SQL warehouse, and asks Genie nothing. Creates
# nothing in the workspace. See README.md in this folder.
#
#   sh live.sh "<Genie space>" <dashboard ID> [warehouse ID]
#
# Needs DATABRICKS_HOST, and DATABRICKS_TOKEN or DATABRICKS_CLIENT_ID and
# DATABRICKS_CLIENT_SECRET, in the environment.
set -eu

space=${1:?the Genie space title}
dashboard=${2:?the dashboard ID}
warehouse=${3:-}
: "${DATABRICKS_HOST:?set DATABRICKS_HOST to the workspace URL}"
export DO_NOT_TRACK=1 COUNTERMARK_INTERNAL=1

dir=$(mktemp -d)
cd "$dir"
echo "Working in $dir"

countermark init --yes --agent "genie:$space" --workspace "$DATABRICKS_HOST" --auth env --source "dashboard=$dashboard"
if [ -n "$warehouse" ]; then
  printf '  warehouse: %s\n' "$warehouse" > warehouse.txt
  # agent.warehouse goes under agent:, after its first line.
  awk -v w="$(cat warehouse.txt)" '{print} /^agent:/{print w}' countermark.yaml > countermark.tmp && mv countermark.tmp countermark.yaml
  rm warehouse.txt
fi
cat countermark.yaml
countermark doctor
countermark gen
cat tests/countermark.tests.yaml
