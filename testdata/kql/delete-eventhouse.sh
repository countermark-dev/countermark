#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Izusoft Technologies and the Countermark contributors
#
# Cleanup for the KQL live test on a Fabric Eventhouse. It WRITES to your
# Fabric tenant: it deletes the workspace create-eventhouse.sh made, with
# the Eventhouse and KQL database in it, and nothing else. The capacity
# isn't touched: pause or delete it yourself in the Azure portal.
#
#   az login
#   bash testdata/kql/delete-eventhouse.sh
#
# It reads the workspace name from out/eventhouse.env, or WORKSPACE.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [ -f out/eventhouse.env ]; then
  # shellcheck disable=SC1091
  . out/eventhouse.env
fi
WORKSPACE="${WORKSPACE:-${FABRIC_WORKSPACE_NAME:-Countermark KQL Test}}"
if [ -z "${PY:-}" ]; then
  for c in python3 python; do
    if command -v "$c" > /dev/null 2>&1 && "$c" -c '' > /dev/null 2>&1; then PY="$c"; break; fi
  done
fi
[ -n "${PY:-}" ] || { echo "No working Python found. Set PY to one."; exit 1; }
"$PY" "$HERE/fabric-eventhouse.py" delete "$WORKSPACE"
