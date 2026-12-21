# KQL live run on a Fabric Eventhouse, December 21, 2026

The live test that moved KQL on Fabric Eventhouse and KQL databases to generally available.

- Where: an Eventhouse and its KQL database in a Fabric workspace on an F2 capacity in UK South, with the Online Retail II sample (1,067,371 rows) loaded by `create-eventhouse.sh`.
- Sign-in: browser sign-in (`auth: { method: user }`) as a work account.
- Countermark: the 0.5.0 release for Windows.
- How: `KIND=kusto bash testdata/kql/live.sh`, against the stand-in agent in `testdata/kql/agent`, which gets some answers wrong on purpose.

Files, as written by that run, with the query URI, database name and account replaced by `<cluster>`, `<database>` and `<your account>`:

- `doctor.txt`: doctor on the config init wrote, 17 ready.
- `gen.txt`: gen with `--from-history`, 157 tests. History gave none: on an Eventhouse, `.show queries` returned none of the 60 history queries the setup sent.
- `run.txt`: the run, score 88, 22 pass and 3 fail among the scored tests.
- `countermark-report.md`: the run's report.
- `verify.txt`: verify on that report: version, config, tests, data and score all the same.
