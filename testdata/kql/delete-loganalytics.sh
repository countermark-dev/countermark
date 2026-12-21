#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Izusoft Technologies and the Countermark contributors
#
# Cleanup for the KQL live test on Log Analytics. This script DELETES Azure
# resources: exactly the ones create-loganalytics.sh wrote into
# out/loganalytics.env, and nothing else:
#   - the Monitoring Metrics Publisher role assignment on the rule,
#   - the data collection rule,
#   - the workspace, with --force so it isn't kept soft-deleted for 14
#     days (its table, rows and saved searches go with it).
#
#   bash testdata/kql/delete-loganalytics.sh
set -euo pipefail
export MSYS_NO_PATHCONV=1

ENV=out/loganalytics.env
[ -f "$ENV" ] || { echo "No $ENV: nothing to delete."; exit 1; }
# shellcheck disable=SC1090
. "$ENV"
if [ -n "${LA_ROLE_ASSIGNMENT_ID:-}" ]; then
  echo "Deleting the role assignment $LA_ROLE_ASSIGNMENT_ID"
  az role assignment delete --ids "$LA_ROLE_ASSIGNMENT_ID"
fi
if [ -n "${LA_DCR_ID:-}" ]; then
  echo "Deleting the data collection rule $LA_DCR_ID"
  az resource delete --ids "$LA_DCR_ID"
fi
if [ -n "${LA_WORKSPACE_NAME:-}" ]; then
  echo "Deleting the workspace $LA_WORKSPACE_NAME in $LA_RESOURCE_GROUP, for good (--force)"
  az monitor log-analytics workspace delete -g "$LA_RESOURCE_GROUP" -n "$LA_WORKSPACE_NAME" --force true --yes
fi
mv "$ENV" "$ENV.deleted"
echo "Done. $ENV is now $ENV.deleted."
