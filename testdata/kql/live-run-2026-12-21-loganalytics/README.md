# KQL live run on Azure Monitor Log Analytics, December 21, 2026

The live test that moved KQL on Azure Monitor Log Analytics to generally available.

- Where: a Log Analytics workspace (pay-as-you-go, daily cap 0.1 GB) in West Europe, with three months of the Online Retail II sample (195,679 rows, 51.6 MB sent) in table `Sales_CL` and the saved functions `NetSales` and `NetSalesBySegment`, made by `create-loganalytics.sh`.
- Sign-in: browser sign-in (`auth: { method: user }`) as a work account, with the `Data.Read` permission on the Log Analytics API.
- Countermark: the 0.5.0 release for Windows.
- How: `KIND=loganalytics bash testdata/kql/live.sh`, against the stand-in agent in `testdata/kql/agent`, which gets some answers wrong on purpose.

Files, as written by that run, with the workspace ID and account replaced by `<workspace ID>` and `<your account>`:

- `doctor.txt`: doctor on the config init wrote, 14 ready.
- `gen.txt`: gen, 175 tests. Log Analytics keeps no query history Countermark can read, so there are no questions from history.
- `run.txt`: the run, score 91, 32 pass and 3 fail among the scored tests.
- `countermark-report.md`: the run's report.
- `verify.txt`: verify on that report: version, config, tests, data and score all the same.

Discovery proposed `net_sales` from the saved function `NetSales` (grade B, scored) and four measures from the table's columns (grade C, not scored), one of them on `_BilledSize`, a column Log Analytics adds to every table.
