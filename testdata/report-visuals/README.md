# Report visuals: the live test

CI tests report visuals against a fake Fabric service and the sample Power BI
project in `sample/`. This is the test on a real tenant, run by hand.

Countermark only reads. One setup script, `create-sample.sh`, writes to
Fabric: it creates the sample semantic model and report the test reads. Run it
on a test workspace.

## What's here

- `sample/`: a Power BI project (PBIP) with a PBIR report, `Sales.Report`, and
  its semantic model, `Sales.SemanticModel`. The data is made up and lives in
  the model itself: 3 products, 3 countries, 12 dates in 2025 and 24 sales, in
  import mode with no connection to anything. The report has 2 pages: cards, a
  new card, a slicer saved on Bikes that a page interaction keeps off one
  card, a column chart, a line chart, a card with a visual filter, a table with
  a visual calculation and a matrix with a Top N filter (both skipped), a
  report filter on 2025 and a page filter that leaves out Germany.
- `create-sample.sh`: setup. Creates the model and the report in a workspace.
- `live.sh`: the test. Part 1 reads the report from `sample/` on disk (the
  folder route, the default). Part 2 reads it from Fabric with Get Report
  Definition (`api: true`).
- `agent/`: a stand-in HTTP agent that answers from the tests file, every
  fourth answer 15% too high. It never connects to Fabric.
- `delete-sample.sh`: cleanup. Deletes the two items `create-sample.sh` made.

## What the owner provides

- A **test workspace** on a Fabric or Power BI capacity, and its ID.
- The **Azure CLI**, signed in (`az login`) as a user with Contributor (or
  higher) on that workspace. Contributor is for creating the sample, and for
  the API route: Microsoft's Get Report Definition API requires it, with the
  write-capable Item.ReadWrite.All scope, even to read.
- The tenant setting **Dataset Execute Queries REST API** on.
- `go`, `curl` and `python3` on the machine.

The folder route on its own needs only Build on the semantic model.

## Exact commands

From the root of the CLI repo, on the `report-visuals` branch:

```sh
az login
bash testdata/report-visuals/create-sample.sh <workspace-id>
bash testdata/report-visuals/live.sh
```

And afterwards, to remove the sample:

```sh
bash testdata/report-visuals/delete-sample.sh
```

`live.sh` builds the CLI and the stand-in agent (or uses `CM=<path>` for a
CLI you built), then runs, with `COUNTERMARK_INTERNAL=1 DO_NOT_TRACK=1`:

1. Folder route, in `out/folder`: `countermark doctor`,
   `countermark gen --only report --json`, `countermark run --no-open --yes`
   against the stand-in agent, `countermark report --format json`, and
   `countermark verify` on that report.
2. API route, in `out/api`: `countermark doctor` and
   `countermark gen --only report --json`, on the same report in Fabric.

Everything each step prints is saved beside its config.

## What each step creates in the workspace

| Step | Creates or changes |
|---|---|
| `create-sample.sh` 1/4 | A semantic model named "Countermark Sample Sales" (Create Semantic Model, with definition parts from `sample/Sales.SemanticModel`) |
| `create-sample.sh` 2/4 | A refresh of that model, so its tables hold the sample rows (Power BI Refresh Dataset). No data source or credential is made: the data is in the model |
| `create-sample.sh` 3/4 | A report named "Countermark Sample Sales" on that model (Create Report, with definition parts from `sample/Sales.Report`, bound to the new model by its ID) |
| `create-sample.sh` 4/4 | Nothing in Fabric. Writes `out/created.env` with the workspace, model and report IDs |
| `live.sh` | Nothing. It lists items, reads the report (part 2 only), and runs DAX queries |
| `delete-sample.sh` | Deletes the report and the model, by the IDs in `out/created.env` |

Each script gets its token from `az account get-access-token`, keeps it in a
file only you can read in a temporary folder, and never prints it.

## What Countermark reads

- Part 1: the report files in `sample/Sales.Report` and the model files in
  `sample/Sales.SemanticModel`, on disk. From Fabric, only the workspace's
  item list (to find the model) and DAX queries through executeQueries.
- Part 2: the same, plus the report's definition from Get Report Definition.

Customer data stays on the machine. `--debug` logs are redacted.

## Cost

Creating, refreshing and querying the sample uses a few seconds of the
capacity. The stand-in agent is local, so no data agent answers are billed.

## Docs

- Get Report Definition: <https://learn.microsoft.com/en-us/rest/api/fabric/report/items/get-report-definition>
- Create Semantic Model: <https://learn.microsoft.com/en-us/rest/api/fabric/semanticmodel/items/create-semantic-model>
- Create Report: <https://learn.microsoft.com/en-us/rest/api/fabric/report/items/create-report>
- Refresh Dataset: <https://learn.microsoft.com/en-us/rest/api/power-bi/datasets/refresh-dataset-in-group>
- Report definition: <https://learn.microsoft.com/en-us/rest/api/fabric/articles/item-management/definitions/report-definition>
- PBIR format: <https://learn.microsoft.com/en-us/power-bi/developer/projects/projects-report>
