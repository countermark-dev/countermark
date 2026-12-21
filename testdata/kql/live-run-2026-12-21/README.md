# KQL live run, December 21, 2026

The live test that moved KQL on Azure Data Explorer to generally available.

- Where: a free Azure Data Explorer cluster in North Europe, with the Online Retail II sample (1,067,371 rows) loaded by `create-sample.sh`.
- Sign-in: browser sign-in (`auth: { method: user }`) as a work account.
- Countermark: built from commit 3189750 (pull request #130), version 0.5.0-dev.
- How: `KIND=kusto bash testdata/kql/live.sh`, against the stand-in agent in `testdata/kql/agent`, which gets some answers wrong on purpose.

Files, as written by that run, with the cluster address, database name and account replaced by `<cluster>`, `<database>` and `<your account>`:

- `doctor.txt`: doctor on the config init wrote.
- `gen.txt`: gen with `--from-history`.
- `run.txt`: the run, score 89, 124 pass and 15 fail.
- `countermark-report.md`: the run's report.
- `verify.txt`: verify on that report.
