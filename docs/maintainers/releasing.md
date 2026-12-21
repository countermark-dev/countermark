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

8. **Watch the release workflow.** It builds and signs:
   - a draft GitHub Release with binaries, `checksums.txt`, SBOMs and Sigstore bundles
   - a build provenance attestation for every file in `checksums.txt`, which anyone can check with `gh attestation verify <file> --repo countermark-dev/countermark`
   - `.deb` and `.rpm` packages
   - the Docker image `ghcr.io/countermark-dev/countermark:<version>` and `:latest`, when `CM_PUBLISH_PACKAGES` is `1`
   - the Homebrew cask and the Scoop manifest, kept as the `brew-and-scoop` artifact. They're pushed to the tap and the bucket only when `CM_PUBLISH_PACKAGES` is `1` and `TAP_GITHUB_TOKEN` is set.
9. **Publish the release.** The release workflow leaves a draft. Publish it by hand and mark it as latest. Its notes are one summary line, in the words of the website changelog entry, then the version's section from `CHANGELOG.md`:

   ```bash
   gh release edit v0.2.0 --repo countermark-dev/countermark --notes-file notes.md --draft=false --latest
   ```

10. **Homebrew and Scoop.** Unless the workflow pushed them, download the `brew-and-scoop` artifact from the release run and open one pull request in each repo: `Casks/countermark.rb` in `countermark-dev/homebrew-tap` and `bucket/countermark.json` in `countermark-dev/scoop-bucket`, on a branch named `countermark-<version>`, titled `countermark <version>`, signed off. Merge each once its checks pass.
11. **Check the installs.** These runs install the new version from every channel:
    - the homebrew-tap pull request installs the cask on macOS and Ubuntu
    - the scoop-bucket pull request installs the manifest on Windows
    - the internal repo's `action-test` workflow, once its pins move to the new release (the setup-countermark default, the snapshot commit and the expected version), runs the action on Ubuntu and Windows, and installs with `install.sh` from countermark.sh and from the Docker image at the version tag and `:latest`.

    The `install.sh` check passes only after the website shows the new version, so merge the website pull requests first and rerun it if it ran too early.
12. **Announce.** The changelog on countermark.sh and GitHub Discussions.

## Website pull requests for a release

A release with several parts often has one docs pull request per part on the website, each built on the one before. The website's `main` requires `reference matches the CLI` and `build and check` on every pull request, and those checks compare the site with the released CLI. Only the top of the stack has the full reference for the new version, so the lower pull requests can't pass them on their own. Don't bypass branch protection. Instead, after the CLI is released:

1. Point each pull request at the branch of the one below it (`gh pr edit <n> --base <branch below>`). The bottom one stays on `main`.
2. Squash-merge from the top down: the top pull request into the branch below it, then that one into the branch below it, and so on, until everything is on the bottom pull request's branch. Delete each branch once its pull request is merged.
3. Check that the bottom branch now has the same files as the top of the stack had, retitle its pull request to cover everything, and wait for its checks.
4. If `dco` fails, it's because GitHub's squash commits don't carry a sign-off that matches their author. Replace them with one signed-off commit that has the same files, and force-push:

   ```bash
   T=$(git rev-parse 'origin/<bottom branch>^{tree}')
   C=$(git commit-tree "$T" -p <the bottom pull request's own last commit> -F message.txt)
   git push --force-with-lease=<bottom branch>:<old head> origin "$C:refs/heads/<bottom branch>"
   ```

   `message.txt` ends with the `Signed-off-by:` line, and the commit's author and committer are the same person.
5. Squash-merge the bottom pull request into `main` once its checks pass.

Every pull request ends up merged, and `main` gets one commit with all the docs for the release.

## If something goes wrong

- **Bad binary:** don't delete the tag. Fix it and release a new patch version. Mark the bad release as a pre-release with a note.
- **Homebrew or Scoop not updated:** rerun the publish job. Those steps don't stop the release if they fail.

## Secrets the release workflow needs

| Secret | For |
| --- | --- |
| `POSTHOG_KEY` | The usage data key, built into release binaries only |
| `TAP_GITHUB_TOKEN` | Optional. Fine-grained token, contents read and write on `homebrew-tap` and `scoop-bucket` only. Without it, the cask and the manifest go in by pull request (step 10). |
| `GITHUB_TOKEN` (built in) | The release itself, `ghcr.io` and the Sigstore OIDC identity |

No signing keys are stored anywhere: signatures use Sigstore keyless signing through GitHub's OIDC token. Only the lead maintainer can change these secrets.
