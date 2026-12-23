# Changelog

All notable changes to Countermark. Newest first.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org/). Until 1.0, minor versions may include breaking changes, and we'll always call them out under **Breaking**.

## [Unreleased]

## [0.6.1] - 2026-12-23

### Breaking

- With `auth.method: token`, a config from 0.6.0 that sets only `token_env` no longer works against a Fabric lakehouse SQL endpoint or warehouse, SQL Server or Azure SQL, or Kusto (Azure Data Explorer, Fabric Eventhouses and KQL databases, and Log Analytics). Add `sql_token_env` for SQL or `kusto_token_env` for Kusto, naming the variable that holds a token for that service. `token_env_by_source` also works, for one source at a time.

### Added

- A Microsoft Fabric data agent's KQL database sources are now read. Before, a source of type `kusto` in the agent's definition was left out without a word, so an agent over a semantic model and a KQL database got questions only about the model's measures. Countermark finds the database's query URI with Fabric's Items - Get KQL Database API and reads it with the same KQL engine as `engine: kql`, in table mode (grade C): every query passes the KQL read-only guard and is sent with Kusto's read-only request properties. Its questions start with a `// on: <database>` line, so each query goes to the right source. `doctor` lists each KQL database with its own sign-in line and its tables.
- `auth.token_env_by_source`, for `auth.method: token`: a source's name, as the data agent names it, to the environment variable that holds the token for that source's queries, like `token_env_by_source: { Logs: CM_LOGS_TOKEN }`. It wins over `token_env`, `sql_token_env` and `kusto_token_env` for that source's queries (DAX on a semantic model, T-SQL on a lakehouse or warehouse, KQL on a KQL database). Finding items and reading definitions in Fabric still use `token_env`. The values are names of variables, checked like the other token settings: a token written there is refused, and `ci init` lists the variables as secrets.

### Changed

- With `auth.method: token`, a request to SQL (`https://database.windows.net`) or to Kusto or Log Analytics with no variable named for it is now an error that names the setting to add, like "no environment variable is named for a token for Kusto. Set auth.kusto_token_env". Before, the token in `token_env` was sent instead, and the service turned it away with a 401 that didn't say why. `token_env` is still the variable for Fabric and Power BI. `init --auth token` now names `CM_SQL_TOKEN` in `sql_token_env` for `--engine sqlserver`, and `CM_KUSTO_TOKEN` in `kusto_token_env` for `--engine kql`.

## [0.6.0] - 2026-12-23

### Added

- `auth.method: token` for Microsoft Entra: Fabric data agents, Power BI, SQL Server and Azure SQL with Microsoft Entra, the Fabric SQL endpoints, and KQL. It takes an access token the caller already has, from an environment variable. `token_env` names the variable, never the token. It's used for Fabric and Power BI, and for any resource the other two don't cover. `sql_token_env` names one for `https://database.windows.net`, and `kusto_token_env` one for Azure Data Explorer, Fabric Eventhouses and Log Analytics. The variable is read each time a token is needed, so a caller can put a new token in it during a run. If it's empty or the token has expired, the error says so and names the variable. A token written where the name goes is refused. `doctor` says which variables it read and when each token expires. The token is never written to a file, a log, `--debug` output, an error or a report. `init --auth token` names `CM_TOKEN`, and `ci init` lists the variables as secrets (#137).
- `definitions.yaml`, next to `countermark.yaml`, holds the measure definitions your team trusts for SQL and KQL sources: the expression, table, date column, default filters, and who confirmed it and when. Questions on a confirmed measure are graded High. `countermark definitions list`, `confirm`, `edit`, `remove` and `check` manage the file. `confirm` and `edit` run the definition once, read-only, and keep it only if it returns one number. `doctor` counts confirmed, suggested and unconfirmed definitions.
- `countermark discover --examples fewshots.json` reads an agent's example queries, like a Fabric data agent's. An example that works out a proposed measure becomes its definition, graded High and labelled "From your agent's examples". When two examples, or an example and a view, work it out differently, discovery shows both and doesn't score it until you pick one.
- On a Fabric lakehouse SQL endpoint or warehouse, discovery reads `queryinsights.frequently_run_queries`, the queries people ran in the last 30 days, as evidence for its proposals. That needs Contributor on the workspace; without it, discovery says so and goes on.
- A question with two plausible definitions that give different numbers gets the verdict "two readings", with both values and both queries, instead of pass or fail.

### Changed

- A question that one query answers, on one table (or a table and its date table), with one sum, count, distinct count, average, minimum or maximum over a proposed measure, and only the filters it names, is now graded Medium and counts toward the score. Before, every question on a measure discovery proposed from the schema alone was Low. Other questions stay Low, and the report says why.
- Discovery leaves out keys and IDs as measures: names ending in Key, Id, ID, _id or _key, primary, foreign and surrogate keys, codes, numbers and phone numbers, and whole-number columns where nearly every value is different. Unit prices are averaged, not summed. It picks the date each table is dated by, preferring the event's date over a modified or load date, and says which. Each proposal now reads in plain words, like "Sales = sum of SalesAmount, dated by OrderDate".

### Fixed

- Questions for some measures didn't read as English: "How many count were there in Spain in 2010?", "How many Quantity did we have in 2010?" and "What were number of Sales for Cancelled in 2011?". A count measure named Count, Row count or Number of rows is now asked about by what it counts, its table's rows: "How many sales were there in Spain in 2010?". When the table doesn't say, the question is "What was the count in Spain in 2010?". A name like `number_of_Sales` is said in words, "How many sales were there in March 2025?", and `customer_count` is "How many customers". A measure named Quantity is "What was the total quantity in 2010?". The same goes for dashboard and report questions. Right answers and scores don't change (#133).
- Discovery on a Log Analytics workspace with more than 50 tables listed the tables it didn't count under Left out as "It has no rows, so there's nothing to check answers against." It now says each one wasn't counted, why, and how to use it: name it in a measure, or add the source `tables: <name>`. Custom tables, whose names end in `_CL`, are now always counted (#135).
- On a Fabric Eventhouse or KQL database, when `.show queries` comes back empty, `doctor` now has a Query history check that says so, and discovery and `gen --from-history` say history came back empty there and that everything else works (#135).

## [0.5.2] - 2026-12-22

### Fixed

- Discovery on a Fabric lakehouse SQL endpoint or warehouse stopped with "'FOR' clause is not supported in this version of Synapse SQL", because the query for primary and foreign keys used FOR XML. Countermark now reads keys with STRING_AGG when FOR XML fails. If neither works, discovery goes on and notes that joins are guessed from column names.

## [0.5.1] - 2026-12-21

### Fixed

- The README and the release stages said KQL on Fabric Eventhouse and KQL databases, and on Azure Monitor Log Analytics, was in Public preview with no live test yet. Both live tests passed on December 21, 2026 with Countermark 0.5.0 and browser sign-in, so all three KQL kinds are generally available. On an Eventhouse on an F2 capacity, with the full sample of 1,067,371 rows: `doctor` 17 ready, 157 tests, score 88, and `verify` found the version, config, tests, data and score all the same. On a Log Analytics workspace, with three months of the sample (195,679 rows): `doctor` 14 ready, 175 tests, score 91, and `verify` the same. The outputs, and `create-eventhouse.sh` and `delete-eventhouse.sh` to repeat the Eventhouse setup, are in `testdata/kql`.
- Discovery on Log Analytics proposed measures on, and grouped by, the columns Log Analytics adds to every table, such as `_BilledSize`. It now leaves out `TenantId`, `Type` and every column whose name starts with an underscore, like `_BilledSize`, `_IsBillable`, `_ResourceId` and `_SubscriptionId` (#135).
- Discovery on a Log Analytics workspace with more than 50 tables said "tables no saved function names weren't counted". It now says "tables that no saved function names".
- On a Fabric Eventhouse or KQL database, Countermark can't read query history yet, so discovery and `gen --from-history` propose no questions from it. Everything else works there. The README and the KQL docs now say so (#135).

## [0.5.0] - 2026-12-21

### Breaking

- KQL with no `auth.method`, or `user`, used to sign in through the Azure CLI. It now signs in in the browser. To keep the Azure CLI, set `auth: { method: azure-cli }` under `engine.kql`. `ci init` says so for KQL.

### Added

- Browser sign-in for KQL. `auth: { method: user }`, the default, now signs in to Azure Data Explorer, Fabric Eventhouses and KQL databases, and Log Analytics workspaces in the browser, as Fabric does: the same saved sign-in, `auth.tenant`, time limit, device code when there's no browser, and `countermark auth signout`. It asks only for read permission: `user_impersonation` on Azure Data Explorer, or `Data.Read` on the Log Analytics API. `doctor` names the permission, the role on the data that's also needed, and, when your directory needs an admin to consent, what to ask for and the admin consent link. `init --engine kql` uses it unless you pass `--auth`. `azure-cli`, `service-principal` and `env` still work.
- Scripts for the KQL live test in `testdata/kql`: load the Online Retail II sample into a free Azure Data Explorer cluster or a Fabric Eventhouse, or set up a Log Analytics workspace with a daily cap and load a three-month slice there, then run init with discovery, doctor, gen, run and verify against a stand-in agent. Two manual workflows make the sample (`kql-sample.yml`) and build countermark.exe and the stand-in agent for Windows (`kql-live-bin.yml`). Countermark itself still only reads.

### Changed

- KQL on Azure Data Explorer is generally available. The live test passed on a free Azure Data Explorer cluster on December 21, 2026, signed in in the browser, on the Online Retail II sample of 1,067,371 rows: `doctor`, `init` with discovery, `gen`, `run` against a stand-in agent, and `verify`, which found the version, config, tests, data and score all the same. Fabric Eventhouse and KQL databases, and Azure Monitor Log Analytics, stay in Public preview: they have no live test yet.

### Fixed

- Discovery declined tables whose date column has capitals in its name, like `InvoiceDate`, saying the column had no values, on KQL and on SQL Server, Postgres, BigQuery and DuckDB. Column names now match without case there too. The KQL live test found it. Edge case 075 covers it.

## [0.4.0] - 2026-12-20

### Added

- Power BI report visuals as a source of truth, for a Fabric data agent or any agent with `engine: powerbi`. By default Countermark reads the report from its Power BI project folder on disk: `- report: Sales` with `path: reports/Sales.Report`, and, when the report binds to a local model folder, `model:` and `workspace:` for the published semantic model. That route asks for no write permission: right answers need only Build on the model. Each card, KPI, table, matrix, bar, column and line chart becomes grade A questions, with its report, page and visual title as evidence. The right answers are worked out with DAX on the semantic model through executeQueries, with every filter that applies to the visual: report, page and visual filters, and slicers at their saved selection. Relative date filters are worked out as of the run, and the question says the dates. The live test passed on both routes, the folder and the API, on a Fabric test workspace.
- Visuals that can't be reproduced exactly in DAX are skipped, each with a reason in plain words: visual calculations, custom visuals, R and Python visuals, field parameters, calculation groups, Top N filters, drillthrough and tooltip pages. A report saved in the older PBIR-Legacy format is refused, with a note on how to save it as PBIR.
- `api: true` on a report source reads the report from Fabric with Microsoft's Get Report Definition API instead of a folder. Microsoft requires Contributor on the workspace and the write-capable Item.ReadWrite.All scope for that call, even to read, so it's only used when the config says so, and `doctor` says so and recommends a test workspace. A report source with neither `path:` nor `api: true` is refused, with a note pointing at the folder route.
- `doctor` reads each report source, says where it read it from and how many of its visuals give questions, and names the permission that's missing. `init --source report=PATH` and `gen --only report` add and pick report sources. A sample Power BI project with made-up data, and the live test, are in `testdata/report-visuals`.
- Databricks AI/BI dashboards as a source of truth: `sources: - dashboard: <ID>`, with `pages:` and `widgets:` to pick parts of it. Countermark reads the dashboard's draft through the Lakeview API (GET only), and each counter, bar, line, area or pie chart and table that shows an aggregated number becomes a grade B question in the dashboard's own words, like "What was the total amount in West in 2025?". The right answer is the widget's dataset SQL, aggregated as the widget does, at the dashboard's saved filters and parameters, run on the SQL warehouse after the read-only guard. Each test records the dashboard, page and widget it came from. Widgets it can't reproduce exactly are skipped and counted by reason: SQL that fails the read-only check, a parameter with no saved value, a custom calculation or a filter relative to today, no number to ask about, or a field the dataset doesn't have. `doctor` checks the dashboard can be read. The live test passed in CI: https://github.com/countermark-dev/countermark/actions/runs/50669055774
- `gen` says what each source read but couldn't make a test from, and why, and `gen --json` lists it under `skipped`: dashboard widgets counted by reason, and report visuals one by one, with the page and visual in `item`. `doctor` shows the same counts for dashboards.
- KQL, in Public preview: `engine: kql` reads a Fabric Eventhouse or KQL database, Azure Data Explorer (`kind: kusto`, with `cluster` and `database`) or an Azure Monitor Log Analytics workspace (`kind: loganalytics`, with `workspace`). It signs in with Microsoft Entra, as Fabric does, and calls the documented REST APIs. Measures are one KQL aggregate each, like `sum(Amount)`, and compile to pipelines such as `Sales | where InvoiceDate >= datetime(2025-01-01) and InvoiceDate < datetime(2025-04-01) | summarize v = sum(Amount)`. It stays in Public preview because it has been tested against the Kusto emulator only, not yet a real cluster.
- A KQL read-only guard, stricter than the SQL one. It refuses control commands (anything starting with a dot), `set` and other statements before the query, more than one query, `externaldata`, `cluster()`, and every `evaluate` plugin not on a list of plugins that only work on the query's own rows, so `http_request`, `sql_request`, `python` and the rest never run. Every query is also sent with `request_readonly`, `request_readonly_hardline` and the `x-ms-readonly` header. The agent's own KQL goes through the same guard.
- Discovery on KQL. It reads the database schema, stored functions, materialized views and, where the sign-in may see them, recent queries with an exact list of `.show` commands it builds itself, and the tables and saved functions of a Log Analytics workspace. It reads `summarize` patterns from KQL with the same grades, alternatives and refusals as SQL, and writes its proposals in KQL.
- `countermark init --engine kql --data https://<cluster>/<database>`, or `--data loganalytics:<workspace ID>`, with `--auth azure-cli`, `service-principal` or `env`. `doctor` checks for KQL: sign-in, the database, which `.show` commands the sign-in may send, and the read-only properties.
- A CI job that runs the KQL tests against the Kusto emulator, including init with discovery, gen, run against a stand-in agent and verify. `testdata/kql` sets up a live test on a free Azure Data Explorer cluster or a Fabric Eventhouse.
- Questions from query history: `gen --from-history` adds questions from your team's query history, the same history discovery reads: pg_stat_statements, Query Store, BigQuery JOBS_BY_USER and, on Azure Data Explorer and Fabric Eventhouse, `.show queries`, read as KQL. It picks the filter values, periods and groupings people ask for most, ranked by how often they ran, and maps each to a measure in countermark.yaml. Each value is checked against the data first, with one read-only query per dimension. Values from private columns, and values that look like emails, phone numbers, account or card numbers, national IDs or UUIDs, are never used. Query text is never written anywhere: a test records only how many queries it's based on.
- What history can't give is said once per run, in `--json` too. On Postgres, pg_stat_statements keeps queries without their values, so history gives groupings but no filter values. On KQL, `.show queries` lists only the queries your own sign-in ran, unless it is a database admin or monitor. Log Analytics keeps no history Countermark can read.
- `--history-max` and `gen.history_max` cap the questions from history. The default is 40. They're mixed with the usual questions, and one asked both ways is kept once, marked as from history. Tests from history carry `origin: history` and `history_queries` in the tests file. Reports mark them "From query history", with the count, in HTML, Markdown, JUnit and `--json`.
- Phrasing checks. `run --phrasings N` (or `run.phrasings` in countermark.yaml) also asks up to N other phrasings of each question from the tests file, once each, and compares their numbers with the main question's, within the same tolerance the scorer uses, so "$1.2M" and "1,200,000" count as the same. A question is phrasing-sensitive when another phrasing gets a different number. The verdict and the score stay the main question's. Off by default, since each phrasing is one more question sent to the agent; the question count before a run includes them. With `--repeat`, the main question is asked N times and each phrasing once, and a phrasing that matches any of the main question's answers isn't counted as different. Phrasings with no clear number, or no answer, are never counted.
- Every report format, and `run --json`, has the phrasing-sensitive questions, each phrasing and the answer it got, and a phrasing consistency rate. The JSON report adds `phrasings`, and `phrasings` and `phrasing_sensitive` for each test, only when other phrasings were asked.
- `score.fail_on_phrasing` or `run --fail-on-phrasing` fails the run, exit 1, when any question is phrasing-sensitive. It needs `--phrasings`. Phrasings you add to the tests file are asked too, and `gen` keeps them when it writes a test again.
- Retail calendars. When a calendar table has a row for every day and defines 4-4-5, 4-5-4 or 5-4-4 fiscal periods, or 13 periods of 4 weeks, in years of 52 or 53 weeks, discovery reads it and uses it for fiscal questions: "fiscal period 3 of FY2025", "Q1 of fiscal 2025", "the 53rd week of fiscal 2024". Each question keeps the rows whose day the calendar puts in that period, on SQL Server, Postgres, BigQuery, files and KQL. A calendar is used only when it has every date in the measure's table; otherwise it's declined, with the dates it lacks. A calendar whose pattern isn't clean is declined with the reason.
- `calendar:` on a measure in countermark.yaml names the calendar table and its columns: `{ table, date_column, fiscal_year, fiscal_period, fiscal_quarter, fiscal_week }`. Discovery writes it, and you can write it yourself. `doctor` checks it.
- An answer for the calendar months a fiscal period or quarter mostly falls in is named as a fiscal calendar mix-up.
- Edge cases 041 to 074, each run in CI: phrasings (041 to 044), retail calendars (045 to 048), questions from history (049 to 054), KQL discovery (055 to 064), dashboards (065 to 069) and report visuals (070 to 074).

### Changed

- The sample agent in `countermark demo` and `agent: {kind: demo}` writes a number another way when a question is asked in other words, and reads one casual phrasing with the wrong measure, so `run --phrasings` has something to find. Questions asked as written get the same answers as before.
- Edge cases 013 and 014, 4-4-5 calendars and 53-week years, now pass by using the calendar table, where they declined it before.

## [0.3.0] - 2026-12-20

### Breaking

- Exit codes are now fixed, and won't change without a major version: 0 passed, 1 a gate failed (the score, consistency, or an ambiguous answer with `--fail-on-ambiguous`) or `verify` found a change, 2 a problem in the config, the command or a permission, 3 can't reach or sign in to the platform or agent, 4 a bug in Countermark, 130 interrupted. Two of them moved: an interrupted run, or a no to "Go on?", now exits 130, the code shells expect after Ctrl+C. It was 4. Exit 4 now means a bug in Countermark. A failed sign-in now exits 3, with can't reach, instead of 2. If a script checks for 4 after Ctrl+C, change it to 130.
- `doctor --json` is now an object: `{"schema": "countermark.doctor/1", "ok": true, "checks": [...]}`, with each check's `name`, `status` (ok, warn or fail), `detail`, `why`, `fix`, `command`, `note` and `code`. It was a bare list with capitalized keys.

### Added

- Discovery, in Public preview. `countermark init` reads the tables, keys, views, routines and query history your sign-in can already read on Postgres, SQL Server and Azure SQL, BigQuery and files, and proposes measures, each in one sentence. It asks one question, lets you leave any out by number, and writes them to countermark.yaml. Measures you write yourself always win. A measure with evidence from a view, a routine or your team's queries is grade B and scored; one from the schema alone is grade C and shown but not scored. Discovery uses no language model, only reads, and never asks for more access. `countermark discover` runs it on its own, `--yes` and `--drop 2,4` for CI, and `gen --discover` uses what it finds without writing anything. It never offers a column that looks like personal or secret data, like names, email, phone numbers or passwords, as a dimension, so their values never go into a question.
- The ambiguous outcome: when an answer matches another definition of a measure the database also supports, it gets its own section in the report and is left out of the score. `score.fail_on_ambiguous` or `--fail-on-ambiguous` fails the run on one.
- `countermark verify <report.json>`. Every report and saved run records the Countermark version, the sha256 of countermark.yaml and the test file, and a fingerprint of each table it used. `verify` checks each again and works the score out again from the recorded answers. `--offline` checks only the files and the score.
- The agent's own SQL is run to explain a miss. When an answer fails and the agent shares its query (`agent.query`) in the language of the database Countermark reads, Countermark runs it read-only, after the guard. If it gives the right answer, the cause is `misreported`: the query was right and the reply wasn't.
- TRUST.md: eight guarantees, each with the CI tests that hold it.
- 40 numbered edge cases in `testdata/edge-cases`, each run in CI, the discovery ones on Postgres 17, SQL Server and DuckDB. The Break Countermark issue form turns a new one into a case.
- `doctor` says what discovery can read with your sign-in, and what it couldn't.
- `init --auth password` with `--engine postgres` or `--engine sqlserver` writes the user and password as environment variables, `${PGUSER}` and `${PGPASSWORD}` or `${SQLSERVER_USER}` and `${SQLSERVER_PASSWORD}`, so init connects and finds measures at once, with no secret in the file.
- A discovery run on the Pagila sample database, on PostgreSQL 17 in GitHub Actions. `testdata/pagila` sets it up on any machine.
- Every `--json` output has a `schema`: `countermark.report/1`, `discover/1`, `gen/1`, `verify/1`, `diff/1` and `version/1`.

### Changed

- Usage data no longer comes from CI or pipes. It's only sent from a terminal, after its notice has been shown there once. In CI, from a pipe or a script, with `--yes`, or with `--json` before the notice has been seen, nothing is sent. The `ci` field is gone, since a CI run sends nothing. `countermark telemetry status` says why it's off. This is guarantee 8 in TRUST.md.
- `doctor` shows each status as a word beside its symbol, for screen readers, and every failed check has a fix line.
- A bug in Countermark prints what happened and where to report it. The stack trace is shown only with `--debug`.
- Ctrl+C in any command says nothing is half-written and gives the command to run again. Countermark writes every file whole or not at all.
- Countermark asks a question only when both input and output are a terminal.
- Discovery on files keeps one DuckDB open for its queries: 50 files of 5,000 rows each take about a third of the time.

### Fixed

- A long reply made of numbers and separators took time in the square of its length.
- With less than a full year of data, `gen` asked only about last month and last quarter. It now asks about each month the data covers from its first day to its last.

## [0.2.18] - 2026-12-19

### Fixed

- A run no longer hangs when an agent's reply has a digit from a script other than Latin, like ٣ or ߇. Countermark doesn't read such digits as numbers, and reading the reply stopped moving past them, so the run never finished. They're now skipped, and numbers after them are read as before. A fuzz test covers number reading from now on.

## [0.2.17] - 2026-12-19

### Added

- BigQuery as a source of right answers, in Public preview: `engine: bigquery` with a project, and a dataset for table mode. It signs in with Google's Application Default Credentials, from `gcloud auth application-default login` or a key file in `GOOGLE_APPLICATION_CREDENTIALS`, with the read-only BigQuery scope. List measures for scored answers, grade A, or leave them out for table mode, grade C. Every query is one SELECT, checked before it's sent. Then BigQuery's dry run must say it's a SELECT before it runs, and `maximum_bytes_billed` (1 GB by default) caps what one query may bill. Countermark talks to BigQuery's REST API directly, with no Google SDK.
- `auth.method: google`, for BigQuery.

## [0.2.16] - 2026-12-19

### Changed

- Postgres is now Generally available, from Public preview, after a live test: an HTTP agent on gpt-4.1-nano over an Azure Database for PostgreSQL server with 10,943 orders, signed in with Microsoft Entra through the Azure CLI, with right answers from 4 measures. The released 0.2.15 was checked against the same server. Limits: you list the measures by hand, and without them it asks about the tables (grade C). Microsoft Entra sign-in works with the Azure CLI, a service principal or env. It only reads.

## [0.2.15] - 2026-12-19

### Added

- Postgres as a source of right answers, in Public preview: `engine: postgres` with a host, a database and a sign-in (a password in an environment variable, or Microsoft Entra for Azure Database for PostgreSQL). List measures for scored answers, grade A, or leave them out for table mode, grade C. Every query is one SELECT, checked before it's sent, and runs in a read-only transaction that is rolled back, on a read-only session. `doctor` checks the sign-in, the connection, each measure's table and columns, and runs a test query.

## [0.2.14] - 2026-12-19

### Changed

- CSV, Parquet and Excel files are now Generally available, from Public preview, after a live test: an HTTP agent on gpt-4.1-nano over a CSV file with 10,943 orders, with right answers from 4 measures, read with the DuckDB command line. The released 0.2.13 was checked against the same file. Limits: it needs the DuckDB command line, version 1.2 or later, and its excel extension for Excel files. You list the measures by hand, and without them it asks about the tables (grade C). It only reads.

## [0.2.13] - 2026-12-19

### Added

- CSV, Parquet and Excel files as a source of right answers, in Public preview: `engine: files` with a name and a file (or a glob) for each table under `tables:`. Countermark reads them with the DuckDB command line when it's on PATH, so the countermark binary stays one file with nothing to install. Excel files need DuckDB's excel extension: run `duckdb -c "INSTALL excel"` once. List measures for scored answers, grade A, or leave them out for table mode, grade C. Before each query, DuckDB is limited to the folders of the files listed and that setting is locked, and every query is one SELECT, checked before it's sent. `doctor` checks DuckDB, reads each file, checks each measure's columns and runs a test query.

## [0.2.12] - 2026-12-19

### Changed

- SQL Server and Azure SQL are now Generally available, from Public preview, after a live test: an HTTP agent on gpt-4.1-nano over an Azure SQL database with 10,943 orders, signed in with Microsoft Entra through the Azure CLI, with right answers from 4 measures. The released 0.2.11 was checked against the same database. Limits: you list the measures by hand, and without them it asks about the tables (grade C). It only reads.

## [0.2.11] - 2026-12-19

### Added

- SQL Server and Azure SQL as a source of right answers, in Public preview: `engine: sqlserver` with a server, a database and a sign-in (a SQL login with the password in an environment variable, or Microsoft Entra). List measures under `measures:` (name, expr in T-SQL, one table or view, date column, optional fiscal start month and dimensions) for scored answers, grade A. Without measures, it asks about the tables, grade C. Every query is one SELECT, checked before it's sent, and runs in a transaction that is rolled back. `doctor` checks the sign-in, the connection, each measure's table and columns, and runs a test query.
- `auth.method: password`, for databases that sign in with a user and password. The password can only be a `${NAME}` reference to an environment variable.

### Changed

- gen words two more kinds of filter the way people say them: "for the Partner channel", not "for Partner", and "for Non-Member customers", not "for customer types that weren't Member". Found in the SQL Server live test.

## [0.2.10] - 2026-12-18

### Fixed

- gen words questions the way people ask them, on every platform. Counts with a filter read "How many orders were there in France in 2025?", and "How many units did we sell in Germany in 2025?" for sold measures. Plural measures take "were": "What were cancellations in CA in 2025?". A measure that already names a place, like "cancellations in Mexico", gets no second place. A dimension with two values like "Quick Buy" and "Not Quick Buy" reads "for Quick Buy transactions" and "for transactions that weren't Quick Buy". Found in the dbt live test.

## [0.2.9] - 2026-12-18

### Changed

- dbt (MetricFlow) is now Generally available, from Public preview, after a live test: an HTTP agent over the MetricFlow sample project on DuckDB, with right answers from `mf query`. Limits: it uses the MetricFlow CLI (`mf query`) locally, it was tested on DuckDB only, it only reads, and questions cover full years, last quarter and last month.

## [0.2.8] - 2026-12-18

### Changed

- Microsoft Foundry hosted agents are now Generally available, after a live test on a hosted agent. Agent applications stay in Public preview.
- Dependencies: azcore 1.24.1, pflag 1.1.0, go-keyring 0.2.9 and go-runewidth 0.0.33.

### Fixed

- dbt: questions are worded from each metric's label and use plain dimension names, so they read "What was revenue in the US in 2024?" and not "revenue usd" or "customer__customer_country". Dimensions that hold only true and false are left out, so there are no more questions like "for False". Found in the dbt live test.

## [0.2.7] - 2026-12-18

### Added

- `countermark ci init` writes a CI workflow for your config: GitHub Actions with setup-countermark, or an Azure DevOps pipeline (`--provider azure-devops`). It passes each `${VAR}` in the config from a secret, adds `azure/login` with an OIDC token for `auth.method: azure-cli`, and lists the secrets to add. It says up front when the sign-in needs a person, and that a Fabric data agent over a semantic model doesn't answer a service principal yet.
- dbt MetricFlow as a source of right answers, for an agent you built: `engine: { dbt: { project_dir: . } }`. Countermark reads the metrics from `target/semantic_manifest.json` (run `dbt parse` first) and works out each right answer with `mf query`, which only reads. Totals, a year, quarter or month, a fiscal year with `fiscal_start`, top N by a dimension and the change from one year to the next. Cumulative metrics are left out. Tested against the project `mf tutorial` makes, on DuckDB.
- `countermark doctor --ci` also checks the setup can run with nobody there: a sign-in that needs no person, every secret set, and the tests file committed. When the sign-in needs a person, it stops before trying one.

### Changed

- dbt (MetricFlow) is now Public preview, from Planned. It was tested only on the MetricFlow tutorial project.
- Usage data says whether a run is in CI from more CI services (GitHub Actions, Azure Pipelines, GitLab, Buildkite, CircleCI, Jenkins and others), not only from `CI`. It also sends `internal`, true when `COUNTERMARK_INTERNAL=1`, which the Countermark team sets on its own runs so they're left out of the numbers. Nothing else is added.

## [0.2.6] - 2026-12-17

### Fixed

- Foundry hosted agents: questions now send `api-version=v1`. Without it a live hosted agent answered HTTP 400, so doctor and run failed on every hosted agent.
- `init --agent foundry:<name> --endpoint <url> --engine powerbi --workspace <name>` now writes the workspace under `engine.powerbi`. Before, it was dropped.

## [0.2.5] - 2026-12-17

### Changed

- HTTP and MCP agents are now tested live and Generally available: our own agent of each kind, on Azure App Service with gpt-4.1-nano, run against right answers from a real metric view on Azure Databricks. Countermark itself bills nothing; the model calls in that test cost about $0.0002 an answer, measured in December 2026.
- countermark.exe now carries Windows version information (product name, version, description, copyright) and a manifest that asks for no admin rights. Before, Windows showed nothing in its Details tab.

### Fixed

- `run --resume` after a run with `--repeat 3` asked the questions that were left only once and saved the run as asked once, so `diff` showed "asked once" instead of the flip rate. It now asks them as many times as the run did, unless you give `--repeat` again. Found while recording the MCP demo, when the agent couldn't reach its database for a moment and 4 questions went unanswered.
- A Databricks run could leave a test conversation in the Genie space and say "1 test conversation couldn't be deleted". A run asks Genie near its rate limit, and a delete that was throttled had only 15 seconds to get through. Deletes now wait up to 2 minutes for their turn, any that still fail are tried again at the end of the run, and the warning says what Databricks answered. Found in the Databricks live test, where each run left one.

## [0.2.4] - 2026-12-16

### Fixed

- An HTTP or MCP agent with `engine: databricks` couldn't read its metric views or tables: `gen`, `run` and `doctor` looked for a Genie space, which an agent you built doesn't have, and failed with `no Genie space called ""`. Sources named under `sources:` are now read straight from the SQL warehouse, and the tests file says the right answers were computed on that warehouse. Found in the HTTP live test.
- A wrong answer within 5% of the right one was always given the cause "rounding", with the fix "ask the agent to give more precise numbers", even when the agent's number wasn't the right one rounded. In the HTTP live test, an agent that summed the wrong three months wrote 43.99% for 43.59%, and one that got a percent change wrong wrote 13.86% for 13.94%. It's now rounding only when the number as the agent wrote it is the right answer rounded to the digits it shows, like 100 for 96.4 or 44% for 43.59%. Otherwise the cause is unknown, and the report shows the agent's query and reply.
- `init` for an HTTP, MCP or Foundry agent with a real data platform, like `--engine databricks`, wrote countermark.yaml and said "Next: countermark doctor", though the file still lacked what that platform needs, like its sources or SQL warehouse. It now says what's missing and how to set it, the same way `doctor` does. Found in the HTTP live test.

## [0.2.3] - 2026-12-15

### Changed

- `countermark <command> --help` now shows 2 to 4 examples for every command, each a one-line scenario with a command you can copy, and says when to use each flag. Flags for one platform, like Fabric's `--no-discovery`, are grouped under that platform. The website's command pages are built from the same text, so the two can't disagree.
- Every error a command can print now says why it happened and how to fix it. Those that had only one of the two got the other, like `--repeat 9 isn't allowed`, which now shows `countermark run --repeat 3`.
- When a company proxy's certificate isn't trusted, the fix now fits the operating system: on Windows, import the proxy's root certificate into Trusted Root Certification Authorities; on macOS, add it to the System keychain and trust it; on Linux, set SSL_CERT_FILE to it. Go reads SSL_CERT_FILE only on Linux and other Unix systems.
- The note `run` prints before it asks an agent that bills for each answer now wraps at 80 columns, with each further line under the text after the arrow, instead of one long line.
- The README's platform table shows each platform's release stage (Generally available, Public preview or Planned) and its limitations, the same as the website, and lists dbt as Planned.

### Fixed

- On a Linux machine with no keychain service, like a server, a container or a CI runner, `countermark auth signout` deleted the saved sign-ins but then failed with exit code 2, because it couldn't reach the keychain to delete their key. It now finishes and says so: without the saved sign-ins, that key opens nothing. Found by running the uninstall steps from the docs in an Ubuntu container.

## [0.2.2] - 2026-12-15

### Changed

- Databricks Genie is now tested live: run against a real Genie space over a metric view on Azure Databricks, signed in as a user and, in the GitHub Action, as a Microsoft Entra ID service principal. Its docs page gives the cost we measured: about $0.036 an answer for a service principal, free for users through January 31, 2027, plus the warehouse's running time.
- Before it asks a Fabric data agent, `run` now says how many answers it will ask for and that Fabric bills them as the capacity's Copilot and AI usage, separate from the hours the capacity runs, with about $0.05 an answer, measured in our own live test. In a terminal it asks before going on, as it does for Genie and Cortex. `--yes` skips the question.

### Fixed

- A percentage question answered with a query result in percentage points, like a Genie reply whose result was 13.942 and whose text said "13.94%", was read as 13.942 against a fraction (0.139) and failed with a units cause. When the result matches a percentage written in the reply, it's now read as percentage points. Found in a live run.
- With `sources: auto`, a Genie space saved in the newer setup format, which lists metric views under its tables, had each metric view read as a plain table: its measures were dropped and its tests came out as table mode, grade C. Each table a space lists is now checked, and metric views are read as metric views. Found in a live run.
- In a narrow terminal, a long line in `run`'s live view, like a failed answer with its expected value, wrapped onto a second row, and each redraw then left old progress lines stacked on screen. Every live line is now cut to the terminal's width, and the note before the first answer goes on two lines when it doesn't fit on one.

## [0.2.1] - 2026-12-14

### Fixed

- A Fabric data agent that answered HTTP 500, 502, 503, 429 or 408 had that question given up at once, so a one-off server error left the run unfinished. Those are now asked again, like any other agent's, with the usual waits. In a live run, one question of 20 got HTTP 500 "The server was unable to complete your request due to an internal error".

## [0.2.0] - 2026-12-14

### Added

- `run --repeat N` asks each question N times, from 1 to 5, each in a new conversation. Also set as `run.repeat` in `countermark.yaml`. A question passes only when every run is right. The terminal summary, the HTML report, the JSON report and the pull request comment show "Right every time", the flip rate (the percent of questions whose runs gave different answers) and each flipped question with every run's answer. With `--repeat 1`, the default, none of this shows.
- `run --min-consistency N` (or `score.min_consistency`) fails the run, exit 1, when the flip rate is above N percent. It needs `--repeat` of 2 or more.
- "Why it failed" explains a flip in plain words, like "Gave 2 different answers in 3 runs.", and its fix prompt says to ask again with `--repeat`.
- `diff` works across repeated runs: it shows every run's answer for newly broken questions, the flip rate before and after, and the questions that now give different answers.
- The JSON report adds `repeat`, `consistency` (with `max_flip_rate` when `--min-consistency` is set, and `passed`, which is false only when the flip rate is above it), and `runs` and `agreed` for each test, only when each question was asked more than once.
- A small "Tested with Countermark" link to countermark.sh at the bottom of the HTML report, the Markdown report and the pull request comment. Turn it off with `report.credit: false`. The JSON report's `credit` field says whether it's on.
- A new cause, "Agent can't access the data", for a reply like "I don't have access to the required sales-data artifact. Please grant access to artifact ...". The question counts as not answered, not as a wrong or unclear answer, so it's left out of the score and the run ends unfinished (exit 3), naming the cause and the fix: give the account or service principal the agent runs as access to the data it uses.
- `countermark auth signout` forgets the Microsoft and Databricks sign-ins Countermark saved, so the next command asks who to sign in as.
- `agent.discovery: true` allows Countermark to read Fabric agent and model definitions without asking. Fabric requires the Item.ReadWrite.All and SemanticModel.ReadWrite.All permissions for that, even to read.

- The JSON, HTML and JUnit reports keep the agent's reply for each unclear answer, so you can see why it's unclear, like a reply saying the agent can't access the data. Every number in it shows as # and every ID as [id], so no figure or ID from your data is in the report; with `--debug=full` the reply is kept as it is. Long replies are cut at 400 characters.

### Changed

- With `--repeat`, the progress bar counts single answers, so it moves with every answer instead of waiting for each question's last one. In plain mode (CI, or output that isn't a terminal), `run` prints a progress line every 30 seconds, so a long run never looks stuck.
- Fabric's write permissions are asked for only by `init`, `gen` and `doctor`, in a terminal, after saying in plain words that Fabric requires them even to read and that Countermark never writes. Both are asked for in one sign-in, and a no lasts for the rest of the command. `run` never asks: it asks the agent without the definition when the permission wasn't granted. Without a terminal, they aren't asked for, where before Countermark went ahead and opened a second sign-in.
- Countermark's Fabric client refuses any request that isn't a read before it's sent: only GET, and POST to getDefinition and executeQueries.
- For a Fabric data agent, "Why it failed" says the fix goes in the data agent's instructions and that the agent must be published after the change, and the fix prompt says the same. The fix for "Answered for a different period" now also says to tell the agent that today is the current date.
- Fabric data agents are tested live when you sign in as a user. In CI with a service principal, our live test got answers from an agent whose source is a lakehouse, and none from one whose source is a semantic model. The README says which, with Microsoft's docs.

### Fixed

- A Fabric data agent now gets 3 minutes to answer each question when `run.timeout` isn't set. A live data agent took about 55 seconds to answer, so the general 60 seconds made slow answers time out and get asked again. Setting `run.timeout` still wins.
- A reply that names an ID, like "Please grant access to artifact 63acb575-33f9-...", was scored as the answer 63. A GUID, or a run of 8 or more hex characters with a letter in it, is now read as an ID, not a number.
- With `auth.method: user` and several saved Microsoft sign-ins, Countermark could reuse an account from another directory without saying so. It now picks the saved account whose home is `auth.tenant`, or, when `auth.tenant` is a domain, whose name is in that domain. A guest from another directory who signed in there before is still reused, with a line naming the account and how to sign in as someone else. Accounts from other directories are never used without asking.
- `doctor` says who you're signed in as. When the workspace isn't found, the error names the signed-in account and says to run `countermark auth signout` if it's the wrong one.
- Reading a Fabric definition that comes back as a long-running operation failed with 403 InsufficientScopes for people who signed in with `auth.method: user`, even after allowing Item.ReadWrite.All. The operation was checked with the default permissions instead of the ones the read asked for. `doctor` now says when the sign-in lacks the permission, instead of blaming the Contributor role.
- `doctor` said a model's definition needed Contributor when the real reason was that Countermark hadn't asked for the permission, or you'd said no. It now says how to allow it (in a terminal, or with `agent.discovery: true`) or how to name the measures by hand.
- "Agent can't access the data" missed replies that said the data "isn't accessible", or asked "Please grant access". Those now count as not answered too. A reply that says only that the query failed stays unclear, since that can be any error.

## [0.1.1] - 2026-12-13

### Added

- `countermark init --tenant <directory ID>` (or `COUNTERMARK_TENANT`) writes `auth.tenant`, so a personal Microsoft account (outlook.com, hotmail.com) can sign in to Foundry. With `countermark.yaml` already there, `--tenant` alone sets it in the file and keeps everything else.

### Fixed

- `run` no longer ends as a pass when questions got errors instead of answers. If nothing was answered, it stops with the first error. If some were, it still writes the report, says how many weren't answered and why, and exits 3, and `run --resume` asks them again. The JSON report's `gate_passed` is false while any question is unanswered.
- The first Microsoft sign-in during `run` on a Foundry agent was cut short after 60 seconds, then started again for each question. It now happens once, before the first question, with the full 10 minutes.
- When `run` runs out of retries, the fix now matches the cause: a longer `run.timeout` for an agent that's too slow, its logs for an agent that keeps failing, your network for a dropped connection, and running slower only for rate limits.
- Signing in with a personal Microsoft account failed with no explanation. Microsoft takes only work or school accounts unless you name your directory. The sign-in prompt, the error and `doctor` now say so, with the exact fix and where to find your directory ID.
- Microsoft's sign-in refusals were shown as raw JSON with trace IDs. Multi-factor sign-in, Conditional Access, a wrong or expired client secret, a wrong tenant and an expired saved sign-in now each get a plain sentence and the fix.
- With no network, sign-in said the browser couldn't start. It now says it can't reach Microsoft's sign-in.
- `auth.method azure-cli`: the Azure CLI not being installed, not being signed in, or being slow to answer each get their own message. A slow `az` no longer fails after 10 seconds.
- In a CI job, signing in as a person now fails at once with what to use instead, rather than waiting 10 minutes for a code nobody can enter. `--device-code` still allows it.
- A sign-in setting that can't work, like a malformed `auth.tenant` or a service principal with no client ID, is now a config problem with its fix (exit 2), not "can't connect".
- A misspelt setting under `auth:`, or one close to a known setting under `agent:`, is now caught, with "did you mean". A YAML value of the wrong type, or a tab, is explained in plain words. A misspelt agent kind suggests the right one, and the list of kinds includes http and mcp.
- With an agent you built, a missing engine workspace or account now names the right setting, like `engine.powerbi.workspace`.
- Databricks: the browser sign-in over SSH or in CI now says to use a token, the Databricks CLI or a service principal, rather than waiting 5 minutes. A workspace URL that doesn't answer is named before a browser opens. A missing Databricks CLI says how to install it.
- `init` help lists every source kind and says where each platform's sign-in methods are. The wizard no longer marks the workspace, endpoint or URL as optional. Without a terminal, `init` says it needs `--agent` without mentioning `--yes`.
- A tests file that doesn't parse now comes with a fix. `--config` with a missing file names that file in the fix.
- Network errors now say what went wrong and how to fix it, instead of a raw Go error: nothing listening at the address, a host that doesn't exist, http where https was expected, a certificate this machine doesn't trust (often a company proxy), a web page where JSON was expected, or an answer that can't be read. This covers doctor and run for every platform.

## [0.1.0] - 2026-12-12

First public release.

### Added

- `countermark demo` tries it on sample data, with no account.
- `countermark init` and `doctor` connect your agent and its sources, and check access and permissions.
- `countermark gen` writes the tests from your sources: semantic models, metric views, verified queries and tables.
- `countermark run` asks the agent each question, works out the right answer on your platform, and scores the agent.
- For each wrong answer, the cause, read from the agent's DAX, SQL or Python query. When it can't tell, it says so.
- `countermark report` and `diff` open or export the report, and compare two runs.
- Agents: Microsoft Foundry prompt agents, tested live. In public preview: Foundry hosted agents and agent applications, Fabric and Power BI data agents, Databricks Genie, Snowflake Cortex Analyst and Cortex Agents, and any agent over HTTP or MCP.
- Read only: a query that could write is refused before it's sent.
- `--debug` logs hide questions, answers, values and secrets unless you ask for `--debug=full`.
- Every release has a checksums file, an SBOM for each archive, and a cosign signature.

