# Contributing to Countermark

Thanks for wanting to help. Countermark is small, and every bug report, question idea and platform makes a real difference.

This page covers how to get the code running, what we're looking for, and how a change gets merged. If anything here is unclear, that's a bug too. Open an issue.

## Ways to help

You don't have to write Go to help.

- **Report a bug.** Especially a reply from an agent that Countermark scored wrong. Those are the most useful reports we get. Remove any company data first.
- **Suggest a question type.** If agents keep getting a certain kind of question wrong, we want to test it.
- **Improve the docs.** If you got stuck setting it up, tell us where. The docs live in the [website repo](https://github.com/countermark-dev/website).
- **Write code.** Fix a bug, add a question type, or add a whole new platform.
- **Answer questions** in [Discussions](https://github.com/countermark-dev/countermark/discussions).

Look for issues labelled [`good first issue`](https://github.com/countermark-dev/countermark/labels/good%20first%20issue) if you want somewhere to start.

## Before you start on something big

Open an issue or a discussion first for anything that takes more than a day: a new platform, a new command, a change to the test file format. A short "I'd like to build X, here's my plan" saves you from building something we can't merge.

Small fixes don't need an issue. Just send the pull request.

## Getting the code running

You need the latest stable Go and Git.

```bash
git clone https://github.com/countermark-dev/countermark.git
cd countermark
git config core.hooksPath .githooks   # checks staged files for secrets, needs gitleaks
go build ./cmd/countermark
go test ./...
golangci-lint run
```

`go test ./...` runs fully offline. Every platform has fake servers in `testdata/`, built from the platform's documented API shapes, so you can work on the Databricks code without a Databricks account. If you have `make`, `make test lint` runs the same checks.

To run against a real platform, set its live flag and credentials:

```bash
CM_LIVE_DATABRICKS=1 go test ./internal/... -run Live
```

See the [platform setup docs](https://countermark.sh/docs/fabric) for the credentials each one needs. Live tests never run on pull requests from forks.

## How the code is laid out

```
cmd/countermark/        main
internal/cli/           commands, flags, help, output modes
internal/config/        countermark.yaml load, validate, defaults, JSON schema
internal/model/         shared types
internal/sources/       sources of truth, one folder per kind
internal/engines/       query engines, one folder per dialect
internal/agents/        agent clients, one folder per kind
internal/gen/           question writing, value sampling, phrasings
internal/score/         number extraction, comparison, causes, score
internal/report/        html, md, json, junit, badge
internal/ui/            terminal output
internal/telemetry/     the only code that sends usage data
internal/update/        self-update
internal/demo/          the built-in sample
testdata/               fixtures, fake server replies, golden files
```

The core never imports a platform package. Platform packages import the core. Keep it that way. [ARCHITECTURE.md](ARCHITECTURE.md) has the details.

## Adding a platform

A platform is supported once it has up to three parts. You can send them as one pull request or three.

```go
type TruthSource interface { Kind() string; Grade() Grade; Discover(...); Tests(...) }
type QueryEngine interface { Dialect() string; Compile(...); Execute(...); SampleValues(...) }
type AgentClient interface { Describe(...); Ask(...) }
```

Rules for platform code:

1. **The right answer comes from the platform's own engine.** Run the query on the platform. Never compute the expected answer in Go from copied data.
2. **Read the platform's current API docs first.** Build the fake server from the documented request and response shapes. Don't guess them.
3. **Reuse the credentials people already have.** If the platform has a standard config file or CLI login, read it. Don't invent a new one.
4. **Add a `doctor` check** for every permission or setting the code needs, with the exact fix in the message.
5. **Write the docs page** in the website repo.

## Adding an edge case

An edge case is a small database built to trip discovery or scoring, with the answer Countermark must give for it. Every case runs in CI on DuckDB, Postgres and SQL Server, so a fix can never quietly come undone.

1. Copy the newest folder in `testdata/edge-cases` to the next number, like `040-your-case`.
2. Edit its `case.yaml`: the id and slug, a title, what the database looks like, the `trap` (what could go wrong) and the `must` (what Countermark has to do). Describe the tables and how their rows are made under `tables`. Use made-up names, and the smallest database that shows the problem.
3. Say what discovery must and must not propose. If one database rightly differs, say so under `on:`.
4. Run `go test ./internal/discover/edgecases -update` to write `golden.json`, then read it line by line. It's the answer every database must give from then on.
5. Run `go run ./tools/siteref`, which updates the edge-case list on the site.
6. If it came from a Break Countermark issue, link the issue and say how you'd like to be credited.

The same cases run against Postgres and SQL Server in CI, so you only need DuckDB on your machine.

## Sending a pull request

1. Fork the repo and create a branch from `main`.
2. Make your change, with tests.
3. Run `go test ./...` and `golangci-lint run`.
4. Sign off every commit (see below).
5. Open the pull request and fill in the template.

A maintainer will reply within 5 working days. If you hear nothing after a week, comment on the pull request and mention @Ramseyxlil.

### Sign off your commits (DCO)

We use the [Developer Certificate of Origin](https://developercertificate.org/) instead of a contributor agreement. It means you confirm you wrote the code, or have the right to send it, under the project's licence.

Add `-s` when you commit:

```bash
git commit -s -m "Add ranked list matching for top N questions"
```

That adds a line like `Signed-off-by: Your Name <you@example.com>`. A check looks at every commit. Forgot? Run `git commit --amend -s` or `git rebase --signoff main`.

### Commit messages

One short line in plain English saying what changed. Add a body only if the why isn't obvious.

```
Fix percent answers being read as fractions
```

### What reviewers look at

- Does it have tests?
- Do tests and lint pass on Linux, macOS and Windows?
- Does it keep the core free of platform code?
- Could it send any company data anywhere it shouldn't? Look hard at usage data and logging.
- Are the docs updated?

## Usage data changes

Any change to what Countermark sends goes in `internal/telemetry/telemetry.go` and the [Usage data](https://countermark.sh/docs/usage-data) page, and needs the lead maintainer's approval. We never add fields that could hold names from someone's model, question text, answers, queries or data values.

## Writing style

Every word users see (CLI messages, docs, README) uses plain words and short sentences. Say what happened, then what to do. No em dashes, no exclamation marks in errors, no emojis in CLI output. [docs/brand.md](docs/brand.md) has the list of words we don't use.

## Reporting security issues

Don't open a public issue. Email security@countermark.sh. See [SECURITY.md](SECURITY.md).

## Code of conduct

Everyone taking part follows our [Code of Conduct](CODE_OF_CONDUCT.md). Be kind, assume good intent, and remember most people here are doing this in their spare time.

## Licence

By contributing, you agree your work is released under the [Apache 2.0 licence](LICENSE), the same as the rest of the project.
