# KQL live test

This folder sets up a live test of Countermark's KQL support, on a real
service, run by hand from your own machine. Countermark only reads. The
setup scripts are the only things here that write, and only to the
database or workspace they make or that you name. All three options
were run live on December 21, 2026. Their outputs are in
`live-run-2026-12-21` (A, Azure Data Explorer),
`live-run-2026-12-21-eventhouse` (B) and
`live-run-2026-12-21-loganalytics` (C).

There are three ways to run it:

- **A. A free Azure Data Explorer cluster** (`KIND=kusto`): no Azure
  subscription, no cost.
- **B. An Eventhouse in a Fabric workspace** (`KIND=kusto` too): uses the
  workspace's Fabric capacity.
- **C. An Azure Monitor Log Analytics workspace** (`KIND=loganalytics`): in
  an Azure subscription, inside the free 5 GB a month.

## Data

Online Retail II, from the UCI Machine Learning Repository, under Creative
Commons Attribution 4.0 (CC BY 4.0):
https://archive.ics.uci.edu/dataset/502/online+retail+ii

About 1.07 million invoice lines from a UK online shop, December 2009 to
December 2011. An invoice number starting with C is a cancellation, which
setup.kql turns into a Status column with returns as well.

The manual workflow `kql-sample.yml` downloads it, runs `prepare.py` and
uploads the artifact `kql-sample`:

- `sales.csv.gz`: every row, for options A and B.
- `sample-loganalytics.csv`: the rows with InvoiceDate from 2011-09-01 to
  2011-11-30, for option C. Log Analytics bills by the GB, so its sample is
  three months only.
- `sizes.txt`: rows, bytes and SHA-256 of each file.

```sh
gh workflow run kql-sample.yml -R countermark-dev/countermark
gh run list -R countermark-dev/countermark --workflow kql-sample.yml -L 1
gh run download <run ID> -R countermark-dev/countermark -n kql-sample -D sample
```

Or make the CSV yourself: download the workbook from the UCI page, then
`pip install openpyxl` and `python prepare.py online_retail_II.xlsx sales.csv`.

## What it makes

In a Kusto database (options A and B), from setup.kql:

- `SalesRaw`, the rows as downloaded, and `Sales`, with `Status`, `Amount`
  and `LoadedOn` (when the row was loaded) added.
- `Customers`, the current segment of each customer, plus an older row for
  some, marked `IsCurrent == false`.
- Stored function `NetSales()`: net sales, leaving out cancelled and
  returned rows.
- Materialized view `LoadedDaily`: completed sales by `LoadedOn`, a
  different datetime column from `InvoiceDate`.
- Stored function `NetSalesBySegment()`: net sales by segment, through a
  lookup to the current row of each customer only.
- 60 history queries (history.kql), most using net sales, a few using
  gross sales with cancellations and returns in, and some written in ways
  Countermark skips (has, =~, take before summarize, the default join).

In a Log Analytics workspace (option C), from create-loganalytics.sh:

- The custom table `Sales_CL`: `TimeGenerated` plus the columns of `Sales`
  except `LoadedOn` (Invoice, StockCode, Description, Quantity,
  InvoiceDate, Price, Amount, Status, CustomerId, Country). Status and
  Amount are worked out as setup.kql does.
- Two functions, saved searches with function aliases: `NetSales`, as in
  setup.kql, and `NetSalesBySegment`. The workspace has no Customers table,
  so there the segment comes from the row's own country (Domestic for the
  United Kingdom, Export for the rest), and rows with no customer get none.
- No history: Log Analytics keeps none Countermark can read, so live.sh
  runs plain `gen` there.

`TimeGenerated` in Log Analytics: the workspace replaces a TimeGenerated
more than two days before the time it receives the row with the time it
receives it
([Microsoft's page](https://learn.microsoft.com/azure/azure-monitor/logs/data-ingestion-time#check-ingestion-time)),
and every row in the sample is from 2011. So load-loganalytics.py sets
TimeGenerated to the time it sends each row, and keeps InvoiceDate as a
column of its own. The tests read InvoiceDate. The rows stay for the
workspace's 30 days of retention, counted from TimeGenerated.

## What you need

- The Azure CLI, signed in: `az login`. For a personal Microsoft account
  with no Azure subscription (option A), `az login --allow-no-subscriptions`.
- `curl`, and Python 3 (only its standard library). On Windows, if
  `python3` is the Microsoft Store stub, the scripts use `python`; set
  `PY=<path to python.exe>` to choose.
- countermark.exe and the stand-in agent, built in CI (nothing is built on
  your machine):

  ```sh
  gh workflow run kql-live-bin.yml -R countermark-dev/countermark -f ref=main
  gh run list -R countermark-dev/countermark --workflow kql-live-bin.yml -L 1
  gh run download <run ID> -R countermark-dev/countermark -n kql-live-bin -D out/bin
  ```

  Use a ref that has browser sign-in for KQL (`auth: { method: user }`, browser sign-in).
  Until then, run live.sh with `KQL_AUTH=azure-cli`.

Run every command from the root of the CLI repo. Each script writes what it
made to `out/` there.

## Option A: a free Azure Data Explorer cluster

1. Sign in at https://dataexplorer.azure.com/freecluster with a Microsoft
   account and create a free cluster and a database. Copy the cluster's
   query URI from the same page.
2. Load the data, run setup.kql and send the history:

       az login --allow-no-subscriptions
       CLUSTER=https://<query URI> DATABASE=<database> bash testdata/kql/create-sample.sh sample/sales.csv.gz

   It runs setup.kql block 1, loads sales.csv.gz into `SalesRaw` with
   `.ingest inline` in calls of 20,000 rows (about 2 MB each; set
   `BATCH_ROWS` for smaller ones), checks the row count, runs blocks 3 to
   7, sends the 60 history queries, and prints the row counts of
   `SalesRaw`, `Sales`, `Customers` and `LoadedDaily`. If the database
   refuses the materialized view, it says so and goes on: discovery then
   has the two functions and the history. Anything else that fails stops
   it with exit code 1. It writes `out/kusto.env` with the query URI and
   database name.
3. Run the test (Countermark only reads):

       bash testdata/kql/live.sh

4. Afterwards, delete the cluster on its page (see What each script
   creates and deletes).

The free cluster takes up to 10 databases, 100 tables a database and 5
materialized views a database, and about 100 GB of data
([Microsoft's page](https://learn.microsoft.com/azure/data-explorer/start-for-free)).
The test uses one database, three tables and one materialized view.

## Option B: an Eventhouse in Fabric

You need a Fabric capacity you're an admin of, running. A trial capacity
works, and so does an F2 in Azure: resume it for the test and pause it
after, since it bills while it runs.

1. Make the workspace and Eventhouse, and load the sample:

       az login
       CAPACITY=<capacity name> bash testdata/kql/create-eventhouse.sh sample/sales.csv.gz

   It makes the workspace `Countermark KQL Test` (set `WORKSPACE` for
   another name) on that capacity, and the Eventhouse `CountermarkKQL`
   (set `EVENTHOUSE`) in it, which comes with a KQL database of the same
   name. Then it runs `create-sample.sh` on that database, as in option
   A. Running it again uses the workspace and Eventhouse that are there.
   It writes `out/kusto.env` and `out/eventhouse.env`.
2. Run the test (Countermark only reads):

       bash testdata/kql/live.sh

3. Pause the capacity. To delete the workspace with the Eventhouse in it:

       bash testdata/kql/delete-eventhouse.sh

On an Eventhouse, `.show queries` returned none of the 60 history
queries to the account that sent them, so discovery and
`gen --from-history` read no history there. On Azure Data Explorer they
read all of them.

## Option C: a Log Analytics workspace

1. Make the workspace, table, rule and functions, and send the rows:

       az login
       bash testdata/kql/create-loganalytics.sh sample/sample-loganalytics.csv

   Settings by environment variable: `RG` (default `rg-countermark`, which
   must exist), `LOCATION` (default `westeurope`), `LA_NAME` (default
   `law-countermark-kql`) and `DCR_NAME` (default `dcr-countermark-kql`).
   It waits until `Sales_CL | count` shows every row, for up to 20 minutes,
   and prints how many bytes it sent. It writes `out/loganalytics.env`
   with the workspace ID, name, resource group and rule ID. No secrets.
2. Run the test:

       KIND=loganalytics bash testdata/kql/live.sh

3. Afterwards: `bash testdata/kql/delete-loganalytics.sh`.

## What live.sh does

In `out/kusto` or `out/loganalytics`, with `COUNTERMARK_INTERNAL=1` and
`DO_NOT_TRACK=1`:

1. Writes `hand.yaml`, a config written by hand like
   `countermark.kusto.yaml`, with `auth: { method: user }`, browser sign-in.
2. Starts the stand-in agent on http://127.0.0.1:8002/ask.
3. `countermark init --yes --agent http --workspace http://127.0.0.1:8002/ask --engine kql --data <where> --auth user`,
   with discovery, which writes `countermark.yaml`. `<where>` is
   `https://<cluster>/<database>` or `loganalytics:<workspace ID>`. Then it
   adds `query: $.kql` and `dialect: kql` to the agent, so the agent's own
   KQL is checked.
4. `discover --json`, `doctor` (also on `hand.yaml`), `gen` (with
   `--from-history` for a Kusto database), `run --no-open --yes`,
   `report` as JSON and Markdown, and `verify` on the JSON report.

Everything each step prints is saved beside the config: `init.txt`,
`discover.json`, `doctor.txt`, `doctor-hand.txt`, `gen.txt`, `run.txt`,
`verify.txt` and `agent.log`. Settings: `CM` and `AGENT_BIN` for the two
programs (default `out/bin/countermark.exe` and `out/bin/kql-agent.exe`),
`KQL_AUTH` for the sign-in (default `user`, browser sign-in; or `azure-cli`,
`service-principal`, `env`), and `FROM_HISTORY=0` or `1`. No token is
printed: Countermark signs in itself.

What to look for: discover proposes net sales on `Sales` with
`Status !in ("Cancelled", "Returned")` as grade B, gross sales as the
alternative, the lookup only to `IsCurrent == true` rows, and `InvoiceDate`
as the date column, with `LoadedOn` offered only as another date. doctor
shows every check passing, with the read-only properties named. run passes
most tests and fails the few the agent gets wrong on purpose.

## The stand-in agent

`agent/` is a small HTTP agent that answers from the tests file Countermark
wrote. It answers every question right, with the test's own KQL, except
these, on purpose: every test whose number leaves 3 when divided by 8
(t-003, t-011, t-019 and so on) and has a number for an answer. Those get
10% too high, plus 1, with no KQL. It starts before the tests file exists,
so doctor can reach it, and reads the file again whenever it changes. It
never connects to a database.

## What each script creates and deletes

| Script | Creates or changes | Deletes |
|---|---|---|
| `create-sample.sh` (with `load-adx.py`) | In the database you name: tables `SalesRaw`, `Sales`, `Customers`, functions `NetSales` and `NetSalesBySegment`, materialized view `LoadedDaily`, and 60 read-only history queries. Refuses to load if `SalesRaw` already has rows. Writes `out/kusto.env` | Nothing |
| `create-loganalytics.sh` (with `load-loganalytics.py`) | In the resource group: one Log Analytics workspace (PerGB2018, 30-day retention, daily cap 0.1 GB) with table `Sales_CL` and two saved searches, one data collection rule of kind Direct (its own ingestion endpoint, so no data collection endpoint), one Monitoring Metrics Publisher role assignment on that rule for you, and the sample rows. Writes `out/loganalytics.env` | Nothing |
| `create-eventhouse.sh` (with `fabric-eventhouse.py`) | On the capacity you name: workspace `Countermark KQL Test` and Eventhouse `CountermarkKQL` with its KQL database, if they aren't there, then what `create-sample.sh` makes in that database. Writes `out/kusto.env` and `out/eventhouse.env` | Nothing |
| `live.sh` | Nothing on the service: Countermark only reads. Files in `out/<kind>` | Nothing |
| `delete-sample.sh` | Nothing | Nothing by default: it prints how to delete the free cluster, which only its owner can do, at https://dataexplorer.azure.com/freecluster (My cluster, Delete cluster). With `--drop`: the tables, functions and materialized view create-sample.sh made |
| `delete-eventhouse.sh` | Nothing | The workspace named in `out/eventhouse.env`, with everything in it. Not the capacity |
| `delete-loganalytics.sh` | Nothing | Exactly what `out/loganalytics.env` names: the role assignment, the rule, and the workspace with `--force`, so it isn't kept soft-deleted (its table, rows and saved searches go with it) |

Tokens: the scripts get them from `az account get-access-token` and keep
them in memory. None is printed, written to a file or put on a command
line.

## Cost

- **Option A, the free cluster:** nothing. It needs no Azure subscription.
- **Option B, an Eventhouse:** the workspace's Fabric capacity while it
  runs. An F2 in Azure bills by the hour it runs, about $0.42 an hour in UK
  South in December 2026. Setup and the test took about 13 minutes.
  Check the Fabric Capacity Metrics app for what it used.
- **Option C, Log Analytics:** the first 5 GB of data a month are free on
  pay-as-you-go, per billing account. The sample is under 20 MB of CSV
  (`sizes.txt` in the artifact has the exact size), and the JSON
  create-loganalytics.sh sends is about three times that: 51.6 MB on
  December 21, 2026. The workspace's daily
  cap of 0.1 GB stops ingestion past that each day, so the test stays
  inside the free 5 GB if nothing else in the billing account uses it.
  Retention is 30 days, which is free. Queries are free. The rule and the
  role assignment cost nothing. To see what was billed, the next day, run
  `Usage | where DataType == "Sales_CL" | summarize MB = sum(Quantity)` in
  the workspace.

## Docs

- Free cluster: <https://learn.microsoft.com/azure/data-explorer/start-for-free>
- `.ingest inline`: <https://learn.microsoft.com/kusto/management/data-ingestion/ingest-inline>
- Logs Ingestion API: <https://learn.microsoft.com/azure/azure-monitor/logs/logs-ingestion-api-overview>
- Its limits (1 MB a call): <https://learn.microsoft.com/azure/azure-monitor/fundamentals/service-limits#logs-ingestion-api>
- Log Analytics pricing: <https://azure.microsoft.com/pricing/details/monitor/>
