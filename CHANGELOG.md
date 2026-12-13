# Changelog

All notable changes to Countermark. Newest first.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org/). Until 1.0, minor versions may include breaking changes, and we'll always call them out under **Breaking**.

## [Unreleased]

### Added

- `run --repeat N` asks each question N times, from 1 to 5, each in a new conversation. Also set as `run.repeat` in `countermark.yaml`. A question passes only when every run is right. The terminal summary, the HTML report, the JSON report and the pull request comment show "Right every time", the flip rate (the percent of questions whose runs gave different answers) and each flipped question with every run's answer. With `--repeat 1`, the default, none of this shows.
- `run --min-consistency N` (or `score.min_consistency`) fails the run, exit 1, when the flip rate is above N percent. It needs `--repeat` of 2 or more.
- "Why it failed" explains a flip in plain words, like "Gave 2 different answers in 3 runs.", and its fix prompt says to ask again with `--repeat`.
- `diff` works across repeated runs: it shows every run's answer for newly broken questions, the flip rate before and after, and the questions that now give different answers.
- The JSON report adds `repeat`, `consistency` (with `max_flip_rate` and `passed` when `--min-consistency` is set), and `runs` and `agreed` for each test, only when each question was asked more than once.
- A small "Tested with Countermark" link to countermark.sh at the bottom of the HTML report, the Markdown report and the pull request comment. Turn it off with `report.credit: false`. The JSON report's `credit` field says whether it's on.
- `agent.discovery: true` allows Countermark to read Fabric agent and model definitions without asking. Fabric requires the Item.ReadWrite.All and SemanticModel.ReadWrite.All permissions for that, even to read.

### Changed

- Fabric's write permissions are asked for only by `init`, `gen` and `doctor`, in a terminal, after saying in plain words that Fabric requires them even to read and that Countermark never writes. Both are asked for in one sign-in, and a no lasts for the rest of the command. `run` never asks: it asks the agent without the definition when the permission wasn't granted. Without a terminal, they aren't asked for, where before Countermark went ahead and opened a second sign-in.
- Countermark's Fabric client refuses any request that isn't a read before it's sent: only GET, and POST to getDefinition and executeQueries.

### Fixed

- Reading a Fabric definition that comes back as a long-running operation failed with 403 InsufficientScopes for people who signed in with `auth.method: user`, even after allowing Item.ReadWrite.All. The operation was checked with the default permissions instead of the ones the read asked for. `doctor` now says when the sign-in lacks the permission, instead of blaming the Contributor role.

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

