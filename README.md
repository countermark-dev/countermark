<p align="center">
  <img src="docs/assets/brand/countermark-logo.svg" alt="Countermark" width="240">
</p>

<p align="center">
  <b>Catch your data agent's wrong numbers before your CFO does.</b><br>
  Tests for Fabric data agents, Databricks Genie, Snowflake Cortex Analyst and Cortex Agents, Microsoft Foundry agents and the agents you build yourself.
</p>

<p align="center">
  <a href="https://github.com/countermark-dev/countermark/releases"><img src="https://img.shields.io/github/v/release/countermark-dev/countermark" alt="Release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache%202.0-blue" alt="Licence"></a>
  <a href="https://github.com/countermark-dev/countermark/actions/workflows/ci.yml"><img src="https://github.com/countermark-dev/countermark/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://scorecard.dev/viewer/?uri=github.com/countermark-dev/countermark"><img src="https://api.scorecard.dev/projects/github.com/countermark-dev/countermark/badge" alt="OpenSSF Scorecard"></a>
  <a href="https://www.bestpractices.dev/projects/18403"><img src="https://www.bestpractices.dev/projects/18403/badge" alt="OpenSSF Best Practices"></a>
  <a href="https://countermark.sh/docs/quickstart"><img src="https://img.shields.io/badge/docs-countermark.sh-16181D" alt="Docs"></a>
</p>

<p align="center">
  <a href="https://stcountermarkmedia.blob.core.windows.net/media/countermark-demo-databricks-2026-12-17.mp4"><img src="docs/assets/demo/countermark-demo-databricks.gif" width="960" alt="Countermark testing a Databricks Genie space. Genie says the gross margin in Q1 of fiscal 2025 was 33.9%, but its SQL used January to March, the calendar quarter. The right answer from the metric view is 35.11%. countermark run asks 40 questions three times each and scores the space 83, with six failures caused by reading the fiscal year as the calendar year. The report shows each wrong answer next to the right one. The fiscal calendar is added to the space's instructions in Genie, the failed questions are asked again, the score goes from 83 to 100, and Genie now answers 35.1%."></a>
  <br>
  <sub>A real run on our own Genie test space, recorded December 17, 2026. <a href="https://stcountermarkmedia.blob.core.windows.net/media/countermark-demo-databricks-2026-12-17.mp4">Watch the full 3-minute video with sound</a>, or <a href="https://countermark.sh/docs/databricks">with captions on countermark.sh</a>.</sub>
</p>

---

Someone asks your data agent "What was revenue for Bikes in 2025?" It answers "$4.6M". Your model says $4,812,336.52. The agent used `Sales Amount` instead of your `Revenue` measure, and nobody noticed.

Testing an agent properly means writing many questions and working out every right answer by hand.

Countermark does the work for you:

1. It reads your sources of truth: semantic models, your agent's example queries, test files and tables.
2. It writes test questions from them, using real values from your data.
3. It gets every right answer by running a real query on your own platform (DAX, Databricks SQL, Snowflake SQL). No LLM judges anything.
4. It asks your agent the same questions, compares numbers with numbers, scores it out of 100 and explains every failure by cause.

Everything runs on your machine or in your CI. No data from your company ever comes to us.

## Watch it

[![The Countermark demo: four real runs on a Microsoft Foundry agent, two fixes to its instructions, and the CI gate. 3 min 8 s, with captions.](docs/assets/videos/demo-poster.png)](https://stcountermarkmedia.blob.core.windows.net/media/demo.mp4)

The full demo (3:08). [Captions (.vtt)](https://stcountermarkmedia.blob.core.windows.net/media/demo.vtt) · [Transcript](docs/assets/videos/demo-transcript.txt)

Voiced demos for each platform, recorded December 17, 2026 from real runs on our own test agents:

- [Databricks Genie](https://stcountermarkmedia.blob.core.windows.net/media/countermark-demo-databricks-2026-12-17.mp4) (3:00) · [Captions](https://stcountermarkmedia.blob.core.windows.net/media/countermark-demo-databricks-2026-12-17.vtt)
- [Your own agent over HTTP](https://stcountermarkmedia.blob.core.windows.net/media/countermark-demo-http-2026-12-17.mp4) (2:48) · [Captions](https://stcountermarkmedia.blob.core.windows.net/media/countermark-demo-http-2026-12-17.vtt)
- [An MCP agent](https://stcountermarkmedia.blob.core.windows.net/media/countermark-demo-mcp-2026-12-17.mp4) (2:45) · [Captions](https://stcountermarkmedia.blob.core.windows.net/media/countermark-demo-mcp-2026-12-17.vtt)

New videos every week on the [Countermark YouTube channel](https://www.youtube.com/@countermark-dev): real agent mistakes in under a minute, and step by step guides to testing your own agent. Start with [Databricks Genie Gave the Wrong Answer: How to Test Genie Accuracy](https://youtu.be/tmh8qgPIiCo).

## Try it in one minute

```bash
curl -fsSL countermark.sh/install | sh
countermark demo
```

The demo has a built-in sample model and a sample agent that makes the mistakes real agents make. No account, no setup, no network.

## Install

One binary. No runtime needed.

```bash
# macOS and Linux
curl -fsSL countermark.sh/install | sh
brew install countermark-dev/tap/countermark

# Windows
scoop bucket add countermark https://github.com/countermark-dev/scoop-bucket
scoop install countermark

# Docker
docker run --rm -v "$PWD:/work" ghcr.io/countermark-dev/countermark demo
```

Every release has `checksums.txt` and a Sigstore signature. See [Install](https://countermark.sh/docs/install) for how to verify a download.

## Test your own agent

```bash
countermark init      # pick your agent and sign in; finds your sources of truth
countermark doctor    # checks every connection and permission, with the fix for each
countermark gen       # writes the tests and gets each right answer from your platform
countermark run       # asks the agent, scores it, writes the report
```

Then open `countermark-report.html`. Start with the top cause under "Why it failed".

## What it works with

| Agent being tested | Where the right answers come from | Release stage | Limitations |
| --- | --- | --- | --- |
| Microsoft Fabric and Power BI data agents | Power BI and Fabric semantic models, Power BI report visuals, the agent's example queries, lakehouse and warehouse tables, KQL database tables | Generally available | In CI with a service principal, data agents answer only on lakehouse sources, not semantic model sources. Warehouse and KQL database sources are untested live. |
| Databricks Genie | Metric views, AI/BI dashboards, Genie example SQL and benchmarks, tables | Generally available | |
| Microsoft Foundry (prompt and hosted agents) | Any of the sources above, named under `engine:`, plus test files | Generally available | Agent applications are Public preview. |
| Snowflake Cortex Analyst | Semantic views, verified queries, tables | Public preview | |
| Snowflake Cortex Agents | The semantic views its Cortex Analyst tools use, their verified queries, tables | Public preview | |
| Your own agent over HTTP | Any of the above, plus CSV, Excel, YAML or JSON test files | Generally available | |
| MCP agents | Any of the above | Generally available | |
| dbt (MetricFlow) | MetricFlow metrics | Generally available | Uses the MetricFlow CLI (mf query) locally. Tested on DuckDB only. Read-only. Questions cover full years, last quarter and last month. |
| SQL Server and Azure SQL | Measures you list in countermark.yaml, or tables | Generally available | You list the measures by hand. Without them, table mode (grade C). Checked on Azure SQL with Microsoft Entra sign-in, and on SQL Server 2022 with a SQL login. Read-only. |
| Postgres | Measures you list in countermark.yaml, or tables | Generally available | You list the measures by hand. Without them, table mode (grade C). Checked on Azure Database for PostgreSQL 17 with Microsoft Entra sign-in, and on PostgreSQL 17 with a password. Read-only. |
| BigQuery | Measures you list in countermark.yaml, or tables | Public preview | You list the measures by hand. Without them, table mode (grade C). Signs in with Google Application Default Credentials. |
| KQL: Fabric Eventhouse and KQL databases, Azure Data Explorer, Azure Monitor Log Analytics | Measures you list in countermark.yaml, found by discovery, or tables | Generally available | Generally available on all three: the live tests passed on December 21, 2026, on a free Azure Data Explorer cluster, an Eventhouse in a Fabric workspace and a Log Analytics workspace. Signs in with Microsoft Entra in the browser (the default), through the Azure CLI, a service principal or env. Every query passes a KQL read-only guard and is sent with Kusto's read-only request properties. Read-only. |
| CSV, Parquet and Excel files | Measures you list in countermark.yaml, or tables | Generally available | Needs the DuckDB command line, version 1.2 or later, and its excel extension for Excel files. You list the measures by hand. Without them, table mode (grade C). Checked with DuckDB 2.0.1 on CSV, Parquet and Excel files, on Windows and Linux. Read-only. |

What each release stage means: [Release stages](https://countermark.sh/docs/release-stages).

**Query history on Fabric Eventhouse.** On a Fabric Eventhouse or KQL database, Countermark can't read query history yet, so discovery and `gen --from-history` don't propose questions from it. Everything else works there. See [#135](https://github.com/countermark-dev/countermark/issues/135).

**Fabric in CI with a service principal.** In our live test, a Fabric data agent whose only source was a lakehouse answered a service principal. One whose source was a semantic model never answered it, even with the setup Microsoft's [service principal page](https://learn.microsoft.com/en-us/fabric/data-science/data-agent-service-principal) asks for: Member on the workspace and read access to the model. Microsoft's [source control page](https://learn.microsoft.com/en-us/fabric/data-science/data-agent-source-control) says service principals are supported "only as part of ALM scenarios". Warehouse sources weren't tested. For an agent over a semantic model, sign in as a user (`auth.method: user`) to test it.

Every test has a grade so you know how far to trust it: **A** from a semantic layer or a verified query, **B** from a test file, **C** from plain tables. The score counts A and B by default.

## Commands

| Command | What it does |
| --- | --- |
| `countermark demo` | Full run on built-in sample data |
| `countermark init` | Connects your agent and finds sources of truth |
| `countermark doctor` | Checks every connection and permission, with fixes |
| `countermark discover` | Proposes measures from a database's tables, with the reason for each |
| `countermark definitions` | Lists, confirms, edits and removes the measure definitions your team trusts |
| `countermark gen` | Writes tests and gets the right answers |
| `countermark run` | Asks the agent, scores it, writes the report |
| `countermark report` | Rebuilds or exports the last report |
| `countermark diff` | Compares two runs |
| `countermark auth signout` | Forgets saved sign-ins |
| `countermark telemetry` | Shows or changes usage data |
| `countermark self-update` | Updates a script install |
| `countermark version` | Version and build |

Run `countermark <command> --help` for examples and every flag, or read [Commands](https://countermark.sh/docs/commands).

## Use it in CI

On GitHub, use the [Setup Countermark](https://github.com/marketplace/actions/setup-countermark) action from the GitHub Marketplace:

```yaml
- uses: countermark-dev/setup-countermark@v1
- run: countermark run --gate 75
```

`run` exits with 1 when the score is below the gate, so the check fails. Set `comment: true` on the action to post the score on every pull request. See [GitHub Actions](https://countermark.sh/docs/github-actions).

## Configuration

`countermark init` writes `countermark.yaml` for you. A small one:

```yaml
version: 1
agent:
  kind: genie
  workspace: https://adb-1234567890123456.7.azuredatabricks.net
  space: Sales Genie
sources:
  - auto
  - file: tests/finance-questions.xlsx
score:
  gate: 75
```

Secrets never go in this file. Use environment variables, like `${AGENT_TOKEN}`. Full reference: [countermark.yaml](https://countermark.sh/docs/config).

For SQL and KQL sources, `definitions.yaml` next to `countermark.yaml` holds the measures your team has confirmed, with who confirmed each and when. Questions on a confirmed measure are graded High. Run `countermark definitions confirm sales --by "Ada Lovelace"` to add one; Countermark runs it once, read-only, and keeps it only if it returns a number. See [Measure definitions](https://countermark.sh/docs/definitions).

## Usage data

From a terminal, after showing a notice once, the CLI sends anonymous counts so we know which platforms and commands to work on: a random install ID, the CLI version, OS and CPU, the command name, the platform kind, the number of tests, a score band, the run time and an error code. It never sends names, questions, answers, queries, numbers, file paths or credentials. In CI, from a pipe or a script, and with `--yes`, it sends nothing.

Turn it off with `countermark telemetry off` or `DO_NOT_TRACK=1`. All of it is in one file: [`internal/telemetry/telemetry.go`](internal/telemetry/telemetry.go). Details: [Usage data](https://countermark.sh/docs/usage-data).

## Questions

**Is an LLM grading the answers?**
No. The right answer comes from your own platform, and numbers are compared with numbers.

**Does it need write access?**
No. It only reads. `countermark doctor` lists exactly what it needs.

**Is it free?**
Yes. The CLI is Apache 2.0 and does the whole job on your machine.

**My agent isn't listed.**
If it has an HTTP endpoint or speaks MCP, it works. See [Your own agent](https://countermark.sh/docs/http).

## Contributing

Bug reports, question ideas and new platforms are all welcome. Start with [CONTRIBUTING.md](CONTRIBUTING.md). Security problems go to security@countermark.sh, not public issues. See [SECURITY.md](SECURITY.md).

## Cite Countermark

If you use Countermark in research or a report, please cite it. GitHub's "Cite this repository" button reads [CITATION.cff](CITATION.cff), and [codemeta.json](codemeta.json) has the same details for software catalogues. More formats: [countermark.sh/cite](https://countermark.sh/cite).

<!-- cite:start (written by tools/citation from CITATION.cff) -->
APA:

> Izuafa, A. (2026). *Countermark* (Version 0.6.0) [Computer software]. Izusoft Technologies. https://github.com/countermark-dev/countermark

BibTeX:

```bibtex
@software{izuafa_countermark_2026,
  author    = {Izuafa, Abdulrafiu},
  title     = {Countermark},
  version   = {0.6.0},
  year      = {2026},
  publisher = {Izusoft Technologies},
  url       = {https://github.com/countermark-dev/countermark},
  license   = {Apache-2.0}
}
```
<!-- cite:end -->

## Licence

[Apache 2.0](LICENSE). The Countermark name and logo are covered by [TRADEMARKS.md](TRADEMARKS.md).

Built by [Abdulrafiu Izuafa](https://abdulrafiu.xyz).
