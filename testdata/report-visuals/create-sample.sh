#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Izusoft Technologies and the Countermark contributors
#
# Setup for the report visuals live test. This script WRITES to Fabric: it
# creates one semantic model and one report, both named
# "Countermark Sample Sales", in the workspace you give, from the sample
# Power BI project in sample/. Countermark itself never does this; it only
# reads. Run it once, on a test workspace.
#
#   bash testdata/report-visuals/create-sample.sh <workspace-id>
#
# It signs in with the Azure CLI (az login first) and never prints a token.
# The IDs it creates are written to out/created.env.
set -euo pipefail

WS="${1:?give the workspace ID: bash testdata/report-visuals/create-sample.sh <workspace-id>}"
NAME="${CM_SAMPLE_NAME:-Countermark Sample Sales}"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SAMPLE="$HERE/sample"
FABRIC="https://api.fabric.microsoft.com/v1"
PBI="https://api.powerbi.com/v1.0/myorg"
mkdir -p out
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
chmod 700 "$TMP"

# Tokens go into header files only readable by you, never on screen.
az account get-access-token --resource https://api.fabric.microsoft.com --query accessToken -o tsv |
  sed 's/^/Authorization: Bearer /' > "$TMP/fabric.h"
az account get-access-token --resource https://analysis.windows.net/powerbi/api --query accessToken -o tsv |
  sed 's/^/Authorization: Bearer /' > "$TMP/pbi.h"
chmod 600 "$TMP"/*.h

# call METHOD URL [BODY_FILE] [HEADER_FILE]: writes the body to $TMP/body and
# the headers to $TMP/headers, and prints the HTTP status.
call() {
  local args=(-sS -X "$1" -H "@${4:-$TMP/fabric.h}" -H "Content-Type: application/json" -D "$TMP/headers" -o "$TMP/body" -w '%{http_code}')
  [ -n "${3:-}" ] && args+=(--data-binary "@$3")
  curl "${args[@]}" "$2"
}

# wait_lro: follows a 202 long-running operation to its end.
wait_lro() {
  local loc
  loc="$(grep -i '^location:' "$TMP/headers" | tr -d '\r' | cut -d' ' -f2)"
  [ -n "$loc" ] || return 0
  for _ in $(seq 1 60); do
    sleep 5
    call GET "$loc" > /dev/null
    case "$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1])).get("status",""))' "$TMP/body")" in
      Succeeded) return 0 ;;
      Failed|Undefined) echo "The operation failed:"; cat "$TMP/body"; echo; exit 1 ;;
    esac
  done
  echo "The operation didn't finish in 5 minutes."; exit 1
}

# find_item TYPE: prints the ID of the item named $NAME, if there is one.
find_item() {
  call GET "$FABRIC/workspaces/$WS/items?type=$1" > /dev/null
  python3 -c 'import json,sys
for it in json.load(open(sys.argv[1])).get("value", []):
    if it.get("displayName") == sys.argv[2]:
        print(it["id"])' "$TMP/body" "$NAME"
}

# parts DIR [PBIR_FILE]: the definition parts of a PBIP item folder, as JSON.
parts() {
  python3 - "$1" "$NAME" "${2:-}" <<'PY'
import base64, json, os, sys
d, name, pbir = sys.argv[1], sys.argv[2], sys.argv[3]
out = []
for root, _, files in os.walk(d):
    for f in sorted(files):
        p = os.path.join(root, f)
        rel = os.path.relpath(p, d).replace(os.sep, "/")
        if rel.startswith(".") or rel.endswith(".pbip"):
            continue
        data = open(p, "rb").read()
        if rel == "definition.pbir" and pbir:
            data = open(pbir, "rb").read()
        out.append({"path": rel, "payload": base64.b64encode(data).decode(), "payloadType": "InlineBase64"})
print(json.dumps({"displayName": name, "description": "Sample for the Countermark report visuals live test. Made-up data.", "definition": {"parts": out}}))
PY
}

if [ -n "$(find_item SemanticModel)" ] || [ -n "$(find_item Report)" ]; then
  echo "The workspace already has an item named \"$NAME\". Delete it first (delete-sample.sh), or set CM_SAMPLE_NAME."
  exit 1
fi

echo "1/4 Creating the semantic model \"$NAME\" (import mode, its made-up data is in the model itself)..."
parts "$SAMPLE/Sales.SemanticModel" > "$TMP/model.json"
code="$(call POST "$FABRIC/workspaces/$WS/semanticModels" "$TMP/model.json")"
case "$code" in
  201) ;;
  202) wait_lro ;;
  *) echo "Create semantic model answered $code:"; cat "$TMP/body"; echo; exit 1 ;;
esac
MODEL="$(find_item SemanticModel)"
[ -n "$MODEL" ] || { echo "The semantic model wasn't found after it was created."; exit 1; }
echo "    semantic model $MODEL"

echo "2/4 Refreshing it, so its tables hold the sample rows..."
echo '{"notifyOption":"NoNotification"}' > "$TMP/refresh.json"
code="$(call POST "$PBI/groups/$WS/datasets/$MODEL/refreshes" "$TMP/refresh.json" "$TMP/pbi.h")"
[ "$code" = 202 ] || { echo "Refresh answered $code:"; cat "$TMP/body"; echo; exit 1; }
for _ in $(seq 1 60); do
  sleep 5
  call GET "$PBI/groups/$WS/datasets/$MODEL/refreshes?\$top=1" "" "$TMP/pbi.h" > /dev/null
  st="$(python3 -c 'import json,sys;v=json.load(open(sys.argv[1])).get("value",[]);print(v[0].get("status","") if v else "")' "$TMP/body")"
  case "$st" in
    Completed) break ;;
    Failed|Disabled|Cancelled) echo "The refresh ended $st:"; cat "$TMP/body"; echo; exit 1 ;;
  esac
done
[ "$st" = Completed ] || { echo "The refresh didn't finish in 5 minutes."; exit 1; }

echo "3/4 Creating the report \"$NAME\" on it..."
# The API takes a report bound to a published model by its ID.
printf '{"$schema":"https://developer.microsoft.com/json-schemas/fabric/item/report/definitionProperties/2.0.0/schema.json","version":"4.0","datasetReference":{"byConnection":{"connectionString":"semanticmodelid=%s"}}}\n' "$MODEL" > "$TMP/definition.pbir"
parts "$SAMPLE/Sales.Report" "$TMP/definition.pbir" > "$TMP/report.json"
code="$(call POST "$FABRIC/workspaces/$WS/reports" "$TMP/report.json")"
case "$code" in
  201) ;;
  202) wait_lro ;;
  *) echo "Create report answered $code:"; cat "$TMP/body"; echo; exit 1 ;;
esac
REPORT="$(find_item Report)"
[ -n "$REPORT" ] || { echo "The report wasn't found after it was created."; exit 1; }
echo "    report $REPORT"

echo "4/4 Writing out/created.env"
printf 'CM_WORKSPACE_ID=%s\nCM_MODEL_ID=%s\nCM_REPORT_ID=%s\nCM_SAMPLE_NAME="%s"\n' "$WS" "$MODEL" "$REPORT" "$NAME" > out/created.env
echo "Done. Next: bash testdata/report-visuals/live.sh"
