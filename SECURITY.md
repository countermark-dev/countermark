# Security policy

Countermark connects to people's data platforms with their own credentials. We take that seriously.

## Reporting a vulnerability

**Please don't open a public issue.**

Email **security@countermark.sh** with:

- what you found and where (file, command, version)
- how to reproduce it
- what an attacker could do with it
- whether you'd like to be credited, and how

You can also use GitHub's private vulnerability reporting: the **Security** tab on this repo, then **Report a vulnerability**.

## What happens next

| When | What |
| --- | --- |
| Within 2 working days | We confirm we got your report |
| Within 10 working days | We tell you whether we can reproduce it and how serious we think it is |
| As soon as it's fixed | We release a patched version and publish a GitHub security advisory |
| After the fix is out | We credit you in the advisory and the changelog, if you want |

We ask that you give us 90 days to fix it before you talk about it publicly. If it's being exploited already, we'll move faster and tell you.

## Who handles reports

Countermark is owned by Izusoft Technologies. Reports to security@countermark.sh are read by the maintainers listed in [MAINTAINERS.md](MAINTAINERS.md), and kept private until a fix is out.

## Supported versions

| Version | Security fixes |
| --- | --- |
| Latest minor release (0.x) | Yes |
| Older releases | No. Please upgrade. |

Once we reach 1.0, we'll support the latest two minor versions.

## What's in scope

- The `countermark` CLI and the install script at countermark.sh
- The GitHub Actions `countermark-dev/setup-countermark` and `countermark-dev/setup-countermark/comment`
- The Docker image `ghcr.io/countermark-dev/countermark`
- The Homebrew tap and Scoop bucket in `countermark-dev`
- Release checksums and signatures

## Things we especially want to hear about

- Any way credentials, tokens or keys could be written to logs, reports or usage data
- Any way names, questions, answers or data values could leave a user's machine through usage data
- Command injection through `countermark.yaml`, question files, model definitions or agent replies
- Script injection in the HTML report from agent replies or source data
- A tampered release or install script

## How Countermark handles your credentials

- It reads credentials from environment variables, your existing CLI logins and config files, or your OS keychain. It doesn't copy them anywhere.
- Tokens it gets itself, through a browser or device code sign-in, are kept in your OS keychain, not in plain files. The browser sign-in uses the authorization code flow with PKCE, and the code comes back to a local address (http://localhost on a free port) in a form post, not in the URL.
- It only needs read access. It never writes to your models, tables or agents.
- Secrets never go in `countermark.yaml`. Only the names of environment variables, like `${AGENT_TOKEN}`.
- `--debug` logs leave out auth headers and tokens, and replace every value in questions, queries, results and answers with its type and length. `--debug=full` keeps those values and says so before it starts.

## Verifying a download

Every release has a `checksums.txt` and a Sigstore signature made by our GitHub Actions release workflow. No long-lived signing key exists.

```bash
sha256sum -c checksums.txt --ignore-missing
cosign verify-blob \
  --certificate-identity-regexp "^https://github.com/countermark-dev/countermark/" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --bundle checksums.txt.sigstore.json checksums.txt
```

Windows binaries aren't code-signed yet, and macOS binaries aren't notarized. Installing through Scoop, winget or Homebrew avoids the warnings that causes.
