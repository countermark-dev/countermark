#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Izusoft Technologies and the Countermark contributors
#
# The KQL live test. Countermark only reads here. Set up the data first:
# create-sample.sh for a Kusto database (writes out/kusto.env), or
# create-loganalytics.sh for a Log Analytics workspace (writes
# out/loganalytics.env). See README.md beside this file.
#
#   bash testdata/kql/live.sh                       # KIND=kusto, the default
#   KIND=loganalytics bash testdata/kql/live.sh
#
# In out/<kind>/ it writes hand.yaml (a config written by hand, as in
# countermark.kusto.yaml), starts the stand-in agent, runs countermark init
# with discovery (which writes countermark.yaml), then discover --json,
# doctor, gen, run, report and verify, and saves what each one prints.
#
# Settings, by environment variable:
#   CM          countermark.exe to run (default out/bin/countermark.exe, from
#               the kql-live-bin artifact)
#   AGENT_BIN   the stand-in agent (default out/bin/kql-agent.exe)
#   KQL_AUTH    how Countermark signs in: user, browser sign-in (the default), azure-cli,
#               service-principal or env
#   KQL_CLUSTER, KQL_DATABASE   for kusto, if out/kusto.env isn't there
#   LA_WORKSPACE_ID             for loganalytics, if out/loganalytics.env isn't there
#   FROM_HISTORY  1 to run gen --from-history (default 1 for kusto, 0 for
#               loganalytics)
#
# No token is printed: Countermark signs in itself, and this script never
# asks for one.
set -euo pipefail

KIND="${KIND:-kusto}"
KQL_AUTH="${KQL_AUTH:-user}"
export COUNTERMARK_INTERNAL=1 DO_NOT_TRACK=1
OUT="$(pwd)/out"
CM="${CM:-$OUT/bin/countermark.exe}"
AGENT_BIN="${AGENT_BIN:-$OUT/bin/kql-agent.exe}"
for b in "$CM" "$AGENT_BIN"; do
  [ -x "$b" ] || { echo "No $b. Build both with the kql-live-bin workflow and download them:
  gh workflow run kql-live-bin.yml -R countermark-dev/countermark -f ref=main
  gh run download <run ID> -R countermark-dev/countermark -n kql-live-bin -D out/bin
or set CM and AGENT_BIN."; exit 1; }
done

case "$KIND" in
  kusto)
    if [ -f out/kusto.env ]; then
      # shellcheck disable=SC1091
      . out/kusto.env
    fi
    : "${KQL_CLUSTER:?set KQL_CLUSTER to the query URI, or run create-sample.sh first}"
    : "${KQL_DATABASE:?set KQL_DATABASE to the database name}"
    KQL_CLUSTER="${KQL_CLUSTER%/}"
    DATA="$KQL_CLUSTER/$KQL_DATABASE"
    ENGINE="    cluster: $KQL_CLUSTER
    database: $KQL_DATABASE"
    FROM_HISTORY="${FROM_HISTORY:-1}"
    ;;
  loganalytics)
    if [ -f out/loganalytics.env ]; then
      # shellcheck disable=SC1091
      . out/loganalytics.env
    fi
    : "${LA_WORKSPACE_ID:?set LA_WORKSPACE_ID to the workspace ID, or run create-loganalytics.sh first}"
    DATA="loganalytics:$LA_WORKSPACE_ID"
    ENGINE="    kind: loganalytics
    workspace: $LA_WORKSPACE_ID"
    FROM_HISTORY="${FROM_HISTORY:-0}"
    ;;
  *) echo "KIND is kusto or loganalytics, not $KIND"; exit 1 ;;
esac

DIR="$OUT/$KIND"
mkdir -p "$DIR" && cd "$DIR"
rm -rf countermark.yaml tests
"$CM" version > version.txt 2>&1 || true
cat version.txt

# A config written by hand, the way countermark.kusto.yaml has it.
cat > hand.yaml <<YAML
version: 1
agent:
  kind: http
  url: http://127.0.0.1:8002/ask
  body: { question: "{{question}}" }
  answer: \$.answer
  query: \$.kql
  dialect: kql
sources:
  - auto
engine:
  kql:
$ENGINE
    auth: { method: $KQL_AUTH }
YAML

# The agent starts first, so doctor can check it. It reads the tests file
# once gen has written it.
"$AGENT_BIN" -tests tests/countermark.tests.yaml > agent.log 2>&1 &
AGENT=$!
trap 'kill $AGENT 2>/dev/null || true' EXIT
for _ in $(seq 1 30); do
  curl -fs -X POST -d '{"question":"ping"}' http://127.0.0.1:8002/ask > /dev/null && break
  sleep 1
done

echo "== $KIND: init, with discovery"
"$CM" --no-color init --yes --agent http --workspace http://127.0.0.1:8002/ask \
  --engine kql --data "$DATA" --auth "$KQL_AUTH" 2>&1 | tee init.txt
[ -f countermark.yaml ] || { echo "init wrote no countermark.yaml"; exit 1; }
# The agent says which KQL it ran, so a wrong answer's own query is checked.
sed -i 's/^\(\s*\)answer: \$\.answer$/&\n\1query: $.kql\n\1dialect: kql/' countermark.yaml
cat countermark.yaml

echo "== $KIND: discover --json"
"$CM" --no-color discover --json > discover.json 2> discover.err || true
echo "== $KIND: doctor, on the config init wrote and on hand.yaml"
"$CM" --no-color doctor 2>&1 | tee doctor.txt || true
"$CM" --no-color --config hand.yaml doctor > doctor-hand.txt 2>&1 || true

echo "== $KIND: gen"
if [ "$FROM_HISTORY" = 1 ]; then
  "$CM" --no-color gen --from-history 2>&1 | tee gen.txt
else
  "$CM" --no-color gen 2>&1 | tee gen.txt
fi

echo "== $KIND: run, against the stand-in agent"
set +e
"$CM" --no-color run --no-open --yes 2>&1 | tee run.txt
code=${PIPESTATUS[0]}
set -e
echo "run exited with $code" | tee -a run.txt
# 0: every gate passed, 1: answers failed. Anything else is a problem.
[ "$code" -le 1 ]
"$CM" report --format json --out countermark-report.json
"$CM" report --format md --out countermark-report.md

echo "== $KIND: verify"
"$CM" --no-color verify countermark-report.json 2>&1 | tee verify.txt
echo "Done. Everything is in $DIR."
