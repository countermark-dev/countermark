# Releasing

For maintainers. A release is one tag. GoReleaser does the rest.

## Version numbers

Semantic versioning. Before 1.0:

- `0.x.0` for new features (may include breaking changes, always listed under **Breaking**)
- `0.x.y` for fixes only
- `0.x.y-rc.N` for release candidates. These are marked as pre-releases and don't update Homebrew or Scoop.

## Checklist

1. **Main is green.** CI passes on Linux and Windows. Pushes to main skip macOS to save minutes, so run `ci` and `release-check` by hand on main (Actions, then Run workflow) and check that the macOS jobs pass.
2. **Changelog.** Move everything under **Unreleased** in `CHANGELOG.md` into a new version heading with today's date. Thank contributors by GitHub handle.
3. **Citation.** Set the new version and date in `CITATION.cff`, `codemeta.json` and the README's citation block: `go run ./tools/citation -version 0.3.0 -date 2027-01-05`. CI fails if they don't match the newest changelog heading, and the release workflow stops if the tag doesn't match `CITATION.cff`.
4. **Docs.** Any new flag or config key is on the docs site.
5. **Roadmap.** `ROADMAP.md` matches [countermark.sh/roadmap](https://countermark.sh/roadmap): what this release ships moves to **Now**, what's being built moves to **Next**, and nothing has a date.
6. **Usage data.** If `internal/telemetry/telemetry.go` changed, the Usage data page matches it.
7. **Tag and push.**

   ```bash
   git switch main && git pull
   git tag -a v0.2.0 -m "v0.2.0"
   git push origin v0.2.0
   ```

8. **Watch the release workflow.** It builds, signs and publishes:
   - a GitHub Release with binaries, `checksums.txt`, SBOMs and Sigstore bundles
   - a build provenance attestation for every file in `checksums.txt`, which anyone can check with `gh attestation verify <file> --repo countermark-dev/countermark`
   - the Homebrew cask in `countermark-dev/homebrew-tap`
   - the Scoop manifest in `countermark-dev/scoop-bucket`
   - `.deb` and `.rpm` packages
   - the Docker image `ghcr.io/countermark-dev/countermark:<version>` and `:latest`
9. **Check the installs.** The install-test workflow installs from every channel on fresh Windows, macOS and Linux runners and runs `countermark demo`. Look at it.
10. **Announce.** The changelog on countermark.sh and GitHub Discussions.

## If something goes wrong

- **Bad binary:** don't delete the tag. Fix it and release a new patch version. Mark the bad release as a pre-release with a note.
- **Homebrew or Scoop not updated:** rerun the publish job. Those steps don't stop the release if they fail.

## Secrets the release workflow needs

| Secret | For |
| --- | --- |
| `HOMEBREW_SCOOP_TOKEN` | Fine-grained token, contents read and write on `homebrew-tap` and `scoop-bucket` only |
| `GITHUB_TOKEN` (built in) | The release itself, `ghcr.io` and the Sigstore OIDC identity |

No signing keys are stored anywhere: signatures use Sigstore keyless signing through GitHub's OIDC token. Only the lead maintainer can change these secrets.
