# Report visuals: the live test

CI tests report visuals against a fake Fabric service. This is the test on a
real tenant, run by hand by someone with access. It only reads: nothing is
created, changed or deleted in Fabric, and no new resource is needed.

## The question for the owner

Which report? Give its name (or ID) and its workspace. A good one has a few
cards, a table or matrix, a bar or line chart, at least one slicer saved on a
value, and a page filter.

## What the owner provides

- **The report**: its name or ID, and the workspace it's in. It must be saved
  in the PBIR format. A report saved in PBIR-Legacy is refused with a note;
  opening it in the Power BI service and saving it again converts it.
- **The data agent** Countermark asks: its workspace and name. Any agent on
  the report's semantic model works.
- **A sign-in** with:
  - Contributor (or higher) on the report's workspace. Microsoft's Get Report
    Definition API asks for read and write permission on the report, even to
    read it.
  - Read and Build on the report's semantic model, for executeQueries.
  - The tenant setting "Dataset Execute Queries REST API" on.
  - Item.ReadWrite.All, which Countermark asks for only with the OK in
    `agent.discovery: true`. Fabric requires it even to read a definition.
    Countermark's Fabric client refuses any request that isn't a read.

## Exact commands

From an empty folder, with the CLI built from the `report-visuals` branch:

```sh
export COUNTERMARK_INTERNAL=1 DO_NOT_TRACK=1
export CM_FABRIC_WORKSPACE="<agent workspace>" CM_FABRIC_AGENT="<agent name>"
export CM_REPORT="<report name or ID>" CM_REPORT_WORKSPACE="<report workspace>"
bash testdata/report-visuals/live.sh
```

`live.sh` writes `countermark.yaml`, then runs:

1. `countermark doctor`: the sign-in, the report read, how many visuals give
   questions, and the permission that's missing, if any.
2. `countermark gen --only report --json`: the questions, and every visual
   skipped with its reason.
3. `countermark run --sample 10 --gate 0`: a trial of 10 questions to the
   agent. Check the cost before asking more.

Everything is saved under `out/`: the config, doctor's output, the tests
file, gen's JSON and the run's report.

## What is read

- The report's definition, once, through Get Report Definition (a POST that
  changes nothing, then polls of the long-running operation it starts).
- The workspace's item list, to find the report and its semantic model.
- The semantic model's definition, with the same OK, for hierarchy levels,
  calculation groups and units. Without it, the report is still read.
- DAX queries through executeQueries: one for each grouped visual's rows, and
  one for each question's right answer, all checked read-only first.
- The agent's answers to the 10 trial questions.

Customer data stays on the machine running the test. `--debug` logs are
redacted.

## Cost

Reading the report and running DAX costs nothing beyond the capacity's
normal use. Each question to the agent is charged by Fabric as data agent
use: about $0.05 an answer was measured on Fabric data agents, so the 10
question trial is about $0.50. Check the capacity's metrics after the trial,
before a full run.

## Docs

- Get Report Definition: <https://learn.microsoft.com/en-us/rest/api/fabric/report/items/get-report-definition>
- Report definition: <https://learn.microsoft.com/en-us/rest/api/fabric/articles/item-management/definitions/report-definition>
- PBIR format: <https://learn.microsoft.com/en-us/power-bi/developer/projects/projects-report>
- PBIR JSON schemas: <https://github.com/microsoft/json-schemas/tree/main/fabric/item/report/definition>
