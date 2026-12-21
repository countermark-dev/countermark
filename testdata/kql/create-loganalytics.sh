#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Izusoft Technologies and the Countermark contributors
#
# Setup for the KQL live test on an Azure Monitor Log Analytics workspace
# (option C in README.md). This script CREATES Azure resources and WRITES
# data, in the resource group you give:
#   1. a Log Analytics workspace (pay-as-you-go PerGB2018, 30-day
#      retention, daily cap 0.1 GB),
#   2. the custom table Sales_CL in it,
#   3. a data collection rule of kind Direct for the Logs Ingestion API
#      (it has its own ingestion endpoint, so no data collection endpoint),
#   4. a Monitoring Metrics Publisher role assignment on that rule for you,
#   5. the rows of sample-loganalytics.csv, sent through that rule,
#   6. two saved searches with function aliases, NetSales and
#      NetSalesBySegment.
# Countermark itself never does any of this; it only reads.
#
#   az login
#   bash testdata/kql/create-loganalytics.sh <path to sample-loganalytics.csv>
#
# Settings, by environment variable: RG (default rg-countermark), LOCATION
# (westeurope), LA_NAME (law-countermark-kql), DCR_NAME
# (dcr-countermark-kql). What it made goes into out/loganalytics.env, with
# no secrets; delete-loganalytics.sh deletes exactly that. Tokens stay in
# memory: the Azure CLI and load-loganalytics.py fetch them, and none is
# printed, written to a file or put on a command line.
set -euo pipefail
# Git Bash would turn /subscriptions/... arguments into Windows paths.
export MSYS_NO_PATHCONV=1

CSV="${1:?give the path to sample-loganalytics.csv: bash testdata/kql/create-loganalytics.sh <path>}"
[ -f "$CSV" ] || { echo "No file at $CSV"; exit 1; }
RG="${RG:-rg-countermark}"
LOCATION="${LOCATION:-westeurope}"
LA_NAME="${LA_NAME:-law-countermark-kql}"
DCR_NAME="${DCR_NAME:-dcr-countermark-kql}"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [ -z "${PY:-}" ]; then
  for c in python3 python; do
    if command -v "$c" > /dev/null 2>&1 && "$c" -c '' > /dev/null 2>&1; then PY="$c"; break; fi
  done
fi
[ -n "${PY:-}" ] || { echo "No working Python found. Set PY to one."; exit 1; }
mkdir -p out
ENV=out/loganalytics.env
[ ! -f "$ENV" ] || { echo "$ENV exists: an earlier setup is still there. Run delete-loganalytics.sh first."; exit 1; }

SUB="$(az account show --query id -o tsv)"
az group show -n "$RG" --query id -o tsv > /dev/null || { echo "No resource group $RG in subscription $SUB. Make it, or set RG."; exit 1; }
if az monitor log-analytics workspace show -g "$RG" -n "$LA_NAME" --query id -o tsv > /dev/null 2>&1; then
  echo "A workspace named $LA_NAME is already in $RG. Delete it first, or set LA_NAME."; exit 1
fi
echo "Subscription $SUB, resource group $RG, region $LOCATION"

# save KEY VALUE: adds a line to out/loganalytics.env as soon as a thing exists,
# so delete-loganalytics.sh can clean up after a setup that stopped halfway.
save() { printf '%s=%s\n' "$1" "$2" >> "$ENV"; }
save LA_RESOURCE_GROUP "$RG"

echo "1/6 Workspace $LA_NAME (PerGB2018, 30-day retention, daily cap 0.1 GB)..."
WS_RID="$(az monitor log-analytics workspace create -g "$RG" -n "$LA_NAME" -l "$LOCATION" \
  --sku PerGB2018 --retention-time 30 --quota 0.1 --query id -o tsv)"
save LA_WORKSPACE_NAME "$LA_NAME"
save LA_WORKSPACE_RESOURCE_ID "$WS_RID"
WS_ID="$(az monitor log-analytics workspace show -g "$RG" -n "$LA_NAME" --query customerId -o tsv)"
save LA_WORKSPACE_ID "$WS_ID"
echo "    workspace ID $WS_ID"

echo "2/6 Table Sales_CL..."
cat > out/la-table.json <<JSON
{"properties": {"retentionInDays": 30, "totalRetentionInDays": 30, "schema": {"name": "Sales_CL", "columns": [
  {"name": "TimeGenerated", "type": "dateTime"},
  {"name": "Invoice", "type": "string"},
  {"name": "StockCode", "type": "string"},
  {"name": "Description", "type": "string"},
  {"name": "Quantity", "type": "long"},
  {"name": "InvoiceDate", "type": "dateTime"},
  {"name": "Price", "type": "real"},
  {"name": "Amount", "type": "real"},
  {"name": "Status", "type": "string"},
  {"name": "CustomerId", "type": "long"},
  {"name": "Country", "type": "string"}
]}}}
JSON
az rest --method put --uri "https://management.azure.com${WS_RID}/tables/Sales_CL?api-version=2022-10-01" \
  --body @out/la-table.json --output none
# The table is made in the background; the rule needs it in place.
for _ in $(seq 1 30); do
  st="$(az rest --method get --uri "https://management.azure.com${WS_RID}/tables/Sales_CL?api-version=2022-10-01" --query properties.provisioningState -o tsv 2>/dev/null || true)"
  [ "$st" = Succeeded ] && break
  sleep 10
done
[ "$st" = Succeeded ] || { echo "Table Sales_CL isn't ready after 5 minutes (state: ${st:-unknown})."; exit 1; }

echo "3/6 Data collection rule $DCR_NAME (kind Direct)..."
cat > out/la-dcr.json <<JSON
{"location": "$LOCATION", "kind": "Direct", "properties": {
  "description": "Countermark KQL live test: sample rows into Sales_CL",
  "streamDeclarations": {"Custom-Sales": {"columns": [
    {"name": "TimeGenerated", "type": "datetime"},
    {"name": "Invoice", "type": "string"},
    {"name": "StockCode", "type": "string"},
    {"name": "Description", "type": "string"},
    {"name": "Quantity", "type": "long"},
    {"name": "InvoiceDate", "type": "datetime"},
    {"name": "Price", "type": "real"},
    {"name": "Amount", "type": "real"},
    {"name": "Status", "type": "string"},
    {"name": "CustomerId", "type": "long"},
    {"name": "Country", "type": "string"}
  ]}},
  "destinations": {"logAnalytics": [{"workspaceResourceId": "$WS_RID", "name": "workspace"}]},
  "dataFlows": [{"streams": ["Custom-Sales"], "destinations": ["workspace"], "transformKql": "source", "outputStream": "Custom-Sales_CL"}]
}}
JSON
DCR_ID="/subscriptions/$SUB/resourceGroups/$RG/providers/Microsoft.Insights/dataCollectionRules/$DCR_NAME"
az rest --method put --uri "https://management.azure.com${DCR_ID}?api-version=2023-03-11" \
  --body @out/la-dcr.json --output none
save LA_DCR_NAME "$DCR_NAME"
save LA_DCR_ID "$DCR_ID"
IMMUTABLE="$(az rest --method get --uri "https://management.azure.com${DCR_ID}?api-version=2023-03-11" --query properties.immutableId -o tsv)"
ENDPOINT="$(az rest --method get --uri "https://management.azure.com${DCR_ID}?api-version=2023-03-11" --query properties.endpoints.logsIngestion -o tsv)"
[ -n "$IMMUTABLE" ] && [ -n "$ENDPOINT" ] || { echo "The rule has no immutable ID or ingestion endpoint."; exit 1; }
save LA_DCR_IMMUTABLE_ID "$IMMUTABLE"
save LA_INGEST_ENDPOINT "$ENDPOINT"
echo "    $IMMUTABLE at $ENDPOINT"

echo "4/6 Monitoring Metrics Publisher on the rule, for you..."
ME="$(az ad signed-in-user show --query id -o tsv)"
ROLE_ID="$(az role assignment create --assignee-object-id "$ME" --assignee-principal-type User \
  --role "Monitoring Metrics Publisher" --scope "$DCR_ID" --query id -o tsv)"
save LA_ROLE_ASSIGNMENT_ID "$ROLE_ID"

echo "5/6 Rows from $CSV (the role can take a few minutes to apply; the script waits)..."
ROWS=$(($(wc -l < "$CSV") - 1))
echo "    $ROWS rows, $(wc -c < "$CSV") bytes of CSV"
"$PY" "$HERE/load-loganalytics.py" ingest "$ENDPOINT" "$IMMUTABLE" "$CSV"
"$PY" "$HERE/load-loganalytics.py" count "$WS_ID" "$ROWS"

echo "6/6 Functions NetSales and NetSalesBySegment (saved searches with function aliases)..."
function_save() {
  "$PY" - "$1" "$2" "$3" > out/la-function.json <<'PY'
import json, sys
name, doc, query = sys.argv[1:4]
print(json.dumps({"properties": {"category": "finance", "displayName": name, "functionAlias": name,
                                 "query": query, "version": 2, "tags": [{"name": "description", "value": doc}]}}))
PY
  az rest --method put --uri "https://management.azure.com${WS_RID}/savedSearches/countermark-$(echo "$1" | tr '[:upper:]' '[:lower:]')?api-version=2020-08-01" \
    --body @out/la-function.json --output none
}
function_save NetSales "Net sales by day, without cancellations and returns" \
  'Sales_CL | where Status !in ("Cancelled", "Returned") | summarize net_sales = sum(Amount) by bin(InvoiceDate, 1d)'
# The workspace has no Customers table: the segment comes from the row's
# country, as setup.kql makes it, and rows with no customer get none.
function_save NetSalesBySegment "Net sales by customer segment" \
  'Sales_CL | where Status !in ("Cancelled", "Returned") | extend Segment = case(isnull(CustomerId), "", Country == "United Kingdom", "Domestic", "Export") | summarize net_sales = sum(Amount) by Segment'
rm -f out/la-table.json out/la-dcr.json out/la-function.json

echo "Done. What was made is in $ENV:"
cat "$ENV"
echo "Check the size billed tomorrow, in the workspace: Usage | where DataType == \"Sales_CL\" | summarize MB = sum(Quantity)"
echo "Next: KIND=loganalytics bash testdata/kql/live.sh"
