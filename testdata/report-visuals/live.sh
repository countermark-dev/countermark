#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Izusoft Technologies and the Countermark contributors
#
# The live test for report visuals. Countermark only reads here. Run
# create-sample.sh first: it makes the sample model and report this test
# reads, and writes out/created.env. See README.md beside this file.
#
#   bash testdata/report-visuals/live.sh
#
# Part 1, the folder route (the default): reads the report from the sample
# Power BI project on disk, works out right answers with executeQueries on
# the published sample model, asks a local stand-in agent, and verifies.
# Part 2, the API route: reads the same report from Fabric with Get Report
# Definition (api: true), which Microsoft allows only with Contributor and
# Item.ReadWrite.All.
#
# Sign-in is the Azure CLI's (az login first). No token is printed.
set -euo pipefail

[ -f out/created.env ] || { echo "No out/created.env: run create-sample.sh <workspace-id> first."; exit 1; }
# shellcheck disable=SC1091
. out/created.env
# pwd -W gives a Windows path under Git Bash, which a Windows countermark.exe can open.
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && (pwd -W 2>/dev/null || pwd))"
ROOT="$(cd "$HERE/../.." && pwd)"
export COUNTERMARK_INTERNAL=1 DO_NOT_TRACK=1
OUT="$(pwd)/out"
CM="${CM:-$OUT/countermark}"
if [ ! -x "$CM" ]; then
  (cd "$ROOT" && go build -o "$OUT/countermark" ./cmd/countermark)
  CM="$OUT/countermark"
fi
AGENT_BIN="${AGENT_BIN:-$OUT/report-agent}"
if [ ! -x "$AGENT_BIN" ]; then
  (cd "$ROOT" && go build -o "$OUT/report-agent" ./testdata/report-visuals/agent)
  AGENT_BIN="$OUT/report-agent"
fi

# ---- Part 1: the folder route ----
mkdir -p "$OUT/folder" && cd "$OUT/folder"
cat > countermark.yaml <<YAML
version: 1
agent:
  kind: http
  url: http://127.0.0.1:8001/ask
  body: { question: "{{question}}" }
  answer: $.answer
engine:
  powerbi:
    workspace: ${CM_WORKSPACE_ID}
auth:
  method: azure-cli
sources:
  - report: ${CM_SAMPLE_NAME}
    path: ${HERE}/sample/Sales.Report
    model: ${CM_MODEL_ID}
YAML
# The agent starts first, so doctor can check it. It reads the tests file
# once gen has written it.
"$AGENT_BIN" -tests tests/countermark.tests.yaml > agent.log 2>&1 &
AGENT=$!
trap 'kill $AGENT 2>/dev/null || true' EXIT
for _ in $(seq 1 30); do
  curl -fs -X POST -d '{"question":"ping"}' http://127.0.0.1:8001/ask > /dev/null && break
  sleep 1
done
echo "== folder route: doctor"
"$CM" --no-color doctor 2>&1 | tee doctor.txt || true
echo "== folder route: gen --only report"
"$CM" --no-color gen --only report 2>&1 | tee gen.txt
echo "== folder route: run"
set +e
"$CM" --no-color run --no-open --yes 2>&1 | tee run.txt
code=${PIPESTATUS[0]}
set -e
echo "run exited with $code"
[ "$code" -le 1 ]
"$CM" report --format json --out countermark-report.json
echo "== folder route: verify"
"$CM" --no-color verify countermark-report.json 2>&1 | tee verify.txt

# ---- Part 2: the API route, same workspace ----
mkdir -p "$OUT/api" && cd "$OUT/api"
cat > countermark.yaml <<YAML
version: 1
agent:
  kind: http
  url: http://127.0.0.1:8001/ask
  body: { question: "{{question}}" }
  answer: $.answer
engine:
  powerbi:
    workspace: ${CM_WORKSPACE_ID}
    discovery: true
auth:
  method: azure-cli
sources:
  - report: ${CM_REPORT_ID}
    api: true
YAML
echo "== API route: doctor"
"$CM" --no-color doctor 2>&1 | tee doctor.txt || true
echo "== API route: gen --only report"
"$CM" --no-color gen --only report --json > gen.json 2> gen.err
cat gen.json
echo "Done. Everything is in $OUT/folder and $OUT/api."
