# Architecture

How the Countermark code fits together. Read this before your first big pull request.

## The one rule

**The core knows nothing about any platform.** Platform code sits behind three interfaces. Platform packages import the core; the core never imports a platform package. Adding a platform never touches `gen`, `score` or `report`.

## Flow

```
 sources of truth                                            your agent
       |                                                         ^
       v                                                         |
 TruthSource --> catalog --> gen --> tests ------------------> AgentClient --> reply
                                       |                                         |
                                       v                                         v
                                 QueryEngine --> expected              extract numbers
                                                     |                           |
                                                     +-------> score <-----------+
                                                                 |
                                                                 v
                                                        run file + report
```

## Packages

| Package | Job |
| --- | --- |
| `cmd/countermark` | `main`. Nothing else. |
| `internal/cli` | Commands, flags, help, output modes, exit codes |
| `internal/config` | Load, validate and default `countermark.yaml`, plus its JSON schema |
| `internal/model` | Shared types: Source, Measure, Dimension, Test, Result, Run |
| `internal/sources/<kind>` | One `TruthSource` per kind of source |
| `internal/engines/<dialect>` | One `QueryEngine` per query language |
| `internal/agents/<kind>` | One `AgentClient` per kind of agent |
| `internal/gen` | Question writing, value sampling, phrasings |
| `internal/run` | Asks the agent: worker pool, shared rate limit, retries with backoff, keeps finished answers on Ctrl+C |
| `internal/platform` | Connects a config to one platform's agent, engine, sources and `doctor` checks. One file per platform registers itself |
| `internal/score` | Number extraction, comparison, causes, the score |
| `internal/report` | HTML (embedded template), Markdown, JSON, JUnit, badge SVG |
| `internal/ui` | Terminal styles, symbols, spinners, progress, plain mode |
| `internal/telemetry` | The only code that sends usage data |
| `internal/update` | Self-update for script installs |
| `internal/demo` | Embedded sample model, questions and sample agent |
| `testdata/` | Fixtures, fake server replies and golden files |

## The three interfaces

```go
type TruthSource interface {
    Kind() string                                        // "powerbi-model", "genie-examples", "file", ...
    Grade() Grade                                        // A, B or C
    Discover(ctx context.Context) (*Catalog, error)      // measures, dimensions, dates, example queries
    Tests(ctx context.Context, cat *Catalog, opt GenOptions) ([]Test, error)
}

type QueryEngine interface {
    Dialect() string                                     // "dax", "databricks-sql", "snowflake-sql", "tsql"
    Compile(q Query) (string, error)                     // structured query to text
    Execute(ctx context.Context, text string) (*Table, error)
    SampleValues(ctx context.Context, dim Dimension, n int) ([]string, error)
}

type AgentClient interface {
    Describe(ctx context.Context) (*AgentInfo, error)    // name, data sources, example queries if readable
    Ask(ctx context.Context, question string) (*Reply, error) // text, numbers if structured, the agent's query if exposed
}
```

`init` calls `AgentClient.Describe` to find sources of truth on its own.

## The test file

`tests/countermark.tests.yaml` is the contract between `gen` and `run`. Each test has an ID, grade, source, question, phrasings, structured query, expected answer, `computed_by` and `computed_at`. `gen` only rewrites tests whose source changed.

The file is a plain YAML list of tests. Its first comment line names the format ("Format 1"), so the list itself stays easy to read and edit by hand. Tests written by hand need only `id`, `question` and `expected`.

Changing the format is a breaking change and needs a proposal (see [GOVERNANCE.md](GOVERNANCE.md)). Until 1.0, older formats are migrated on read.

## Grades and the score

- **A**: semantic layers and verified or example queries.
- **B**: question files written by people.
- **C**: simple counts and sums on plain tables.

`score = pass / (pass + fail + unclear) x 100`, over the grades in `score.headline_grades` (A and B by default). Source conflicts never count.

## Running questions

`run` uses a worker pool (`--concurrency`, default 4) with a rate limit per platform, retries with back-off on 429 and 5xx, and a timeout per question. Each question is its own conversation, so workers share no state. With `--repeat N` a worker asks each question N times, one after another, each in a new conversation, and `score.Combine` turns the attempts into one result that passes only when every attempt passed. With `--phrasings N` the worker then asks up to N of the test's other phrasings, once each, and `score.CheckPhrasings` marks each one whose number matches none of the main question's answers, within the scorer's tolerance. The verdict stays the main question's. Ctrl+C saves finished answers; `--resume` carries on. Results go to `.countermark/runs/<run-id>.json`.

## Errors

- Every error the user sees has three lines: what happened, why it matters, and the exact command or docs page that fixes it.
- Platform API errors keep the platform name and request ID, never tokens.
- A failure on one test never stops the run.
- Exit codes: 0 pass, 1 below the gate, 2 config or permission problem, 3 unreachable or rate limited past retries, 4 interrupted.

## Logging and secrets

- `--debug` logs every API call with auth headers redacted.
- No code path writes tokens, connection strings or data values to logs, reports or usage data. Reviewers check this on every pull request.

## Testing

| Layer | Where | Network |
| --- | --- | --- |
| Unit | Next to the code | No |
| Fake servers | `testdata/<platform>/`, built from each platform's documented request and response shapes | No |
| Golden | `testdata/golden/`: every terminal screen in colour and plain mode, and report output | No |
| Live | Only when `CM_LIVE_FABRIC=1`, `CM_LIVE_DATABRICKS=1` or `CM_LIVE_SNOWFLAKE=1` is set | Yes, your accounts |

## Releases

GoReleaser builds static binaries for Windows, macOS and Linux on amd64 and arm64, writes checksums and SBOMs, signs with Sigstore and publishes to GitHub Releases, Homebrew, Scoop, `.deb` and `.rpm`, and `ghcr.io`, all from one tag. See [docs/maintainers/releasing.md](docs/maintainers/releasing.md).
