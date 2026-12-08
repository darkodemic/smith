# ADR-0036: git hooks through lefthook: build and lint before a commit, tests and govulncheck before a push

Status: ADOPTED and implemented (29 October 2026, operator: "let's add pre-commit hooks to the project so that lint, test, build always run before a commit or before a push"); `lefthook.yml`, `task hooks`, lefthook pinned in `mise.toml`; hooks are installed once per clone with `task hooks` (section 2, D3) | Date: 29 October 2026 | Related: ADR-0023 (go-task, `Taskfile.yml`), `.github/workflows/ci.yml`, `lefthook.yml`, `mise.toml`, `CLAUDE.md` Rule 1 | Addendum 5 November 2026: the hooks unset the hook environment variables that relocate the repository (T-0032), section 6 | Addendum 21 November 2026: CI runs the hook commands, `mirror` and `mod-tidy` included (ADR-0039, proposed), section 7

## 1. Context

CI (`.github/workflows/ci.yml`) runs build, golangci-lint, `go test -race` and govulncheck on every push and pull request, with tools at the versions `mise.toml` pins. Locally nothing runs before a commit: the checkpoint rhythm `task build lint test vuln` (ADR-0023) is manual and depends on someone remembering it. A commit that does not compile or does not pass lint is discovered only in CI, after the push, and is then fixed with a new commit or an `--amend`.

Facts (checked on 29 October 2026, on the development host, Go 1.27.3):

- Check durations on `main` of 29 October 2026, with a warm Go cache: `go build ./...` 1.9 s; `golangci-lint run ./...` 1.6 s (22 s CPU); `go mod tidy -diff` 0.03 s; `go test -race -count=1 ./...` 1 min 57 s (69 packages, all pass). The integration tests (`task integration`) take over ten minutes and need the rootless Docker daemon.
- Git hooks live in `.git/hooks` of the shared git directory (`git rev-parse --git-path hooks` from a worktree returns `.git/hooks` of the main clone), so they are the same for the main clone and for every worktree under `.worktrees/` where parallel sessions work.
- lefthook (Go, a single binary without dependencies) is in the mise registry (`aqua:evilmartians/lefthook`); the latest release is 2.2.2. The installed hook is an `sh` script that looks for `lefthook` on PATH, then at the absolute path of the binary it was installed with (mise's), then through `mise exec -- lefthook`. It reads the `lefthook.yml` configuration on every run, from the worktree where the hook fired; a configuration change does not need a reinstall.
- Tried in a scratch repository with 2.2.2: a hook in a worktree whose branch has no `lefthook.yml` prints a notice and lets the commit through (exit 0); a hook in a worktree with the configuration runs it; a commit with a PATH without lefthook goes through the absolute path from the script.
- lefthook skips a job by `glob` when no staged file matches, runs jobs in parallel (`parallel: true`), has `fail_text` and `assert_lefthook_installed` (the hook fails when the binary is not found, instead of silently letting the commit through).
- `go mod tidy -diff` (Go 1.23+) prints the difference and returns an error without changing files.

## 2. Decision

### D1. lefthook, pinned in `mise.toml`, configuration in `lefthook.yml`

`lefthook = "2.2.2"` goes into `[tools]` next to go-task and golangci-lint; `mise install` brings it like the rest of the toolchain. The configuration is `lefthook.yml` in the repository root, with `min_version: 2.2.2` and `assert_lefthook_installed: true`.

### D2. Split by cost: seconds before a commit, minutes before a push

| Hook | Job | Command | When |
| --- | --- | --- | --- |
| `pre-commit` | `mirror` | `diff CLAUDE.md AGENTS.md` | only when one of those two files is staged (Rule 1 from `CLAUDE.md`) |
| `pre-commit` | `mod-tidy` | `go mod tidy -diff` | when `*.go`, `go.mod` or `go.sum` is staged |
| `pre-commit` | `build` | `go build ./...` | always |
| `pre-commit` | `lint` | `task lint` | always |
| `pre-push` | `test` | `task test` | always |
| `pre-push` | `vuln` | `task vuln` | always |

The jobs of one hook run in parallel. `pre-commit` finishes in about a second with a warm cache, a few tens of seconds with a cold one; `pre-push` in about two minutes. Integration tests, packages and the benchmark stay outside the hooks (duration, Docker).

Where the Taskfile has a task, the hook calls it (`task lint`, `task test`, `task vuln`), so the hook, CI and the person at the keyboard run the same definition, and `task lint` already has a fallback to `mise exec` and to `go vet`. `build` is `go build ./...` as in CI (`task build` would write into `bin/`). `mirror` and `mod-tidy` are only in the hook: they are cheap, and CI has not run them so far.

golangci-lint and `go build` read the worktree, not the index: a partially staged file is checked as it is on disk. That is a known limitation and it is accepted; the alternative (checking out the index into a temporary directory) costs more than it is worth.

### D3. Installation is explicit: `task hooks`, once per clone

`task hooks` runs `lefthook install`, which writes the `pre-commit` and `pre-push` scripts into the clone's `.git/hooks`. It is done once per clone; worktrees share the hooks, and each runs its own branch's `lefthook.yml`, so a branch without the configuration (an older branch, another agent in its worktree) goes through without checks, with a notice. There is no automatic installation (from `mise install`, from the Taskfile, from a test): whoever clones, chooses. `README.md` and `docs/runbooks/dev-quickstart.md` list the step.

### D4. Bypassing is deliberate and leaves CI as the gate

`LEFTHOOK=0 git commit` or `git commit --no-verify` (the same for push) skips the hook; CI then stays the only check. A real `git push` always runs `pre-push`, also when there are no new commits and when it deletes a branch on the remote (tried in a scratch repository with a bare remote); for deleting a branch `LEFTHOOK=0 git push --delete` is acceptable. By hand: `lefthook run --all-files pre-commit` checks the whole repository, not only staged files; `lefthook run --force pre-push` runs the tests and govulncheck without a push (without `--force` a manual call has no refs on stdin, so lefthook skips every job with the message `no matching push files`). Agents in sessions do not bypass the hooks; a hook failure is a finding fixed before the commit (`CLAUDE.md`, the git hooks section).

### D5. Outside the hooks

Rule 2 from `CLAUDE.md` (the cheatsheet with a CLI surface change) is not checked mechanically: the heuristic "`cmd/smith` changed, but `docs/CLI_CHEATSHEET.md` did not" would fail falsely on most commits in that directory. It stays with review. The nfpm recipes (`TestCommittedRecipesMatchRender`) and the Taskfile (`TestListsMatchTaskfile`) are already covered by tests, so by `pre-push`.

## 3. Evidence

From the worktree `.worktrees/git-hooks`, without installing the hooks (`--no-auto-install`, `.git/hooks` left empty), 29 October 2026:

- `lefthook validate`: `All good`.
- `lefthook run --no-auto-install --all-files pre-commit`: `mirror`, `mod-tidy`, `lint` (`0 issues.`), `build` pass, 1.11 s in total.
- `lefthook run --no-auto-install pre-push`: without refs on stdin both jobs skipped (`no matching push files`, 0.01 s); with `--force`: `vuln` passes in 3.2 s (0 vulnerabilities in called code, 1 in a module that is not called), `test` passes in 112 s (69 packages), 1 min 53 s in total.
- Negative trials: a line added to `AGENTS.md`, then `lefthook run --file AGENTS.md pre-commit`: `mirror` fails with its `fail_text`, the hook returns 1; an unformatted function added to `internal/version/version.go`, then `lefthook run --file ... pre-commit`: `lint` fails (`File is not properly formatted (gofmt)`), the hook returns 1; both files restored with `git checkout`. In a scratch repository with a bare remote `pre-push` ran on a push of new commits, on a push without new commits and on a branch deletion.

## 4. Consequences

**Positive.** A commit that does not compile, does not pass lint, has an untidy `go.mod` or a diverged `CLAUDE.md` and `AGENTS.md` does not get made; a push with a failing test or a known vulnerability does not go out. CI becomes a confirmation, not the first place an error shows. The same check definition in three places (Taskfile, hook, CI).

**Negative.** One more tool in `mise.toml` and one step after a clone (`task hooks`). A push waits two minutes of tests; the `go test` cache does not shorten that because `task test` has `-count=1` (deliberately, as in CI). govulncheck before a push needs the network; without it the push fails until it is skipped.

**Risks.** A new vulnerability in the database blocks the push of unrelated work; it blocks CI too, so it is the same event, earlier. A hook in a worktree without `lefthook.yml` prints a notice on every commit until the branch is merged with `main`; that is noise, not an error. The absolute path in the installed script goes stale when the pin is raised; the script then finds lefthook through PATH or `mise exec`, and `lefthook install` after `mise install` refreshes it.

## 5. Alternatives considered

- **pre-commit (Python framework).** Needs Python and its own environment per hook; Go hooks in it are shell wrappers around the same commands anyway. The repository's toolchain is Go and mise, and lefthook fits without a new runtime dependency.
- **Own scripts in `.githooks/` with `core.hooksPath`.** No dependencies, but no parallelism, no filter by staged files, no `skip`/`fail_text`, and `core.hooksPath` is set per clone anyway, so the same step as `task hooks`. On top of that, lefthook refuses to install while `core.hooksPath` is set, so the two approaches exclude each other.
- **husky.** A Node dependency in a Go repository.
- **Automatic installation through a mise hook (`[hooks] postinstall`) or through the Taskfile.** A hidden side effect of `mise install`, and in CI it would try the same. An explicit step is clearer.
- **All checks before a commit.** Two minutes per commit would push people and agents to `--no-verify`; the split by cost keeps a commit under five seconds.
- **Leave it as it is (manual `task build lint test vuln`).** That is the state that led to this ADR.

## 6. Addendum, 5 November 2026 (hook environment and worktrees, T-0032)

Git exports `GIT_DIR`, `GIT_INDEX_FILE` and `GIT_PREFIX` to every hook, and from a worktree also `GIT_COMMON_DIR`, as absolute repository paths (checked in a scratch repository on 5 November 2026; from the main checkout `GIT_INDEX_FILE` is relative, so the error was not visible when the ADR was adopted). The first push from a worktree with `task test` in the pre-push hook therefore ran the tests of the `internal/localrepo` package over the operator's repository: `core.bare=true`, a changed `origin`, test branches, a tag and a commit on top of the branch being pushed. Fix: the jobs `build`, `lint`, `test` and `vuln` in `lefthook.yml` run through `env -u` for those variables, and every git call in the code and tests builds its environment through `internal/gitenv.Environ()`, which removes the same variables. The risk from section 4 ("a hook in a worktree") gets this item. Details and evidence in ticket T-0032.

## 7. Addendum, 21 November 2026 (CI runs the hook commands, ADR-0039)

D2 says that `mirror` and `mod-tidy` are only in the hook and that CI has not run them. With ADR-0039 (proposed on 21 November 2026, implemented in the same change as this addendum) that no longer holds: `.github/workflows/ci.yml` runs every command of the table in D2 (`diff CLAUDE.md AGENTS.md`, `go mod tidy -diff`, `go build ./...`, `task lint`, `task test`, `task vuln`), with the tools `mise.toml` pins, and adds `task secrets`, a gitleaks scan of the git history that the hooks do not run. A hook skipped with `LEFTHOOK=0` or `--no-verify` (D4) is therefore caught by CI for all six checks, not for four. The hooks themselves are unchanged.
