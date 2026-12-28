# Contributing

Thanks for helping. A mistake here can lock thousands of students out of their accounts, so the project favors small, well-tested changes.

## Never share real student data

Don't put real names, student numbers, exports, screenshots or logs from a school in an issue, a pull request, a test or a commit. Use the made-up district in [`testdata/`](testdata/README.md).

If you posted some by accident, tell a maintainer right away. Editing a post doesn't remove it from its history.

## Pick something to work on

- `agent-ready` issues have everything needed to start, for a person or a coding agent.
- `needs-human-input` and `human` issues need something from a person first.
- Check that the issues listed under "Depends on" are closed.
- Comment on the issue before you start, so two people don't do the same work.

For anything without an issue, open one first.

## Make the change

1. Read the issue and the section of [`docs/SPEC.md`](docs/SPEC.md) it names.
2. Follow the rules and layout in [`AGENTS.md`](AGENTS.md). They apply to people too.
3. Add tests for each acceptance criterion.
4. Run the checks below.
5. Open one pull request per issue, with `Closes #N` in the description.

You're welcome to use coding agents. You're responsible for what you submit, so read and test it first.

## Run the checks

You need Go, git, make and a C compiler. Go downloads the other tools the first time.

```sh
make check         # format, license lines, vet, lint, test, vulnerability scan
make fmt           # fix formatting
make cross-build   # build for Linux and Windows
make licenses      # dependency licenses; run it when go.mod changes
```

On Windows, run `go test ./...`. CI runs the rest for you.

Changes to the Active Directory connector also need a test domain. It runs in Docker, holds only made-up accounts, and gets new passwords each time:

```sh
make ad-up         # start it, or replace it with a new one
make test-ad       # run the Active Directory tests
make ad-down       # remove it
```

[`docs/dev/windows-ad.md`](docs/dev/windows-ad.md) explains how to run the same tests on Windows Server, and where Samba behaves differently.

Start every new Go file with `// SPDX-License-Identifier: AGPL-3.0-or-later`. The allowed dependency licenses are listed in the [`Makefile`](Makefile).

## Sign your commits off

Add a sign-off line with `git commit -s`. It means you agree to the [Developer Certificate of Origin](https://developercertificate.org): you wrote the change, or have the right to submit it under this project's license. You keep your copyright.
