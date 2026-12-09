# Triage

For maintainers and reviewers. How issues and pull requests get handled, so nobody waits in silence.

## Targets

| What | Reply within |
| --- | --- |
| New issue | 3 working days |
| New pull request | 5 working days |
| Security report | 2 working days (see [SECURITY.md](../../SECURITY.md)) |

A reply can be "thanks, looking at this next week". Silence is the thing to avoid.

## Labels

| Label | Meaning |
| --- | --- |
| `needs-triage` | New, nobody has looked yet |
| `bug` | Something is broken |
| `enhancement` | New feature or improvement |
| `platform` | Platform-specific: add `platform:fabric`, `platform:databricks`, `platform:snowflake`, `platform:http`, `platform:mcp` |
| `questions` | Question writing (`internal/gen`) |
| `scoring` | Answer extraction or comparison |
| `docs` | Documentation |
| `good first issue` | Small, well described, fine for a new contributor |
| `help wanted` | We'd welcome a pull request |
| `needs-info` | Waiting on the reporter. Closed after 14 days without a reply. |
| `wontfix` | Not something we'll do. Always explain why. |

## Triage steps for a new issue

1. Is it a security problem posted in public? Hide the details, thank them, move it to a private advisory.
2. Does it contain company data, names or credentials? Edit them out and tell the reporter.
3. Can you reproduce it, or is there enough to try? If not, ask for `countermark version`, `countermark doctor --json` and the command run with `--debug` (never ask for `--debug=full` in a public issue: it has company data in it), and label `needs-info`.
4. Label it, remove `needs-triage`.
5. If it's small and clear, add `good first issue` and a line on where in the code to look.

## Pull requests

- Check the DCO sign-off bot passed.
- Check the [PR checklist](../../.github/PULL_REQUEST_TEMPLATE.md), especially the data and telemetry lines.
- Be kind and specific. Suggest the change; don't just say it's wrong.
- First-time contributors: thank them in the review and in the changelog.
- Squash-merge, with a one-line commit message in plain English.

## Saying no

Some requests don't fit (an LLM judge, a query gate, storing data). Say no clearly, link to the "Not planned" section of the [roadmap](../../ROADMAP.md), and thank them for asking.
