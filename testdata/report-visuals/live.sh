#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Izusoft Technologies and the Countermark contributors
#
# The live test for report visuals. It only reads. See README.md beside it.
set -euo pipefail

: "${CM_FABRIC_WORKSPACE:?set it to the data agent's workspace}"
: "${CM_FABRIC_AGENT:?set it to the data agent's name}"
: "${CM_REPORT:?set it to the report's name or ID}"
CM_REPORT_WORKSPACE="${CM_REPORT_WORKSPACE:-$CM_FABRIC_WORKSPACE}"
CM="${CM:-countermark}"
export COUNTERMARK_INTERNAL=1 DO_NOT_TRACK=1

mkdir -p out
cat > countermark.yaml <<EOF
version: 1
agent:
  kind: fabric
  workspace: "${CM_FABRIC_WORKSPACE}"
  name: "${CM_FABRIC_AGENT}"
  discovery: true
sources:
  - report: "${CM_REPORT}"
    workspace: "${CM_REPORT_WORKSPACE}"
EOF
cp countermark.yaml out/

"$CM" doctor | tee out/doctor.txt || true
"$CM" gen --only report --json | tee out/gen.json
cp tests/countermark.tests.yaml out/
"$CM" run --sample 10 --gate 0 --json > out/run.json
echo "Done. Everything is in out/."
