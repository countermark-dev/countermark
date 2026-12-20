# Live test: Databricks AI/BI dashboards

This is the live test for `sources: - dashboard:`. It reads one dashboard
and works out the right answer to each question on a SQL warehouse. The test
itself creates nothing in the workspace and asks Genie nothing.

`create-sample.sh` makes a small dashboard to test against, and
`delete-sample.sh` removes it. You run both by hand, from your own machine.
CI only reads.

## What you provide

| What | Example | Where it comes from |
| --- | --- | --- |
| Workspace host | `https://adb-1234567890123456.7.azuredatabricks.net` | The address bar on the workspace home page |
| SQL warehouse ID | `abcdef0123456789` | SQL Warehouses, the warehouse, Connection details |
| Service principal | its application ID and an OAuth secret | Settings, Identity and access, Service principals, in the workspace |
| Dashboard ID | `01ef0a1b2c3d4e5f60718293a4b5c6d7` | Printed by `create-sample.sh`, or the part after `/dashboardsv3/` in a dashboard's address |
| Genie space (optional) | `Sales Genie` | The space's title. Without it, the dashboard test runs on the SQL warehouse alone and the Genie test skips |

The service principal signs in with OAuth machine-to-machine: its client ID
and secret, exchanged for a token at the workspace's `/oidc/v1/token`. It
needs:

- The **Workspace access** entitlement (`workspace-access`). Without it,
  reading a dashboard returns 403 even with Can View; Databricks SQL
  access (`databricks-sql-access`) alone isn't enough. A workspace admin
  turns it on under Settings, Identity and access, Service principals, the
  service principal, Configurations.
- Can View on the dashboard (`CAN_READ` in the API). `create-sample.sh`
  gives it this on the sample.
- Can Use on the SQL warehouse.
- Read access to the tables behind the dashboard's datasets. The sample
  reads `samples.tpch.orders`. The `samples` catalog is readable by every
  workspace user, so no grant is needed. If your workspace has taken that
  away, a metastore admin can run this in the SQL editor (put the service
  principal's application ID in the backticks):

  ```sql
  GRANT USE CATALOG ON CATALOG samples TO `<application ID>`;
  GRANT USE SCHEMA, SELECT ON SCHEMA samples.tpch TO `<application ID>`;
  ```

  The scripts don't run this grant.

## The sample dashboard

`sample.lvdash.json` is the sample's definition. `create-sample.sh` sends it
to `POST /api/2.0/lakeview/dashboards` as "Countermark sample" in your home
folder. Your home folder only exists once you have opened the workspace in
a browser; until then the script uses `/Shared`. Set `CM_DASHBOARD_PARENT`
to put it somewhere else. It has two pages:

| Page | Widget | What Countermark does |
| --- | --- | --- |
| Overview | Total order value (counter) | Asks the total order price |
| Overview | Number of orders (counter) | Asks the number of orders |
| Overview | Customers (counter) | Asks the number of distinct customers |
| Overview | Order value by priority (bar) | Asks the top 3 priorities by total price |
| Overview | Order value by month (line) | Asks the top 3 months by total price |
| Finished orders | Finished orders (counter, under a status filter saved at `F`) | Asks the number of orders with order status F |
| Finished orders | Value at the chosen priority (counter) | Skipped: parameter with no saved value |
| Finished orders | Text box | Skipped: no number to ask about |

So a good run has 6 questions and 2 skipped widgets. `TestPlanSampleDashboard`
in `internal/databricks` checks the same plan in CI, with no workspace.

## Steps

1. Sign in to Azure as a user who can create dashboards in the workspace:
   `az login`.
2. Create the sample and give the service principal Can View on it:

   ```sh
   export DATABRICKS_HOST=https://adb-1234567890123456.7.azuredatabricks.net
   export CM_DATABRICKS_WAREHOUSE=abcdef0123456789
   export CM_SP_APP_ID=00000000-0000-0000-0000-000000000000
   sh testdata/databricks-dashboards/create-sample.sh
   ```

   It prints the dashboard ID last, and stops with an error if the
   dashboard wasn't created. The Entra token stays in a shell
   variable and goes to curl on stdin. It is never printed or written to a
   file. Set `PY` if your Python isn't `python3` or `python`.
3. Set the repository variables and the one secret. These are names only.
   Leave out any that are already set:

   ```sh
   gh variable set DATABRICKS_HOST -R countermark-dev/countermark --body "$DATABRICKS_HOST"
   gh variable set DATABRICKS_CLIENT_ID -R countermark-dev/countermark --body "$CM_SP_APP_ID"
   gh variable set CM_DATABRICKS_WAREHOUSE -R countermark-dev/countermark --body "$CM_DATABRICKS_WAREHOUSE"
   gh variable set CM_DASHBOARD_ID -R countermark-dev/countermark --body <dashboard ID>
   gh secret set DATABRICKS_CLIENT_SECRET -R countermark-dev/countermark   # paste it when asked
   ```

   `CM_GENIE_SPACE` is optional. Without it, `TestGenieLive` skips.
4. Run the live workflow:

   ```sh
   gh workflow run live.yml -R countermark-dev/countermark --ref databricks-dashboards -f platform=databricks
   gh run watch -R countermark-dev/countermark "$(gh run list -R countermark-dev/countermark -w live.yml -L 1 --json databaseId -q '.[0].databaseId')"
   ```

   That runs `TestDashboardLive` in `internal/platform`. It logs each doctor
   check, each question with its evidence and right answer, and the skipped
   widgets by reason.
5. When you're done, remove the sample:

   ```sh
   sh testdata/databricks-dashboards/delete-sample.sh <dashboard ID>
   ```

   It checks the dashboard is the one called "Countermark sample", then moves
   it to the trash.

## What is read

- `GET /api/2.0/lakeview/dashboards/{dashboard_id}`: the dashboard's draft, with its datasets, pages and widgets. Nothing is published or changed.
- `GET /api/2.0/sql/warehouses/{id}`: the warehouse's state, for doctor.
- `POST /api/2.0/sql/statements`: one `SELECT * FROM (<dataset SQL>) AS d LIMIT 0` per dataset, to read its columns, then one `SELECT` per question. Every statement passes `readonly.CheckSelect` first. A dataset whose SQL could write is never sent.

## Cost

No Genie questions are asked. The SQL warehouse runs while the queries run:
about ten short statements over `samples.tpch.orders`, at the warehouse's
usual DBU rate. A stopped serverless warehouse starts on the first query and
stops itself after its auto-stop time. The sample dashboard costs nothing
while nobody opens it.

## From a terminal, with the CLI

To try the same read with the CLI instead of the test:

```sh
export DO_NOT_TRACK=1 COUNTERMARK_INTERNAL=1
export DATABRICKS_HOST=https://adb-1234567890123456.7.azuredatabricks.net
export DATABRICKS_CLIENT_ID=... DATABRICKS_CLIENT_SECRET=...
sh testdata/databricks-dashboards/live.sh "Sales Genie" 01ef0a1b2c3d4e5f60718293a4b5c6d7 [warehouse ID]
```

The script runs `init`, `doctor` and `gen` in a new folder and prints the
test file. It asks Genie nothing. To ask the questions too, run
`countermark run` in that folder afterwards.

## What passes

- doctor's `Dashboard <name>` check is OK and says how many widgets were read.
- `gen` writes at least one grade B test from the dashboard, each with its
  evidence (dashboard, page and widget), and every skipped widget is counted
  with a reason. For the sample: 6 tests, and 2 widgets skipped.
- Each right answer matches the number the dashboard shows for that widget,
  checked by eye on the dashboard at its saved filters.
