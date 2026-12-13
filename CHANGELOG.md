# Changelog

All notable changes to Countermark. Newest first.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org/). Until 1.0, minor versions may include breaking changes, and we'll always call them out under **Breaking**.

## [Unreleased]

### Added

- `countermark init --tenant <directory ID>` (or `COUNTERMARK_TENANT`) writes `auth.tenant`, so a personal Microsoft account (outlook.com, hotmail.com) can sign in to Foundry and Fabric.

### Fixed

- Signing in with a personal Microsoft account failed with no explanation. Microsoft takes only work or school accounts unless you name your directory. The sign-in prompt, the error and `doctor` now say so, with the exact fix and where to find your directory ID.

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

