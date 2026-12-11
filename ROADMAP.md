# Roadmap

What we're working on and what's next. Want something moved up? Vote on its issue with a thumbs up, or say why in a comment. The most-wanted platforms go first.

Dates are targets, not promises.

## Now: v0.1 (January 2027)

- Fabric data agents, Databricks Genie, Snowflake Cortex Analyst and Cortex Agents, Microsoft Foundry agents, and any HTTP or MCP agent
- Sources of truth: Power BI and Fabric semantic models, Databricks metric views, Snowflake semantic views, example and verified queries, CSV, Excel, YAML and JSON question files, tables
- Commands: `demo`, `init`, `doctor`, `gen`, `run`, `report`, `diff`, `telemetry`, `self-update`, `version`
- HTML, Markdown, JSON and JUnit reports, a README badge, and a GitHub Action with pull request comments
- Install with the script, Homebrew, Scoop, winget, Docker or GitHub Releases

## Next: v0.2 (February 2027)

- dbt MetricFlow as a source of truth
- CSV, Parquet and Excel data through a built-in DuckDB
- Postgres, SQL Server, BigQuery and KQL
- Signed Windows builds

## Later: v0.3 (March 2027)

- Power BI report visuals and Databricks dashboards as sources
- Questions taken from query history
- Phrasing checks: does the answer change when the question is reworded?

## After that

- A hosted version for teams: score history, alerts, team admin. The CLI never loses features to it. See [GOVERNANCE.md](GOVERNANCE.md).

## Not planned

| Not planned | Why |
| --- | --- |
| An LLM judge for scoring | Countermark compares numbers from your own platform. An LLM guessing whether an answer looks right is the problem we're solving. |
| A query gate in front of the agent | Countermark tests agents from the outside, the way a user asks. |
| Our own data agent | We test agents. We don't sell one. |
| Storing your data | Everything runs on your machine or in your CI. |
