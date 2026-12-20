# Live test: Databricks AI/BI dashboards

This is the live test for `sources: - dashboard:`. It reads one dashboard
you already have and works out the right answer to each question on a SQL
warehouse. It creates nothing in the workspace: no dashboard, no table, no
warehouse, no token.

## What you provide

| What | Example | Where it comes from |
| --- | --- | --- |
| Workspace host | `https://adb-1234567890123456.7.azuredatabricks.net` | The address bar on the workspace home page |
| Dashboard ID | `01ef0a1b2c3d4e5f60718293a4b5c6d7` | The part after `/dashboardsv3/` in the dashboard's address |
| SQL warehouse ID | `abcdef0123456789` | SQL Warehouses, the warehouse, Connection details. Leave it out to use the Genie space's warehouse |
| Genie space | `Sales Genie` | The space's title. Only needed for the Genie run, not for the dashboard read |
| Sign-in | a personal access token, or a service principal's client ID and secret | Settings, Developer, Access tokens; or the account console |

The sign-in needs:

- Can View on the dashboard (`CAN_READ` in the API).
- Can Use on the SQL warehouse.
- `SELECT` on every table the dashboard's datasets read, and `USE CATALOG` and `USE SCHEMA` above them.

## What is read

- `GET /api/2.0/lakeview/dashboards/{dashboard_id}`: the dashboard's draft, with its datasets, pages and widgets. Nothing is published or changed.
- `GET /api/2.0/sql/warehouses/{id}`: the warehouse's state, for doctor.
- `POST /api/2.0/sql/statements`: one `SELECT * FROM (<dataset SQL>) AS d LIMIT 0` per dataset, to read its columns, then one `SELECT` per question. Every statement passes `readonly.CheckSelect` first. A dataset whose SQL could write is never sent.

## Cost

No Genie questions are asked by the test in CI. The SQL warehouse runs while
the queries run: a few short statements, at the warehouse's usual DBU rate.
A stopped serverless warehouse starts on the first query and stops itself
after its auto-stop time.

## Commands

From a terminal, with the CLI:

```sh
export DO_NOT_TRACK=1 COUNTERMARK_INTERNAL=1
export DATABRICKS_HOST=https://adb-1234567890123456.7.azuredatabricks.net
export DATABRICKS_TOKEN=...          # or DATABRICKS_CLIENT_ID and DATABRICKS_CLIENT_SECRET
sh testdata/databricks-dashboards/live.sh "Sales Genie" 01ef0a1b2c3d4e5f60718293a4b5c6d7 [warehouse ID]
```

The script runs `init`, `doctor` and `gen` in a new folder and prints the
test file. It asks Genie nothing; to ask the questions too, run
`countermark run` in that folder afterwards.

In GitHub Actions, with the secrets `DATABRICKS_HOST`, `DATABRICKS_TOKEN`
(or `DATABRICKS_CLIENT_ID` and `DATABRICKS_CLIENT_SECRET`), `CM_GENIE_SPACE`,
`CM_DASHBOARD_ID` and, if needed, `CM_DATABRICKS_WAREHOUSE`:

```sh
gh workflow run live.yml -R countermark-dev/countermark -f platform=databricks
```

That runs `TestDashboardLive` in `internal/platform`, which logs each check,
each question with its evidence and right answer, and the skipped widgets by
reason.

## What passes

- doctor's `Dashboard <name>` check is OK and says how many widgets were read.
- `gen` writes at least one grade B test from the dashboard, each with its
  evidence (dashboard, page and widget), and every skipped widget is counted
  with a reason.
- Each right answer matches the number the dashboard shows for that widget,
  checked by eye on the dashboard at its saved filters.
