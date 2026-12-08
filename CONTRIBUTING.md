# Contributing to Smith

Smith is open to contributions: bug reports, fixes, documentation and
features. This file says how to build and test, which project rules a change
has to follow, and how a change is proposed, reviewed and licensed.

Found a vulnerability? Do not open an issue or a pull request for it. Report
it privately, as [`SECURITY.md`](SECURITY.md) describes.

## Before you start

Work is tracked in
[GitHub Issues](https://github.com/darkodemic/smith/issues).

- **A bug or a small fix** (a typo, a wrong message, an obvious defect): open
  an issue with the bug form, or send the pull request directly.
- **Anything larger** (new behaviour, a new command or flag, a change to how
  sandboxes are isolated, a new dependency): open an issue first and describe
  the problem and the behaviour you propose. Agreeing on the direction before
  the code exists saves a review round, and some changes need a recorded
  decision first (see [Project rules](#project-rules)).

## Setting up

Smith is Linux only. You need git and [mise](https://mise.jdx.dev); mise
installs everything else at the versions `mise.toml` pins: Go,
[go-task](https://taskfile.dev), golangci-lint, govulncheck, lefthook and the
packaging tools.

```sh
mise install      # the pinned toolchain
task hooks        # once per clone: install the git hooks
task build        # static binaries of every cmd/* into bin/
```

The commands assume mise is activated in your shell; otherwise prefix each one
with `mise exec --`, as in `mise exec -- task build`.

The entry points are tasks in `Taskfile.yml`, and `task --list` names all of
them. The ones a change normally needs:

| Task | What it does |
| --- | --- |
| `task build` | builds every command under `cmd/` into `bin/` |
| `task lint` | golangci-lint, with gofmt and goimports as formatters |
| `task test` | unit tests with the race detector (`go test -race -count=1 ./...`) |
| `task vuln` | govulncheck against the Go vulnerability database |
| `task hooks` | installs the git hooks, once per clone |
| `task integration` | integration and acceptance tests against a rootless Docker daemon |

`task test` needs no network, no Docker and no root, and it is what CI runs.

`task integration` is different. It runs the tests under `tests/integration/`
against a rootless Docker daemon (the socket `SMITH_TEST_DOCKER_HOST` names,
by default the current user's rootless socket), takes over ten minutes and is
not part of CI; it runs on the maintainer's development host. You are not
expected to run it for a change outside that area. When a change does touch
what those tests cover, such as the sandbox lifecycle, the backends or the
sandbox image, run it if you have such a daemon and say in the pull request
whether you did.

## Git hooks

`task hooks` installs two hooks through lefthook; `lefthook.yml` defines them
and
[ADR-0036](docs/plans-and-decisions/ADR-0036-git-hooks-lefthook.md) gives the
reasons. Git worktrees of a clone share them.

- **Before a commit**, in seconds: `go build ./...`, `task lint`,
  `go mod tidy -diff` when Go files, `go.mod` or `go.sum` are staged, and the
  check that `CLAUDE.md` and `AGENTS.md` are identical when one of the two is
  staged.
- **Before a push**, in about two minutes: `task test` and `task vuln`.
  govulncheck needs the network.

A failing hook is a finding to fix before the commit or the push, not a reason
for `--no-verify` or `LEFTHOOK=0`. To run a hook by hand:
`lefthook run --all-files pre-commit` and `lefthook run --force pre-push`.

## Continuous integration

`.github/workflows/ci.yml` runs on every pull request and on every push to
`main`: the same checks as the hooks, plus a secret scan. A pull request needs
a green run before it is merged.

## Project rules

[`CLAUDE.md`](CLAUDE.md) holds the project rules. They are written so that
coding agents read them, and they apply to people in the same way:

- **English only.** Everything in the repository and in its git history is
  written in English: code, comments, identifiers, user-facing strings, test
  names, documentation, file names, commit messages, branch names, and pull
  request titles, bodies and review comments.
- **`CLAUDE.md` and `AGENTS.md` are mirrored.** The two files must be
  identical; an edit to one goes into the other in the same commit.
  `diff CLAUDE.md AGENTS.md` prints nothing when they are.
- **A CLI change updates the cheatsheet.**
  [`docs/CLI_CHEATSHEET.md`](docs/CLI_CHEATSHEET.md) documents the complete
  `smith` command surface. When a command, an argument or a flag is added,
  removed or renamed, or a default or the meaning of a command changes, the
  cheatsheet changes in the same commit, written from the `--help` output of
  a freshly built binary and not from memory. Rule 2 in `CLAUDE.md` has the
  commands.
- **`main` changes through pull requests only.** Nobody commits on `main`,
  merges into it locally or pushes it, the maintainer and the maintainer's
  agents included: every change is a branch and a pull request, merged on
  GitHub. A conflict with `main` is resolved on the branch. Rule 4 in
  `CLAUDE.md` has the details.
- **Decisions are recorded.** A decision is an ADR under
  [`docs/plans-and-decisions/`](docs/plans-and-decisions/), named
  `ADR-NNNN-<slug>.md` and listed in that folder's `README.md`. A change that
  takes a new decision adds an ADR; a change that alters a recorded one amends
  it with a dated addendum, as the existing ADRs do. Raise the decision in the
  issue before you write it up.
- **Diagrams are mermaid.** A structured diagram in a markdown file is a
  mermaid fenced block, not ASCII art.

Documentation changes with the behaviour it describes: the README, the
runbooks under `docs/runbooks/`, and a line under `[Unreleased]` in
`CHANGELOG.md` for a change an operator will notice.

## Proposing a change

1. Fork the repository and create a branch from `main`. The history names
   branches by kind and topic: `fix/vm-share-gid`, `feat/commit-signing`,
   `docs/remote-use`.
2. Make the change with the hooks installed. Keep one pull request to one
   topic.
3. Open a pull request against `main`, fill in the template and link the issue
   it resolves.

### What a reviewable pull request looks like

- It says what changes for the operator or the developer, and why.
- A change in behaviour comes with tests that cover it.
- The documentation and, where the rules above ask for it, the cheatsheet and
  the ADR are updated in the same pull request.
- The hooks pass locally and CI is green.
- It holds no unrelated reformatting or refactoring.
- Smith is a security boundary. When a change touches isolation, credentials,
  egress or the root step of `smith install`, say so and name what it does to
  the invariants in [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md), section 7.

### Commit messages

The first line starts with the kind of change, optionally with the area in
parentheses, and goes on with a plain sentence that says what is true after
the commit:

```text
fix(test): cmd/smith tests never reach the operator's terminal
test(acceptance): the registry test counts the CDX series
build: Go 1.27.4 (GO-2026-6859)
```

The kinds in use are `feat`, `fix`, `docs`, `refactor`, `test`, `build` and
`chore`. A commit that implements a recorded decision names it in parentheses
at the end of the line, for example `(ADR-0037)`. A body says why when the
first line cannot.

Pull requests have been merged with merge commits so far, so every commit on
your branch stays in the history. Each one needs a message that stands on its
own.

### Review

Smith has one maintainer, who reviews every pull request. There is no promised
response time; a review comes when the maintainer gets to it. The maintainer
may ask for changes, or for an issue or an ADR first when a pull request takes
a decision the project has not taken yet.

## Coding agents

Changes written with a coding agent are welcome. `CLAUDE.md` and `AGENTS.md`
are the rules the agent reads; they hold the same text so that different
agent harnesses find it. The person who opens the pull request is its author
and answers for the change, so review what the agent produced before you ask
someone else to.

## Security

Smith runs coding agents in sandboxes and holds credentials for them. A
vulnerability never goes into a public issue, discussion or pull request;
[`SECURITY.md`](SECURITY.md) names the private channel and says what a useful
report contains.

Never paste real credentials, tokens or private keys into an issue or a pull
request, and check command output for them before you paste it.

## License

Smith is licensed under the Apache License, Version 2.0; see
[`LICENSE`](LICENSE). A contribution is submitted under the same license.
Section 5 of the license already provides that:

> Unless You explicitly state otherwise, any Contribution intentionally
> submitted for inclusion in the Work by You to the Licensor shall be under
> the terms and conditions of this License, without any additional terms or
> conditions.

There is no contributor license agreement and no sign-off line to add.
Contribute only what you have the right to submit under that license.

Every dependency so far is under a permissive license (BSD-3-Clause, MIT or
Apache-2.0). A pull request that adds one names it and its license.
