# KQL live test

This folder sets up a KQL database for a live test of Countermark's KQL
support. Nothing here has been run against a real service. Countermark
itself only reads: the control commands below are for you to run, by hand,
in the database's query editor.

## Data

Online Retail II, from the UCI Machine Learning Repository, under Creative
Commons Attribution 4.0 (CC BY 4.0):
https://archive.ics.uci.edu/dataset/502/online+retail+ii

About 1.07 million invoice lines from a UK online shop, December 2009 to
December 2011. An invoice number starting with C is a cancellation, which
setup.kql turns into a Status column with returns as well.

## What it creates

In one KQL database:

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

## Two options

**A. A free Azure Data Explorer cluster.** Sign in at
https://dataexplorer.azure.com/freecluster with a Microsoft account and
create a free cluster and a database. It needs no Azure subscription and
costs nothing. It creates one cluster and one database under your account,
which you can delete from the same page.

**B. An Eventhouse in your existing Fabric workspace.** In the workspace,
add an Eventhouse; it comes with a KQL database. It creates an Eventhouse
and a KQL database in that workspace and nothing outside it. It uses the
workspace's Fabric capacity while it runs: check the Fabric Capacity
Metrics app for what it used, and delete the Eventhouse after the test.
The query URI is on the KQL database's details page.

## Steps

1. Download the workbook from the UCI page above and make the CSV:

       pip install openpyxl
       python prepare.py online_retail_II.xlsx sales.csv

2. In the database's query editor, run the blocks of setup.kql in order.
   Step 2 there loads sales.csv with Get data > Local file. If the
   database refuses the materialized view in step 6, go on without it:
   discovery then has the two functions and the history.
3. Send the history queries, signed in with `az login`:

       CLUSTER=https://<query URI> DATABASE=<database> ./run-history.sh

4. Run Countermark (it only reads):

       export KQL_CLUSTER=https://<query URI> KQL_DATABASE=<database>
       countermark doctor --config countermark.kusto.yaml
       countermark discover --config countermark.kusto.yaml --json
       countermark gen --config countermark.kusto.yaml

What to look for: discover proposes net sales on `Sales` with
`Status !in ("Cancelled", "Returned")` as grade B, gross sales as the
alternative, the lookup only to `IsCurrent == true` rows, and `InvoiceDate`
as the date column, with `LoadedOn` offered only as another date. doctor
shows every check passing, with the read-only properties named.
