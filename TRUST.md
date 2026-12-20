# What Countermark guarantees

Countermark tells you whether a data agent gives the right numbers. You should
be able to check that claim instead of taking it on trust. This page lists
eight guarantees. Each one names the tests that hold it in place, and those
tests run on every pull request in CI. If one of them stops being true, the
build fails.

If you find a case where a guarantee doesn't hold, that is a bug. Report it
with the [Break Countermark](https://github.com/countermark-dev/countermark/issues/new?template=break-countermark.yml)
form.

## 1. Countermark only reads

Every query Countermark sends to a database goes through a guard first, including a query the agent shares that Countermark runs to explain a miss. The
guard lets through one read statement and refuses everything else: writes,
schema changes, several statements at once, and anything it can't parse for
certain. HTTP calls to agent platforms are checked the same way.

- [`TestCheckRefusesWrites`](internal/readonly/readonly_test.go), [`TestCheckSelectRefusesTheRest`](internal/readonly/readonly_test.go)
- [`TestEveryHTTPCallOnlyReads`](internal/readonly/http_test.go), [`TestTheScanFindsAWrite`](internal/readonly/http_test.go)
- [`TestReadersOnlyRead`](internal/discover/dbread/dbread_test.go), [`TestProberQueriesOnlyRead`](internal/discover/dbread/dbread_test.go): every query discovery sends, on every database
- [`TestCheckAgentQuery`](internal/score/agentquery_test.go), [`TestAgentQueryIntegration`](internal/cli/agentquery_test.go): a query the agent shares is run only after the guard lets it through, and a write it shares is never run
- The `read_only` subtests of [`TestPostgresIntegration`](internal/platform/postgres_integration_test.go), [`TestSQLServerIntegration`](internal/platform/sqlserver_integration_test.go) and [`TestBigQueryIntegration`](internal/platform/bigquery_integration_test.go), run against real databases

## 2. Countermark never asks for more access

Discovery reads tables, keys, views, routines and query history only where
your sign-in can already read them. When something is out of reach, it carries
on with what it can see and tells you what it couldn't read. It never asks
you to grant anything.

- [`TestReadersSayWhatIsUnread`](internal/discover/dbread/dbread_test.go)
- Edge case [`023-partial-permissions`](testdata/edge-cases/023-partial-permissions), run by [`TestEdgeCases`](internal/discover/edgecases/edgecases_test.go) and on Postgres, SQL Server and DuckDB by the `TestDiscoveryIntegration` tests

## 3. No model decides a right answer

Right answers come from queries Countermark writes and runs on your data.
Verdicts come from comparing numbers. Discovery reads your schema and SQL with
a parser. None of these steps calls a language model or any remote service,
and the code that does them can't reach the network at all.

- [`TestRightAnswersCannotReachTheNetwork`](internal/trust/offline_test.go): the packages that work out right answers, judge replies, discover measures, parse SQL and write reports have no network packages among their dependencies

## 4. A right answer matches a direct query on your data

For every edge case, every measure discovery proposes is turned into a query,
run on a real database, and checked against the same number worked out
independently from the fixture rows. Counts and sums must match exactly.

- [`TestDiscoveryIntegrationPostgres`](internal/platform/discover_integration_test.go) (Postgres 17), [`TestDiscoveryIntegrationSQLServer`](internal/platform/discover_integration_test.go), [`TestDiscoveryIntegrationDuckDB`](internal/platform/discover_integration_test.go)
- [`TestPostgresIntegration`](internal/platform/postgres_integration_test.go), [`TestSQLServerIntegration`](internal/platform/sqlserver_integration_test.go), [`TestFilesIntegration`](internal/platform/files_test.go), [`TestBigQueryIntegration`](internal/platform/bigquery_integration_test.go): every generated test and every candidate answer, checked against a direct query

## 5. What isn't certain isn't scored

- A measure found from the schema alone is grade C. It is shown but never counts toward the score.
- When two definitions of a measure are both supported, the answer is marked ambiguous, gets its own section in the report, and is left out of the score. `fail_on_ambiguous` turns it into a gate.
- SQL the parser can't read with certainty is skipped and counted, never guessed at.
- A reply with no number in it is unclear, never a pass.

- [`TestSummarize`](internal/score/judge_test.go), [`TestJudge`](internal/score/judge_test.go), [`TestQueryFailedStaysUnclear`](internal/score/noaccess_test.go)
- Edge cases [`030-unreadable-sql-skipped`](testdata/edge-cases/030-unreadable-sql-skipped) and [`005-soft-delete-no-evidence`](testdata/edge-cases/005-soft-delete-no-evidence), run by [`TestEdgeCases`](internal/discover/edgecases/edgecases_test.go)

## 6. Your data stays with you

Rows from your data are never sent anywhere. Reports are written to your
machine. Usage counts carry a fixed list of fields and no data (see 8). `--debug` logs hide values unless you ask otherwise.
`gen --from-history` never writes the text of a query from your history to the tests file or a report. It records only how many queries a test is based on.

- [`TestOnlyAllowedFields`](internal/telemetry/telemetry_test.go), [`TestOff`](internal/telemetry/telemetry_test.go)
- [`TestLogRedacts`](internal/httplog/httplog_test.go), [`TestDebugLogKeepsDataOut`](internal/cli/cli_test.go), and a `DebugLogRedacted` test for every agent platform in [internal/platform](internal/platform)
- [`TestHistoryQueryTextIsNeverWritten`](internal/gen/history_trust_test.go): no history query text in the tests file, or in a report in any format

## 7. Every report can be checked again

Every report records the Countermark version, the sha256 of `countermark.yaml`
and the test file, and a fingerprint of each table it used. `countermark
verify <report.json>` checks each of these again and works the score out
again from the recorded answers. The same inputs always give the same tests
and the same report.

- [`TestVerify`](internal/cli/verify_test.go): a clean report checks out, and a changed score, answer or config is named
- [`TestFingerprintAndRecheck`](internal/trust/trust_test.go), [`TestFileSHA256`](internal/trust/trust_test.go)
- [`TestGenerateIsDeterministic`](internal/gen/gen_test.go), [`TestOutputIsStable`](tools/siteref/main_test.go), and the golden tests [`TestHTML`](internal/report/report_test.go) and [`TestMarkdownAndJSON`](internal/report/report_test.go)

## 8. Usage data is only sent from a terminal, and you can turn it off

Countermark sends anonymous usage counts only when a person is at a
terminal (stdin and stderr are both terminals), and only after it has shown
its notice there once. In CI (any of `CI`, `GITHUB_ACTIONS` and the other CI
variables), from a pipe or a script, with `--yes`, or with `--json` before
the notice has been seen, nothing is sent. `DO_NOT_TRACK=1` turns it off for
any command, and `countermark telemetry off` turns it off for good on that
machine. `countermark telemetry status` says whether it's on and why, and
shows exactly what would be sent.

When it's on, each command sends: a random install ID, the CLI version, the
OS and CPU type, the command name, the agent kind, the number of tests, a
score band (like 70-84, never the score), the run time in seconds, a short
error code, and whether `COUNTERMARK_INTERNAL` marks it as our own run.
Never names, questions, answers, queries, numbers from your data, file
paths or credentials. All of it is in one file,
[internal/telemetry/telemetry.go](internal/telemetry/telemetry.go).

- [`TestNothingSentWithoutATerminal`](internal/telemetry/telemetry_test.go): no terminal, `--yes`, every CI variable, `DO_NOT_TRACK`, `telemetry off`, and before the notice
- [`TestUsageDataOnlyFromATerminal`](internal/cli/usagedata_test.go): the same through the command line, and the notice comes first in a terminal
- [`TestReleaseBuildSendsNothingWithoutATerminal`](cmd/countermark/main_test.go): a real release build, run from a pipe and in CI, shows no notice and sends nothing
- [`TestSourceBuildSendsNothing`](cmd/countermark/main_test.go): a build with no usage data key never sends

## What these guarantees don't cover

- Whether the agent's question was the right question to ask. Countermark checks numbers, not judgement.
- Measures you write by hand in `countermark.yaml`. Countermark runs them as written and grades them A, because you chose them.
- Data that changes between the run and the check. `countermark verify` tells you it changed, and which tables.
