# Smith — project instructions

> **Mirrored file.** `CLAUDE.md` and `AGENTS.md` in the repository root must hold
> the same content. See [Rule 1](#rule-1-claudemd-and-agentsmd-must-stay-mirrored).

Smith runs persistent coding-agent sessions on a workstation. The operator-facing
entry point is the `smith` CLI in `cmd/smith`; the daemon is `smithd`.

## Rule 1: `CLAUDE.md` and `AGENTS.md` must stay mirrored

The repository root holds two instruction files, `CLAUDE.md` and `AGENTS.md`, so
that different agent harnesses read the same project rules. **They must always
have identical content.**

- Any edit to one of them must be applied to the other **in the same commit**.
- Never let the two drift, and never add a rule to only one of them.
- When you finish editing either file, verify the mirror:

  ```bash
  diff CLAUDE.md AGENTS.md && echo "mirrored"
  ```

  A non-empty diff is a defect to fix before committing.

## Rule 2: CLI changes must update the cheatsheet

[`docs/CLI_CHEATSHEET.md`](docs/CLI_CHEATSHEET.md) documents the complete `smith`
command surface — every command node, its positional arguments, and its flags.

**Whenever the `smith` CLI surface changes, update that cheatsheet in the same
commit as the code change.** The surface changes when you:

- add or remove a command or subcommand;
- rename a command, a subcommand, or a positional argument;
- add, remove, or rename a flag;
- change a flag's default value, or its accepted values;
- change a command's `Short`/`Long` description in a way that changes what the
  command means.

Do not write the cheatsheet from memory. Regenerate the command tree from the
built binary and update the document from that output:

```bash
go build -o /tmp/smith-cheatsheet-build ./cmd/smith
/tmp/smith-cheatsheet-build --help
/tmp/smith-cheatsheet-build <group> --help
/tmp/smith-cheatsheet-build <group> <sub> --help
```

Also refresh the command-node count and the verified-at commit in the
cheatsheet's header when the surface changes.

## Rule 3: everything in git is written in English

Everything that goes into this repository or its git history is written in
English, whatever language the conversation with the operator is in:

- documentation of every kind: plans, decisions and ADRs, specs, runbooks,
  observations, tickets, READMEs, the changelog and release notes;
- source code: comments, docstrings, identifiers, user-facing strings, test
  names and test data text, and text that code generates into a committed
  file (for example `docs/observations/acceptance.md`);
- file and directory names;
- commit messages, branch names, tags, and pull request titles, bodies and
  review comments.

When a document records something the operator said in another language,
record it translated into English. Personal and product names stay as they
are. Text in another language that you find in the repository is a defect:
translate it in the change that touches it, or open a ticket for it.

## Rule 4: every change reaches `main` through a pull request

Several agents and people work in this repository at the same time, each in
its own worktree. `main` therefore changes in one place only: a pull request
merged on GitHub. Local merges into `main` collided with pull requests merged
meanwhile (23 November 2026), and this rule is the answer.

- Every change, a documentation change too, is made on its own branch in a
  worktree under `.worktrees/`, pushed, and opened as a pull request against
  `main`. One pull request holds one topic.
- Never commit on `main`, never merge a branch into `main` locally, and never
  push `main`. This holds for every agent and for the operator's own sessions.
- The local `main` only follows the remote one: `git fetch origin` and
  `git merge --ff-only origin/main`. A local `main` with commits that
  `origin/main` lacks is a defect: move them to a branch, open a pull request
  for it, and bring `main` back to `origin/main`.
- A branch takes the current `origin/main` before its pull request is opened
  and again when the pull request reports a conflict. The conflict is resolved
  on the branch, never on `main`.
- A pull request is merged on GitHub with a merge commit, once CI is green,
  by the operator or on the operator's word. An agent does not merge its own
  pull request without that word.
- When the work is merged, remove its worktree and fast-forward the local
  `main`.

## Git hooks

`lefthook.yml` defines the git hooks (ADR-0036); `task hooks` installs them
once per clone, and worktrees share them. Before a commit they run `go build`,
`task lint`, `go mod tidy -diff` and the `CLAUDE.md`/`AGENTS.md` mirror check;
before a push `task test` and `task vuln`. A failing hook is a finding to fix
before the commit, not a reason for `--no-verify` or `LEFTHOOK=0`.

## Documentation conventions

- Plans, decisions and ADRs live under `docs/plans-and-decisions/` and are kept
  up to date as decisions change.
- Runbooks live under `docs/runbooks/`, specs under `docs/specs/`, recorded
  evidence under `docs/observations/`.
- Work that is not started yet is a GitHub issue of the repository, not a file
  in it. `docs/tickets/README.md` is the closed index of the earlier handover
  tickets (T-0001 to T-0034), kept because code and documents refer to those
  numbers; no new ticket is added there.
- All documentation, comments and git metadata are written in English
  ([Rule 3](#rule-3-everything-in-git-is-written-in-english)).
- Structured diagrams in markdown use mermaid fenced blocks, not ASCII art.
