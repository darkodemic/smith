# ADR-0023: go-task instead of make for build, test and release

Status: ADOPTED and implemented (11 October 2026, operator: "Let's replace make with go-task"; `Taskfile.yml` replaced `Makefile`, go-task pinned in `mise.toml`, section 7); D7 amended on 21 November 2026: `docs/RELEASE_NOTES.md` no longer exists (section 8) | Date: 11 October 2026 | Related: ADR-0017 (packaging: `package-build`, `units`, `image-helpers`, `packages`, rules for new code), ADR-0007 (test levels, `integration`), `Taskfile.yml`, `mise.toml`

## 1. Context

The entry points for build, tests, lint and packaging were in the `Makefile`. Make served there only as a command runner:

- all 19 targets are in `.PHONY`; none uses make's file dependencies, so make never skips work. The Go build cache provides incrementality;
- real dependencies exist only between targets: `packages` needs `package-build units image-helpers completions licenses`, `completions` needs `package-build`, `helper-pins` needs `build image-helpers`;
- make is not pinned. Go, golangci-lint, govulncheck, nfpm and go-licenses are in `mise.toml`, while make came from the host, in the version the distribution ships;
- the syntax is make's: `$$` in shell loops, tabs, `$(shell ...)`, `?=` for overrides, `$(if ...)`.

Facts (checked on 11 October 2026):

- The latest go-task release is 3.54.0 (`mise ls-remote task`). In the mise registry the tool is called `task`, and the binary is `task`. The Arch package `go-task` installs `/usr/bin/go-task`, so a different command name; that is one more reason for the tool to come from `mise.toml`, not from the host.
- Go is already pinned in `mise.toml` (1.26.6) and in `go.mod` (`go 1.26.6`).
- Variables in go-task 3.53 and 3.54 (tried in a scratch Taskfile): an argument `task X VAR=v` takes precedence over a global variable and flows into variables derived from it (e.g. `LDFLAGS` from `VERSION`, `DATE` from `SOURCE_DATE_EPOCH`); a variable from the environment does not change a global variable of the same name, but is visible in a template when the Taskfile does not define that variable; a variable defined in the task itself takes precedence even over an argument; `run: once` runs a shared dep once per invocation.
- The test `TestListsMatchMakefile` in `internal/packaging` read the `Makefile` with a regex (package paths, `IMAGE_HELPERS`, `dist/` directories, the dependencies of the `packages` target).

## 2. Decision

### D1. `Taskfile.yml` replaces `Makefile`

The `Makefile` is deleted. `Taskfile.yml` in the repository root (go-task, schema `version: '3'`) has the same tasks under the same names: `build`, `package-build`, `units`, `test`, `lint`, `vuln`, `integration`, `bench`, `acceptance`, `acceptance-gate`, `image-helpers`, `helper-pins`, `completions`, `licenses`, `licenses-report`, `nfpm-recipes`, `packages`, `clean`. `task` without an argument runs `build`, as make ran the first target. Every task has a `desc`, so `task --list` lists them all with a description. Commands, flags and output paths were carried over one to one.

| Before | Now |
| --- | --- |
| `make build` | `task build` |
| `make lint test vuln` | `task lint test vuln` (in order, like make) |
| `make packages RELEASE=1` | `task packages RELEASE=1` |
| `make image-helpers IMAGE_BIN=bin/linux-amd64` | `task image-helpers IMAGE_BIN=bin/linux-amd64` |

### D2. go-task is pinned in `mise.toml`

`task = "3.54.0"` goes into `[tools]` next to Go. `mise install` brings the whole toolchain; no host package is needed. Go stays at 1.26.6 and is not changed by this ADR; it was raised to 1.27.2 in a separate change the same day (checkpoint 77 in `IMPLEMENTATION_MILESTONES.md`).

### D3. Variables: the same names, override as an argument

The variables keep their names from the `Makefile` (`GO`, `BIN`, `DIST`, `VERSION`, `COMMIT`, `SOURCE_DATE_EPOCH`, `DATE`, `PKG_*`, `PACKAGES`, `IMAGE_BIN`, `IMAGE_HELPERS`, `RELEASE`, `NFPM`). They are changed with an argument: `task packages PACKAGES=dist/packages-2`.

Only `SOURCE_DATE_EPOCH` (the standard variable of reproducible builds) and `SMITH_TEST_DOCKER_HOST` (the documented way to pick a socket) are read from the environment, through `${VAR:-default}` in an `sh:` variable, plus `RELEASE` and `NFPM`, which the Taskfile does not define globally, so from the environment they are visible in the template. go-task does not read make's other `?=` values (`GO=... make build`) from the environment; no document used them that way, and the argument works.

`NFPM` is the only override a task-level variable would swallow, so the `packages` task computes `NFPM_CMD`: `NFPM` when given, otherwise `nfpm` from PATH, otherwise the one from `mise.toml`. An empty result stops the task through `preconditions` with the same message as before.

### D4. Dependencies as `deps`, every task once per invocation

Target dependencies become `deps`. go-task runs them in parallel, which is safe because they write into different directories, and the Go build cache handles parallel builds. `run: once` at the Taskfile level keeps the semantics of make prerequisites: `package-build`, which both `packages` and `completions` need, runs once, and `completions` waits for it to finish.

### D5. No `sources` and `generates`

All tasks stay without per-file caching, like `.PHONY` targets: every invocation does the whole job, and the Go build cache provides the speed. Per-file caching would add state in `.task/` and the question of whether an output is stale, without a visible benefit.

### D6. The value check reads `Taskfile.yml`

`TestListsMatchTaskfile` replaces `TestListsMatchMakefile`: it reads `Taskfile.yml` through `gopkg.in/yaml.v3` and checks `PKG_BINDIR`, `PKG_LIBEXEC`, `PKG_DATADIR`, `PKG_UNITDIR` against `PackageLayout()`, `IMAGE_HELPERS` against `ImageHelpers`, `DIST: dist`, that the Taskfile creates every `dist/` output the recipes package, that the tasks the recipes assume exist, and that `packages` has exactly the dependencies `package-build units image-helpers completions licenses`.

### D7. Living documents move to `task`, history stays

These move to `task`: `README.md`, `docs/runbooks/dev-quickstart.md`, `docs/runbooks/quickstart.md`, `packaging/README.md`, `docs/CLI_CHEATSHEET.md` (prose only, the CLI does not change), `images/interactive/README.md`, guidance messages and comments in code, the header of the generated nfpm recipes, the checkpoint rule in `IMPLEMENTATION_MILESTONES.md` and the rules for new code in ADR-0017.

These stay as they are, because they record what happened: `docs/observations/` (including the generated `benchmarks.md`, which the next `task bench` rewrites), earlier entries in the progress log, `docs/RELEASE_NOTES.md`, `CHANGELOG.md` for 0.1.0, ADR-0013, ADR-0014 and ADR-0018, and the milestone deliveries in `IMPLEMENTATION_MILESTONES.md`. A target and a task have the same name, so `make X` in those documents means `task X`.

## 3. Evidence of equivalence

From the same tree, before the code changes, with both tools (11 October 2026):

- `make build BIN=<scratch>/make-bin` and `make packages`, then `task build BIN=<scratch>/task-bin` and `task packages`: all 11 binaries from `bin/` and all 31 files from `dist/` (eight packages, `SHA256SUMS`, package binaries, units, image helpers, completions, `THIRD_PARTY_LICENSES`) are byte-identical (`diff -r`).
- `task --dry packages RELEASE=1` and `make -n packages RELEASE=1` give the same commands, including `-release`, `-describe`, `-epoch` and the path to nfpm from `mise.toml`.

## 4. Consequences

**Positive.** The runner is pinned and the same on every host, like the rest of the toolchain. `task --list` lists all tasks with a description. YAML has no `$$` and no tabs, and `preconditions` gives a message without a manual `test || { echo; exit 1; }`. go-task finds `Taskfile.yml` from a subdirectory too and runs the commands from the repository root.

**Negative.** One more tool to install (`mise install` brings it). The output of parallel `deps` in `task packages` is interleaved. The `make X` habit lasts until it changes.

**Risks.** Variable resolution was checked only on go-task 3.53 and 3.54 (section 1), and the Taskfile relies on it (override by argument, `NFPM_CMD`, `run: once`). The pin in `mise.toml` keeps the version fixed; raising the version should repeat the check from section 3 (byte-identical packages and `--dry` against the expected commands).

## 5. Alternatives considered

- **Keep make.** It works, but it is not pinned, has no target descriptions, and make syntax is only a nuisance here, because make's per-file dependency model is not used.
- **mise tasks (`[tasks]` in `mise.toml`).** mise is already required, so it would be one tool fewer. Rejected: the operator asked for go-task, and `Taskfile.yml` is separate, standard and readable even without mise.
- **just.** A similar command runner without make syntax; the operator chose go-task.
- **Mage or shell scripts.** Mage needs more Go code for the same thing; scripts lose `--list`, dependencies and `run: once`.

## 6. Out of scope

- CI configuration: the repository has none; when it comes (ADR-0017 M12.3), it calls tasks, not commands directly.
- Per-file caching (`sources`/`generates`), D5.
- Raising the Go version.

## 7. Implementation (11 October 2026)

- `Taskfile.yml` instead of `Makefile`; the comments from the `Makefile` were carried over next to the tasks and variables.
- `mise.toml`: `task = "3.54.0"`; the comments mention `task vuln` and `task licenses`.
- Code: guidance messages and comments that named `make <target>` now name `task <target>` (`cmd/smith-imagebuild`, `cmd/smith`, `internal/doctor`, `internal/images`, `internal/packaging`, `internal/paths`, `internal/setup`, `tests/integration`); `internal/packaging/render.go` writes the new recipe header, and `packaging/nfpm/*.yaml` were regenerated with `task nfpm-recipes`. A comment in `images/headless/Dockerfile` attributed to the `Makefile` a job the image pipeline does (`smith-imagebuild headless`); corrected.
- `internal/packaging/packaging_test.go`: `TestListsMatchTaskfile` (D6).
- Documents per D7; ADR-0017 gets an addendum and updated rules for new code.

## 8. Addendum, 21 November 2026 (`docs/RELEASE_NOTES.md` removed)

D7 lists `docs/RELEASE_NOTES.md` among the documents that keep `make` because they record what happened. The file was removed on 21 November 2026: `CHANGELOG.md` is the single record of what changed, and the release notes of a tag are that tag's section of it. The block of `make` checks before a release went with the file; the same checks are listed as tasks in `docs/runbooks/dev-quickstart.md`, section 11. The other documents of that list stay as D7 says.

## 9. Addendum, 23 November 2026 (CI exists, tasks added since)

Section 6 says the repository has no CI configuration and that CI, when it comes, calls tasks. `.github/workflows/ci.yml` exists now. It calls `task lint`, `task secrets`, `task test` and `task vuln`, and runs `go build ./...`, `go mod tidy -diff` and the `CLAUDE.md`/`AGENTS.md` mirror check as plain commands, the same way the git hooks do (ADR-0036 D2, ADR-0039 D2). The Taskfile has three tasks more than the list in D1: `hooks` (ADR-0036), `image-vm` (ADR-0037) and `secrets` (ADR-0039).
