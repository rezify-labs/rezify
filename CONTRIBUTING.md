# Contributing to Rezify

Thank you for helping. This guide covers setup, the checks your change must pass and how a PR gets merged.

## Setup

- Go 1.26 or newer, Docker (for integration tests and image builds), Node.js 22 (for the OpenAPI lint).
- Install the linters once, at the versions CI uses: [golangci-lint](https://golangci-lint.run/) v2.15.0 and `go install golang.org/x/vuln/cmd/govulncheck@v1.10.0`.
- `make check` runs every gate CI runs: tidy check, lint, vulnerability scan, tests with the race detector, OpenAPI lint.
- `make fakes` starts fake FCM, APNs and Web Push servers for local runs. Rezify's tests never call real providers.

## How we work

1. Open an issue first for anything bigger than a small fix, so the design can be agreed before you write code.
2. Write the test first. Every bug fix comes with a test that fails without the fix.
3. Keep PRs focused. One concern per PR.
4. Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/): `feat:`, `fix:`, `docs:`, `test:`, `ci:`, `build:`, `chore:`.

## Rules the code follows

- Queries are set-based and bounded: keyset pagination, bulk writes, no N+1.
- Secrets never appear in logs, errors, metrics or API responses. Error messages do not reveal whether an id exists.
- Every route is declared in `openapi/rezify.yaml`; a test fails if the router and the contract differ.
- Every queue driver passes `internal/queue/queuetest`. Every provider passes its contract suite against the fakes in `test/fakeproviders`.
- Dependencies and GitHub Actions are pinned (actions to a commit SHA). New versions wait 14 days before we adopt them.
- Comments explain why, not what.

## Contributor License Agreement

Before your first PR can be merged, sign the [CLA](CLA.md): the CLA bot asks on your PR, and you sign by posting the comment it gives. You keep the copyright to your contribution; the CLA lets the project ship it under its licenses.

Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).
