# Governance

This page says who makes decisions about Countermark and how that will change as more people get involved. It's short on purpose. We'll grow it when the project needs more.

## Right now

Countermark is a young project with one maintainer: **Abdulrafiu Izuafa** ([@Ramseyxlil](https://github.com/Ramseyxlil)).

The maintainer:

- reviews and merges pull requests
- decides what goes on the roadmap
- cuts releases
- handles security reports
- enforces the [Code of Conduct](CODE_OF_CONDUCT.md)

Decisions are made in the open, in issues, pull requests and Discussions, so anyone can see why something was done. The exceptions are security reports and code of conduct reports, which stay private.

## Roles

| Role | Who | What they can do |
| --- | --- | --- |
| **Contributor** | Anyone who opens an issue, sends a pull request, answers a question or improves the docs | Everything that doesn't need write access |
| **Reviewer** | Contributors trusted to review pull requests in an area they know (an adapter, the docs) | Approve pull requests in their area. A maintainer still merges. |
| **Maintainer** | People with write access, listed in [MAINTAINERS.md](MAINTAINERS.md) | Merge, triage, release, vote on project decisions |
| **Lead maintainer** | Abdulrafiu Izuafa | Final call when maintainers can't agree. Holds the trademark and controls the release process. |

## Becoming a reviewer or maintainer

We'd much rather have more maintainers than fewer. Here's the path.

**Reviewer:** you've had at least 3 pull requests merged in one area and reviewed a few others there. Any maintainer can nominate you. You can also ask.

**Maintainer:** you've had at least 5 meaningful pull requests merged, you've been reviewing for at least 2 months, and you've shown good judgement and kindness in issues and reviews. A maintainer nominates you in a private maintainers discussion. You're added if no maintainer objects within 7 days.

The first time three people other than the lead maintainer meet the maintainer bar, we'll invite them together and move to the voting model below.

## How decisions are made

**Day to day:** a pull request needs one maintainer approval to merge. Maintainers don't merge their own pull requests without a second approval, except for typos and release housekeeping.

**Bigger changes** (a new command, a change to the test file format, a new required dependency, anything that breaks existing users): start with a proposal in Discussions under the "Proposals" category. Leave it open for at least 7 days.

**Once there are three or more maintainers:** we aim for consensus. If we can't get there, maintainers vote and a simple majority wins. The lead maintainer can veto only on licence, trademark, security or telemetry questions, and has to explain why in public.

## Things that always need extra care

These need a written proposal and approval from the lead maintainer, whatever else this page says:

- anything that changes what telemetry sends
- anything that would send company data (model names, questions, answers, queries, values) off the user's machine
- changing the licence
- using the Countermark name or logo in a new way

## The project and any paid service

A paid hosted service for teams (score history, alerts, team admin) may come later. It doesn't exist today. If it does, these promises hold.

We commit to the following, in writing, so nobody has to wonder:

1. The CLI stays under Apache 2.0.
2. Anything that runs only on the user's own machine goes in the open source CLI, not a paid product.
3. We won't add features to the CLI whose only purpose is to push people to pay.
4. Usage data stays anonymous and easy to turn off, and the code that sends it stays in one public file.
5. If we ever stop maintaining the project, we'll hand it to the community maintainers along with the GitHub org.

## Changing this document

Same as a bigger change: a proposal in Discussions, open for 7 days, then a pull request.

_Last updated: December 2026_
