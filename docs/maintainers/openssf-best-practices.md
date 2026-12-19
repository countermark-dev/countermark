# OpenSSF Best Practices answers

For maintainers. These are the answers for the [OpenSSF Best Practices badge](https://www.bestpractices.dev) at the passing level, with where each one is shown. Copy them into the form when the project is registered, then add the badge to the README.

The project isn't registered yet: registering needs the lead maintainer to sign in to bestpractices.dev.

## Basics

| Criterion | Answer | Where |
| --- | --- | --- |
| description_good | Met | README, first paragraph |
| interact | Met | [SUPPORT.md](../../SUPPORT.md): issues, Discussions, email |
| contribution | Met | [CONTRIBUTING.md](../../CONTRIBUTING.md) |
| contribution_requirements | Met | CONTRIBUTING.md: tests, lint, DCO sign-off, writing style |
| floss_license | Met | Apache-2.0, [LICENSE](../../LICENSE) |
| floss_license_osi | Met | Apache-2.0 is OSI approved |
| license_location | Met | `LICENSE` at the top of the repo, SPDX header in every Go file |
| documentation_basics | Met | countermark.sh/docs, source in the website repo |
| documentation_interface | Met | countermark.sh/docs/commands and /docs/config |
| sites_https | Met | countermark.sh and github.com are HTTPS only |
| discussion | Met | GitHub issues and Discussions, searchable and linkable |
| english | Met | All docs and issues in English |
| maintained | Met | Releases in CHANGELOG.md |

## Change control

| Criterion | Answer | Where |
| --- | --- | --- |
| repo_public | Met | github.com/countermark-dev/countermark |
| repo_track | Met | Git |
| repo_interim | Met | Every change is a pull request to `main` |
| repo_distributed | Met | Git |
| version_unique | Met | One tag per release |
| version_semver | Met | [releasing.md](releasing.md), Version numbers |
| version_tags | Met | `v*` tags |
| release_notes | Met | [CHANGELOG.md](../../CHANGELOG.md), Keep a Changelog format |
| release_notes_vulns | Met | SECURITY.md: fixes get an advisory and a changelog entry |

## Reporting

| Criterion | Answer | Where |
| --- | --- | --- |
| report_process | Met | Issue forms in `.github/ISSUE_TEMPLATE` |
| report_tracker | Met | GitHub issues |
| report_responses | Met | [triage.md](triage.md) |
| enhancement_responses | Met | triage.md |
| report_archive | Met | GitHub issues are public and kept |
| vulnerability_report_process | Met | [SECURITY.md](../../SECURITY.md) |
| vulnerability_report_private | Met | security@countermark.sh and GitHub private vulnerability reporting |
| vulnerability_report_response | Met | SECURITY.md: acknowledgement within 3 working days |

## Quality

| Criterion | Answer | Where |
| --- | --- | --- |
| build | Met | `go build ./...`, `make build` |
| build_common_tools | Met | The Go toolchain, GoReleaser |
| build_floss_tools | Met | Both are open source |
| test | Met | `go test ./...` |
| test_invocation | Met | `make test` |
| test_most | Met | Coverage floors per package in `.github/workflows/ci.yml` |
| test_continuous_integration | Met | `ci` workflow on every pull request |
| test_policy | Met | CONTRIBUTING.md: every change comes with tests |
| tests_are_added | Met | Recent pull requests each add tests |
| tests_documented_added | Met | CONTRIBUTING.md, Sending a pull request |
| warnings | Met | `go vet`, golangci-lint (`.golangci.yml`), gosec |
| warnings_fixed | Met | Lint and gosec fail the build |
| warnings_strict | Met | Lint runs on every pull request and fails the build on any finding |

## Security

| Criterion | Answer | Where |
| --- | --- | --- |
| know_secure_design | Met | The lead maintainer; [ARCHITECTURE.md](../../ARCHITECTURE.md) and the trust guarantees |
| know_common_errors | Met | gosec, CodeQL, fuzz tests |
| crypto_published | Met | Only Go's standard library crypto and TLS |
| crypto_call | Met | No home-made crypto |
| crypto_floss | Met | Go's standard library |
| crypto_keylength | Met | Go's TLS defaults |
| crypto_working | Met | No broken algorithms; SHA-256 for fingerprints |
| crypto_weaknesses | Met | Same |
| crypto_pfs | N/A | Countermark is a client; servers choose |
| crypto_password_storage | N/A | Countermark stores no passwords. Platform sign-ins use each platform's own login or the OS credential store |
| crypto_random | Met | `crypto/rand` for the install ID |
| delivery_mitm | Met | Releases over HTTPS, signed with Sigstore cosign, with SBOMs and build provenance attestations |
| delivery_unsigned | Met | The install scripts check each download against `checksums.txt`, and check its signature when cosign is installed |
| vulnerabilities_fixed_60_days | Met | No open vulnerabilities; govulncheck runs on every pull request |
| vulnerabilities_critical_fixed | Met | Same |
| no_leaked_credentials | Met | gitleaks workflow on every push |

## Analysis

| Criterion | Answer | Where |
| --- | --- | --- |
| static_analysis | Met | CodeQL, gosec, golangci-lint, govulncheck |
| static_analysis_common_vulnerabilities | Met | CodeQL and gosec |
| static_analysis_fixed | Met | gosec and lint findings fail the build; CodeQL findings are triaged under Security |
| static_analysis_often | Met | Every pull request (CodeQL default setup, gosec, lint, govulncheck) |
| dynamic_analysis | Met | Go fuzz tests, and the race detector on every CI test run |
| dynamic_analysis_unsafe | N/A | Go is memory safe; no `unsafe` or cgo in Countermark's own code |
| dynamic_analysis_enable_assertions | Met | Tests run with `-race` |
| dynamic_analysis_fixed | Met | Each fuzz finding is fixed with a seed that reproduces it, kept in the fuzz test |
