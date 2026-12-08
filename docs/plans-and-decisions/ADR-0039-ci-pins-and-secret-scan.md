# ADR-0039: CI pinned and hardened: tool versions from `mise.toml`, actions by commit SHA, Dependabot, a gitleaks scan, the same commands as the git hooks

Status: PROPOSED (21 November 2026); implemented, checked locally (section 3) and passing on GitHub since 21 November 2026, awaiting the operator's review; D5 amended on 27 November 2026 (CI scans the history of the checked-out commit, see Amendments) | Date: 21 November 2026 | Related: GitHub issue #23, ADR-0036 (git hooks, `lefthook.yml`), ADR-0023 (go-task, `Taskfile.yml`), ADR-0017 D8 (packages in CI, not started), `.github/workflows/ci.yml`, `.github/dependabot.yml`, `.gitleaks.toml`, `mise.toml`

## 1. Context

Smith pins every component of the sandbox image by SHA-256 (`images/versions.lock.yaml`), but its own CI did not hold itself to that rule (issue #23).

Facts (checked on 21 November 2026):

- `.github/workflows/ci.yml` referred to its three actions by tag (`actions/checkout@v4`, `actions/setup-go@v5`, `golangci/golangci-lint-action@v8`). A tag can be moved to other code; a commit SHA cannot.
- The workflow repeated versions that `mise.toml` already pins: Go 1.27.4, golangci-lint 2.14.0, govulncheck 1.8.0. A version raised in one file and not the other makes CI and the hooks check with different tools.
- The workflow ran its own commands (`go test ...`, `go run ...govulncheck@v1.8.0`), not the tasks the hooks call, and it did not run two of the hook checks at all: `go mod tidy -diff` and the `CLAUDE.md`/`AGENTS.md` mirror (ADR-0036 D2 noted that). `LEFTHOOK=0` or `--no-verify` therefore let those two through for good.
- `task lint` falls back to `go vet` and `task vuln` to `govulncheck@latest` when neither the tool nor mise is on PATH. A GitHub runner also ships its own Go.
- There was no update tool and no secret scan.
- `actions/checkout`: the latest release of major 4 is v4.4.0 (20 July 2026), commit `11d5960a326750d5838078e36cf38b85af677262`. Majors 5, 6 and 7 exist (v7.0.1 the same day).
- `jdx/mise-action`: the latest release is v5.2.10 (18 November 2026), commit `90f833d396d0cc3674b631d2d225e306476c303a`. Its `action.yml` at that commit defines `version` (the mise version), `sha256` (the checksum of the mise binary), `install_args` (arguments of `mise install`), and a cache of the installed tools that is on by default and keyed on the config files and `install_args`. Its code keeps the token it is given to itself unless `persist_github_token` is set.
- mise 2026.11.10 is the version on the development host. The binary in its `linux-x64` release archive has the SHA-256 `b603a4f48563fc379a794d9ea2cf9f709ed276c9141068604cb0c59fa3e674a9`, the same value as the `mise-v2026.11.10-linux-x64` line of the release's `SHASUMS256.txt`.
- gitleaks: the latest release is 8.30.1, in the mise registry as `aqua:gitleaks/gitleaks`. `gitleaks git` reads `git log -p -U0 --full-history --all --diff-filter=tuxdb`; plain `git log -p` prints nothing for a merge commit, so what a merge itself adds is not read. The repository has 53 merge commits, 13 of them with content of their own.
- Dependabot (docs.github.com, options reference and supported ecosystems): `github-actions` and `gomod` are among the ecosystems, and there is none for mise. For `github-actions`, `directory: /` means `.github/workflows`. An action referred to as `owner/repo@<commit>` is updated, and the version comment on the same line with it. Version updates wait three days after a release by default (`cooldown`), and at most five update pull requests are open at a time.

## 2. Decision

### D1. One source for tool versions: `mise.toml`, installed in CI by `jdx/mise-action`

CI installs Go, task, golangci-lint, govulncheck and gitleaks with the official `jdx/mise-action`, from the same `mise.toml` the developers and the hooks use. `install_args` limits the install to those five; nfpm, go-licenses and lefthook are not needed there. `ci.yml` holds no Go, golangci-lint or govulncheck version any more. The one version it does hold is mise itself: `version: 2026.11.10` with `sha256` of the binary, so the installer is pinned like everything else.

A `tools` step follows the install. For each of the five it compares `command -v` with `mise which` and fails on a difference or on a tool mise has not installed. With that, `task lint` and `task vuln` cannot reach their fallbacks in CI and the runner's own Go cannot stand in for the pinned one.

### D2. CI runs the commands of the hooks

| Step | Command | Hook (ADR-0036 D2) |
| --- | --- | --- |
| `mirror` | `diff CLAUDE.md AGENTS.md` | `pre-commit` |
| `mod-tidy` | `go mod tidy -diff` | `pre-commit` |
| `build` | `go build ./...` | `pre-commit` |
| `client-darwin` | `task client-darwin` | none (added 23 November 2026, see below) |
| `lint` | `task lint` | `pre-commit` |
| `secrets` | `task secrets` | none (D5) |
| `test` | `task test` | `pre-push` |
| `vuln` | `task vuln` | `pre-push` |

The steps run in that order, the quick ones first, and stop at the first failure. CI is then a full backstop: whatever a skipped hook let through fails there.

`client-darwin` (23 November 2026, GitHub issue #40) cross-compiles `cmd/smith` for `darwin/arm64` and `darwin/amd64` and runs `go vet` with the same target. The `smith` client shares packages with the daemon, and a Linux-only call in one of them breaks the macOS client without any Linux check noticing; that is how the build stood broken from 29 October 2026 (ADR-0033 section 2). The step builds only, it runs and publishes nothing. It has no hook: a commit would pay two more compilations for a failure that is rare and that CI names clearly.

### D3. Every action by full commit SHA

Each `uses:` line names a 40-character commit SHA and carries the release in a trailing comment. Which release that is stands in `ci.yml` alone, and Dependabot raises it (D4). A pull request that moves an action to a newer major is merged after its release notes have been read against this workflow. `actions/setup-go` and `golangci/golangci-lint-action` are gone (D1).

### D4. Dependabot for the actions and the Go modules

`.github/dependabot.yml` has two entries, `github-actions` and `gomod`, both weekly, with no other options. Dependabot raises the SHA and the version comment of an action together. It cannot read `mise.toml`, and it does not touch the `version` and `sha256` inputs of mise-action: those pins are raised by hand.

### D5. Secret scan: gitleaks from `mise.toml`, as `task secrets`

gitleaks is a pinned tool in `mise.toml`, not a third-party action. `task secrets` runs `gitleaks git --redact --no-banner --verbose` over every commit reachable from any ref of the clone, with gitleaks' own log options plus `--remerge-diff`, which makes git print what a merge commit changed on top of the automatic merge. The task has no fallback to an unpinned gitleaks. CI checks out the whole history (`fetch-depth: 0`) and runs the task.

`.gitleaks.toml` extends the built-in rules and holds the allowlist. The first scan gave nine findings, none a credential: two OpenPGP key fingerprints and one SHA-256 digest that stand next to the words "key" or "credential", and six made-up values in tests (four in the table of the redaction test, one in the error redaction test, one SSH public key blob). Each allowlist entry is bound to its rules, its file and the exact text (`condition = "AND"`), and says in a comment why the value is not a secret. A new finding is treated as a credential until someone has looked at it.

gitleaks is not added to the git hooks here (section 5).

### D6. Read-only, no secrets, the same on forks

The workflow keeps `permissions: contents: read` and uses no repository secret, so a pull request from a fork runs exactly the same steps. The only credential is the automatic `github.token`: checkout does not leave it in `.git/config` (`persist-credentials: false`), and mise-action uses it for GitHub's API rate limit during the install and does not pass it on.

## 3. Evidence

From the worktree of this change, 21 November 2026, development host:

- `gh api repos/actions/checkout/git/ref/tags/v4.4.0` and `gh api repos/jdx/mise-action/git/ref/tags/v5.2.10` both return an object of type `commit` (lightweight tags) with the SHAs above; `repos/<repo>/commits/<tag>` returns the same.
- The action's bundle (`dist/index.js` at the pinned commit) run outside GitHub with the three inputs of `ci.yml`, an empty home directory and the cache off: it downloads mise 2026.11.10, accepts the checksum, runs `mise install go task golangci-lint go:golang.org/x/vuln/cmd/govulncheck gitleaks` (five tools in 9 s), and exports the five tool directories ahead of the shims; no token among the exported variables. The `tools` step passes on that PATH, fails with another `go` first on PATH and fails with gitleaks not installed.
- `actionlint` 1.7.12 with shellcheck 0.11.0: no errors.
- `mise install` of the five tools, `diff CLAUDE.md AGENTS.md`, `go mod tidy -diff`, `go build ./...`, `task lint` (0 issues), `task vuln` and `task secrets` pass; `task test` passes (76 packages, 122 s).
- gitleaks: 9 findings in 342 commits before the allowlist, 0 after it; with `--remerge-diff` it reads 355 commits (the 13 merges with content of their own added), 0 findings, under one second. A clean export of the tree scanned with `gitleaks dir`: the same 9 before, 0 after.
- In a scratch clone with this change committed: `task secrets` exits 0. With a random string in the shape of a GitHub token committed in a new file: gitleaks exits 1 and `task secrets` 201, the finding printed as `REDACTED`; the same after a later commit removes the file. A second value in the allowlisted redaction test and a digest after `smith-git-credential:` in another file are both reported. A token-shaped value added only in a merge commit is missed by gitleaks' default options and reported with `--remerge-diff`.

## 4. Consequences

**Positive.** A tool version is raised in one place and CI, the hooks and the developer run the same binary. An action cannot change under an unchanged workflow. A skipped hook no longer skips `go mod tidy` and the mirror check. A committed credential fails the workflow, on any ref and in a merge commit too.

**Negative.** The mise version and its checksum, and the tools in `mise.toml`, have no update tool; they are raised by hand. `actions/setup-go` cached the Go module and build caches; mise-action caches only the installed tools, so every run downloads the modules and compiles from nothing. The whole history is fetched on every run (a pack of 1.8 MiB today). A value that looks like a secret, such as a new test input or a digest next to the word "key", needs an allowlist entry before CI passes.

**Risks.** The first run on GitHub is the first time the pinned action runs with the cache and on the runner image; a difference in how it orders PATH would fail the `tools` step, loudly. Dependabot pull requests for Go modules may come several at a time (limit five open). The scan reads every ref the clone holds: on a developer's clone that includes other local branches and the stash, so a finding there can come from work that is not the current branch.

## 5. Alternatives considered

- **Keep `actions/setup-go` with `go-version-file: go.mod` and the lint action with a literal version.** Go would come from `go.mod`, but golangci-lint and govulncheck would still be written twice, and two more third-party actions would stay to pin and update.
- **Renovate instead of Dependabot.** It can read `mise.toml`, which Dependabot cannot. It is a second service to install and configure; Dependabot is part of GitHub and covers the two kinds of pins the issue names.
- **`gitleaks/gitleaks-action`.** One more third-party action to pin, with its own gitleaks version; for a repository of an organization account its README asks for a license key as a repository secret, which a pull request from a fork would not get (D6). The binary from `mise.toml` is the same one a developer runs with `task secrets`.
- **The mise setting `MISE_ENABLE_TOOLS` instead of `install_args`.** It restricts every later mise call as well, but the action's cache key does not include it; `install_args` is hashed into the key and no step calls `mise run`.
- **No `sha256` for mise.** The action then verifies the download against mise's signed checksums. The explicit checksum is the stricter pin and matches how the image lock treats downloads; its cost is a second value to raise with the version.
- **gitleaks in the hooks.** A scan of the whole history takes under a second today and would fit `pre-commit`, but a hook should scan what is being committed or pushed, not every ref; that is a change to `lefthook.yml` and ADR-0036 of its own.

## 6. Open after this change

- A cache for the Go modules and build cache, if the run time asks for it.

## Amendments

### 27 November 2026: CI scans the history of the checked-out commit (D5)

`task secrets` reads every commit reachable from any ref of the clone, and CI ran it on a full clone, which holds every branch of the remote. The allowlist, however, is the `.gitleaks.toml` of the checked-out tree. A branch with new test fixtures and their allowlist entries (the desktop application, ADR-0041) therefore failed the `secrets` step of every other open pull request: 8 findings, all in commits reachable only from that branch, judged by an allowlist that does not have its entries. The same would fail the `checks` job of a release tag (ADR-0042 D4).

Changed: `task secrets` takes `SECRETS_REVS` (default `--all`, the scan of every ref, as before), and CI runs `task secrets SECRETS_REVS=HEAD`. `HEAD` in CI is the merge of the pull request into `main`, a commit of `main`, or a tagged commit, so the scan covers the whole history of `main` plus the commits of the pull request at hand, with the allowlist that belongs to them.

What it gives up: a credential pushed to a branch that has no pull request is not found by CI until a pull request is opened for it. It was found before only as a side effect, by the run of some other pull request. The scan of every ref stays available locally as `task secrets`.

Checked on the reference host on a clone that has the branch of the desktop application: `task secrets SECRETS_REVS=HEAD` on `main` reports no leaks (400 commits), `task secrets` reports the 8 findings.
