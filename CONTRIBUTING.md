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
4. Open one pull request per issue, with `Closes #N` in the description.

You're welcome to use coding agents. You're responsible for what you submit, so read and test it first.

## Sign your commits off

Add a sign-off line with `git commit -s`. It means you agree to the [Developer Certificate of Origin](https://developercertificate.org): you wrote the change, or have the right to submit it under this project's license. You keep your copyright.
