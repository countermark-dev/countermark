# Changelog

All notable changes to Countermark. Newest first.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org/). Until 1.0, minor versions may include breaking changes, and we'll always call them out under **Breaking**.

## [Unreleased]

### Fixed

- `run` no longer ends as a pass when questions got errors instead of answers. If nothing was answered, it stops with the first error. If some were, it still writes the report, says how many weren't answered and why, and exits 3, and `run --resume` asks them again. The JSON report's `gate_passed` is false while any question is unanswered.
- The first Microsoft sign-in during `run` on a Foundry agent was cut short after 60 seconds, then started again for each question. It now happens once, before the first question, with the full 10 minutes.
- When `run` runs out of retries, the fix now matches the cause: a longer `run.timeout` for an agent that's too slow, its logs for an agent that keeps failing, your network for a dropped connection, and running slower only for rate limits.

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

