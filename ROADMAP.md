# Roadmap

What Countermark does now, what's being built next and what comes later. The same roadmap is at [countermark.sh/roadmap](https://countermark.sh/roadmap). Want something moved up? Vote on its issue with a thumbs up, or say why in a comment. The most wanted go first.

No dates: each part ships when it's tested.

## Now: in version 0.5.x

Each platform's release stage is defined on [Release stages](https://countermark.sh/docs/release-stages).

- Agents, generally available: Microsoft Fabric and Power BI data agents, Databricks Genie, Microsoft Foundry agents, and any HTTP or MCP agent
- Agents in public preview: Snowflake Cortex Analyst and Snowflake Cortex Agents
- Data and sources, generally available: dbt, SQL Server and Azure SQL, Postgres, KQL on Azure Data Explorer, Fabric Eventhouse and KQL databases, and Azure Monitor Log Analytics, and CSV, Parquet and Excel files
- Data in public preview: BigQuery
- Semantic models, example queries, test files and tables as sources of truth
- New in 0.5.0: KQL on Azure Data Explorer is generally available. The live test passed on a free Azure Data Explorer cluster.
- New in 0.5.0: browser sign-in for KQL, the default, with `doctor` naming the read permission and what to ask an admin for
- New in 0.5.1: KQL on Fabric Eventhouse and KQL databases, and on Azure Monitor Log Analytics, is generally available. The live tests passed on December 21, 2026, on an Eventhouse in a Fabric workspace and on a Log Analytics workspace.
- Power BI report visuals as a source of truth: each visual's number, with its filters and slicers, worked out with DAX against the report's semantic model
- Databricks AI/BI dashboards as a source of truth: each widget's number, worked out from its dataset SQL on your SQL warehouse
- Discovery: measures found in your database from the views, routines and queries your team already wrote, on SQL Server and Azure SQL, Postgres, BigQuery, files and KQL
- `countermark verify`, which checks a report against the config, tests and data it was made from (public preview)
- Each question asked several times with `--repeat`, with a flip rate and a gate on it
- HTML, Markdown, JSON and JUnit reports, a README badge and a GitHub Action
- `countermark ci init`, which writes the CI workflow, and `doctor --ci`, which checks it can run with nobody there
- Commands: `demo`, `init`, `discover`, `doctor`, `gen`, `run`, `report`, `diff`, `verify`, `ci init`, `auth signout`, `telemetry`, `self-update`, `version`
- Install with the script, Homebrew, Scoop, Docker, `.deb` and `.rpm` packages or GitHub Releases, with signed checksums and an SBOM for each archive

### In public preview

- Questions taken from query history, with `gen --from-history`: the filters, periods and groupings your team uses most
- Phrasing checks: does the answer change when the question is reworded? With a gate, `--fail-on-phrasing`
- Retail calendars in discovery: 4-4-5, 4-5-4 and 5-4-4 periods and 53-week years, read from your calendar table

## Next

- Countermark for Fabric: a Fabric workload that runs Countermark checks from inside a Fabric workspace, with scheduled runs, history and sign-off. In development.

## Later

- Maybe a hosted version for teams, with score history, alerts and team admin. The CLI never loses features to it. See [GOVERNANCE.md](GOVERNANCE.md).

## Not planned

| Not planned | Why |
| --- | --- |
| An LLM judge for scoring | Countermark compares numbers from your own platform. An LLM guessing whether an answer looks right is the problem we're solving. |
| A query gate in front of the agent | Countermark never sits in front of the agent's queries. The planned Guard checks answers after the agent replies, inside your own runner. |
| Our own data agent | We test agents. We don't sell one. |
| Storing your data | Everything runs on your machine or in your CI. |
