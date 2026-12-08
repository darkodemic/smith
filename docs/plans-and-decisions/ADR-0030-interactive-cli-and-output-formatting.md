# ADR-0030: Interactive CLI and output formatting (choosing instead of remembering flags, tables with lines, less text)

Status: ADOPTED (23 October 2026, the operator answered all five questions from section 8: an own package on top of `x/term`, tables with a full frame, `smith` without arguments as a menu and then the TUI, repeatable `PROFILE`, relative times with absolute ones under `-v`); implemented the same day in four steps (section 9, with deviations from D2 and D3 that are recorded there) and verified the same day on the host with smithd: the operator ran the new client from `bin/smith` with the installed daemon v0.1.0-113, "it looks to me like everything works" | Last change: 23 October 2026 | Date: 23 October 2026 | Related: ADR-0020 (CLI output look; this decision extends it, does not change it), ADR-0018 (project context, `smith init`, `smith up`, section 5 "UX from zero to daily work"), ADR-0026 D1 and D2 (credential forms and choice of the host login, which need a choice from a list), ADR-0017 (the `smith` package without system dependencies), ADR-0031 (Smith TUI, separate proposal), ticket T-0014 (TAB completion of sandbox names), `internal/cliout/ui` (renderer), `cmd/smith/setup.go` (`terminalPrompter`), `cmd/smith/context.go` (`ask`, `confirm`, `sandboxRef`, `interactiveTerminal`), `docs/CLI_CHEATSHEET.md` (Rule 2)

## 1. Context

On 23 October 2026 the operator asked for a review of the CLI UX, in two areas:

- Interactivity: "when there are several options, e.g. the subscription type or the account type in auth, it offers you to select what you want instead of having to remember every option"; "if you enter accounts for a project it reads out all the ones you have and you just check what you want"; "the commands are quite long and hard to remember them all". Condition: "I'm okay with them staying as they are now, but next to that we also have these parts of interactive UX"; "if someone knows exactly what they want, push the params directly".
- Output: "a couple of things are really verbose ... better to format or hide things that don't matter to the user"; "tables and lists could be made nicer with real rows for easier visualization".

ADR-0020 settled the output structure on 10 October (steps with symbols, colors, a live line, questions on stderr, `-v`/`-q`). This decision builds on it: the same renderer, the same palette, the same streams. Nothing from ADR-0020 changes, with one exception: D7 replaces the row "Result after a change" of ADR-0020 section 8 (noted there in section 10).

### State of the code (23 October 2026, the tree of the code review of 22 October; extended the same day against `main` after the ADR-0026 merge)

Surface:

- The cheatsheet counts 116 command nodes (header as of ADR-0026). `smith --help` lists 47 commands in one alphabetical list, without groups (`access`, `agent`, `attach`, ... `usage`, `version`).
- `auth add` has 22 flags after the ADR-0026 merge (17 before it; ADR-0026 added `--credential`, `--from-host`, `--email`, `--sso` and rotation), of which 11 apply only to `--type git-forge`; `install` 21 flags (56 lines of help); `up` 15 of its own plus the shared SSH flags (40 lines).

Questions today:

- Two mechanisms: `terminalPrompter` in `setup.go` (`Confirm`, `Select`, `Input`) and `app.ask`/`app.confirm`/`readSecret` in `context.go` and `auth.go`. All write through the UI on stderr, as ADR-0020 requires, and read through one shared `bufio.Reader` (`a.prompter`).
- `Select` prints a numbered list and waits for a number; no command calls it (`grep '\.Select(' cmd/smith` is empty). There is no choice with arrows, no multiple choice at once (checkbox).
- Values the operator must know by heart: `auth add --type claude-subscription|anthropic-gateway|git-forge` and, since ADR-0026 (adopted on 22 October, steps 1 to 5 on `main`), `--credential login|setup-token`; `--from-host` with several logins on the machine prints a numbered list through `Detail` and asks for a number (`chooseHostLogin` in `auth_login.go`), one more ad hoc choice. `project auth allow PROJECT PROFILE` asks for the profile alias; `smith init` offers profiles one by one with `[Y/n]` (`runInit`, step 3). `project set --agent|--egress|--unset`, `agent switch --auth-profile`, `auth default set AGENT --profile`, `setup bind SANDBOX NAME`, `setup default NAME` also require the value to be known.
- A command without a sandbox name in a project with several sandboxes fails: `project X has 3 sandboxes: X-1, X-2, X-3` with an instruction to name one (`sandboxRef`). On a terminal that is a question that could have been asked.

Work without a terminal, three conventions:

- `--yes` accepts the proposals or skips the confirmation (`init`, `prune`, `--all` commands, `setup push`, `setup remove`).
- `--non-interactive` takes the answers from flags (`install`, `uninstall`), with `yes|no` string flags for single answers (`--register-key`, `--shell-completion`, `--purge-data`).
- `--secret-stdin` for secrets.
- The interactivity condition is `interactiveTerminal()`: stdin and stdout are terminals. The UI's live line also needs a stderr terminal.

Tables and lists:

- `ui.Table` aligns columns with two spaces and dims the header; it has no lines and does not know the terminal width. `smith list` has 8 columns (`N NAME RUNTIME AGENT AUTH ACCESS BACKEND LAST_ACTIVITY`), `auth list` 8, `setup list` 9: on a 100-column terminal a row wraps and the table falls apart.
- `ui.KeyValues` writes `key:  value` without groups; `inspect` gives all pairs (ID, run ID, runtime ID, ...) in one block.
- Times are absolute (`LAST_ACTIVITY` as a timestamp).

Verbose:

- ADR-0020 §8 deliberately kept the full profile view after `auth add`, `import`, `rename`, `enable` and `disable` (`renderMutation` calls `renderProfile`, nine or more pairs), and the full view after project changes. The concise output (ADR-0020 D5) applies only to the sandbox lifecycle.
- Shell completion completes only commands and flags; no command has `ValidArgsFunction` or `RegisterFlagCompletionFunc` (ticket T-0014).

Dependencies and libraries:

- `go.mod`: cobra 1.10.2, `golang.org/x/term`, `mattn/go-isatty` indirectly; no library for prompts or a TUI; the graph has 107 modules. ADR-0020 D2 solved colors without a new dependency. The client binary `smith` is 29.6 MB (a build from before the ADR-0026 merge on the development machine, without `-ldflags`).
- Candidates, Go module proxy, checked on 23 October 2026:

| Library | Latest release | Note |
| --- | --- | --- |
| `charm.land/huh/v2` | v2.0.3, 10 March 2026 | forms: select, multiselect, input, confirm; pulls in Bubble Tea and Lip Gloss; 38 modules in the graph of an empty project |
| `charm.land/bubbletea/v2` + `bubbles/v2` + `lipgloss/v2` | v2.1.0 (8 October 2026), v2.2.1, v2.0.6 | TUI framework; 28 modules together; subject of ADR-0031 |
| `github.com/rivo/tview` + `gdamore/tcell/v2` | v0.42.0 (27 August 2025), v2.13.10 (6 May 2026) | TUI widgets; 18 modules; subject of ADR-0031 |
| `github.com/AlecAivazis/survey/v2` | v2.3.7, 8 December 2022 | repository archived on 19 April 2024 (README points to Bubble Tea) |
| `github.com/manifoldco/promptui` | v0.9.0, 30 October 2021 | no release since then |

## 2. Decision

### D1. Flags stay; a question replaces missing input

Every command keeps today's positional arguments and flags, with the same names and meaning. A question is asked only when required input was not given and the call is interactive. Whoever knows what they want gives everything and is asked nothing.

```mermaid
flowchart TD
    A["command without required input"] --> B{"interactive?<br/>stdin, stdout and stderr a terminal,<br/>no --json, no --non-interactive"}
    B -->|"yes"| C["question through the UI on stderr:<br/>choice, multiple choice, input, confirmation"]
    C --> D["action"]
    D --> E["line 'same as: smith ...' with the equivalent flags (-v does not need it, -q turns it off)"]
    B -->|"no"| F["today's invalid_input error with a remediation<br/>that names the flag or argument"]
```

- After the answer the command prints a dimmed line `same as: smith auth add work --type claude-subscription`, so the operator learns the flags from the questions. The line goes through `Detail`, shows without `-v` too, and `-q` turns it off like the other details.
- The answers go into the same code path as the flags: a question only fills the value a flag would give, so validation, daemon calls and the `--json` result shape stay single.
- Questions that exist today stay where they are; they move to the same package (D2), so they look the same.

### D2. One package for questions, an own implementation on top of `golang.org/x/term`

A new package `internal/cliout/prompt` replaces `terminalPrompter` and `ask`/`confirm`, with five elements:

| Element | Terminal (raw mode) | Without raw mode (`TERM=dumb`, `MakeRaw` fails) |
| --- | --- | --- |
| `Confirm` | `? Question [Y/n]`, as today | the same |
| `Input` | `? Question [default]`, as today | the same |
| `Secret` | without echo, like `readSecret` today | the same |
| `Select` | list with a `▸` cursor, arrows or Ctrl-N/Ctrl-P, typing filters, Enter chooses, Esc or Ctrl-C cancels; every option has a name and a short description in a dimmed color | numbered list and entering a number, like today's `Select` |
| `MultiSelect` | the same list with `[x]`/`[ ]`, space toggles, Ctrl-A toggles all, Enter confirms; options that cannot be chosen are dimmed with a reason | numbered list and numbers separated by spaces or commas, `all`, `none` |

Change during implementation (23 October): `j`/`k` and `a` do not exist as keys, because typing filters the list and every letter would be ambiguous; Ctrl-N/Ctrl-P and Ctrl-A are used instead, arrows and space stay.

Rules:

- Everything goes through the UI on stderr, so the ADR-0020 live line still disappears before a question and comes back after it (`Question`/`Answered`). The result on stdout stays clean.
- Raw mode is turned on only for the duration of `Select` and `MultiSelect`; it is restored through `defer` and on SIGINT, SIGTERM and SIGHUP, so the terminal never stays broken.
- Cancelling (Esc, Ctrl-C) ends the command without a change, with the step `· cancelled` and an error exit code, the same as an unanswered question does today.
- Every option label goes through `redact.Line` (sandbox names, aliases and account labels are the operator's, but the rule from `cliout` applies to everything). Secrets are never part of a label.
- Colors and symbols per ADR-0020 D2: the `▸` cursor and `[x]` have an ASCII replacement (`>`, `[*]`) when the locale is not UTF-8; `NO_COLOR` leaves bold for the chosen item.
- A list longer than the terminal height scrolls with the cursor; filtering by typing narrows the list.

Why an own implementation and not `huh`:

- ADR-0020 already chose SGR constants and `x/term` over a library, so that output has one source of style. `huh` brings its own themes and its own form model; to look like the rest of the output it needs an adapter, and style would have two sources.
- `huh/v2` pulls in 38 modules, including Bubble Tea and Lip Gloss, into the `smith` package that ADR-0017 keeps without dependencies and that is also installed on a laptop. If ADR-0031 adopts Bubble Tea, that is a decision for the TUI, not for one question in `auth add`.
- The set needed is small: raw mode, arrow parsing, Enter, space, Esc and letters, drawing a list with a cursor, and a filter. The estimate is 500 to 700 lines with tests, and the numbered fallback already exists.
- The risk is differences between terminals (arrow escape sequences, resizing, bracketed paste). It is reduced by a minimal key set, an automatic fallback to the numbered list when raw mode fails, and a trial on the reference host over SSH and locally (section 4).

If Bubble Tea still ends up in the binary through ADR-0031, this decision does not change: one-off questions in commands stay on the small package, and the TUI has its own widgets. On 23 October the operator confirmed the own package (section 8, question 1).

### D3. Where questions are asked (catalog)

| Command | Today | After (only when the input was not given and the call is interactive) |
| --- | --- | --- |
| `auth add [ALIAS]` | `--type` defaults to `claude-subscription`; the other types and `--credential` are typed; `--from-host` with several logins asks for a number | A guided flow when no flag says the type: `Select` of the type with a description of each, then for `claude-subscription` `Select` of the credential form (`login`, `from this host`, `setup-token`, ADR-0026 D1 and D2), for `git-forge` `Select` of the forge (`github`, `gitlab`, another host). A typed `--type` keeps the documented defaults (login, github.com) and asks nothing more. With `--from-host` and several logins, `Select` among the logins on the machine instead of the numbered list. For `anthropic-gateway` `Input` for the base URL and models whenever they are missing. Without `ALIAS` `Input`. The git identity is asked as today. Not implemented: `Input` of the expiry and `MultiSelect` of repositories for git-forge (the expiry has a default value, repositories are given by flag). |
| `project auth allow [PROJECT] [PROFILE...]` | `PROJECT PROFILE`, both required | in a bound folder the project from the context; without a profile `MultiSelect` of enabled profiles that are not granted yet, with type, host and the note "becomes the default for claude"; disabled profiles shown with a reason. `PROFILE` becomes repeatable (one or more), which is the only surface change here (Rule 2; operator decision, section 8, question 4). |
| `project auth revoke [PROJECT] [PROFILE...]` | the same | `MultiSelect` of granted profiles |
| `smith init` | grants one by one `[Y/n]`; default agent `Input` | one `MultiSelect` of all offered profiles, proposals checked in advance; the agent through `Select` among the daemon's adapters, proposal as today. `--yes` still accepts everything without questions. |
| commands with `[NAME\|N]` (`attach`, `stop`, `start`, `resume`, `pause`, `unpause`, `inspect`, `logs`, `code`, `fetch`, `agent stop`, `agent resume`) | error `project X has N sandboxes` | `Select` among the project's sandboxes: number, name, runtime state, agent, last activity; `start` offers stopped ones first, `stop` running ones first. Outside a project the error stays as today. |
| `destroy` with `NAME\|N` | argument required, never guessed (ADR-0018 D6) | `Select` when the argument was not given on a terminal in a project context; the confirmation by typing the name for `destroy --purge` stays untouched. `put` and `get` keep the required argument: the first positional argument is both the sandbox and the start of the path list, so a choice would be ambiguous. |
| `agent switch NAME` | `--auth-profile ALIAS` or `--default` | `Select` among the project's granted profiles, the default marked |
| `auth default set AGENT` | `--profile ALIAS` | `Select` among that agent's profiles |
| `setup bind SANDBOX`, `setup default` | `NAME` required | `Select` among the setups, with `none` |
| `project set NAME` | at least one flag | `Select` of the field, then `Select` of the value (`agent`, `egress`) or `Input` (`model`, `setup`, `memory-max`) |
| `install`, `uninstall` | own `Confirm`/`Input` through `terminalPrompter` | the same questions, the same package; `--non-interactive` gets the meaning from D4 |
| `prune`, `--all` commands, `setup push`, `setup remove`, `localrepo` secrets | `Confirm` | no change |

### D4. One rule for work without a terminal: a global `--non-interactive`

- `--non-interactive` becomes a global flag (today local on `install` and `uninstall`, with the same name and meaning, so nothing breaks there): no question is asked; missing input is an `invalid_input` error that names the flag or argument.
- The same applies automatically when stdin, stdout or stderr is not a terminal, or `--json` is given. So scripts and cron get no questions even when they forget the flag.
- `--yes` stays where it exists, with today's meaning: accept the proposals, skip the confirmation. `--non-interactive` confirms nothing by itself; `prune --apply --non-interactive` without `--yes` still refuses.
- The `yes|no` string flags (`--register-key`, `--shell-completion`, `--purge-data`) and `--secret-stdin` stay; they are answers, not a mode.
- No environment variable: the flag and terminal detection cover all cases, and the surface stays smaller.

### D5. Shorter path to a command: groups in help, value completion, `smith` without arguments

1. `smith --help` gets groups (`cobra.Group`), instead of 46 commands in one list: daily (`up`, `attach`, `list`, `fetch`, `stop`, `start`, `resume`, `code`, `ssh`), sandboxes (`create`, `destroy`, `prune`, `pause`, `unpause`, `upgrade`, `inspect`, `logs`, `stats`, `put`, `get`, `export`, `import`), projects and accounts (`init`, `project`, `auth`, `usage`, `setup`, `agent`), host and image (`install`, `uninstall`, `doctor`, `image`, `lock`, `config`, `gc`, `reconcile`, `info`), access and remote machines (`access`, `remote`, `herdr`, `ssh-config`, `forward`), other (`operation`, `report`, `version`, `completion`). The help of a command with many flags (`auth add`) gets a `Long` with a section per type, so the git-forge flags do not get in the way of reading the rest.
2. Value completion in the shell: sandbox names and numbers (T-0014), profile aliases, names of projects, setups, remote machines and devices, and closed sets (`--type`, `--credential`, `--agent`, `--egress`, `--unset`, `--on-mismatch`). One short timeout and an empty result without an error when the daemon is not reachable, per the rules from T-0014.
3. `smith` without arguments on a terminal: a short context header (project, number of sandboxes, how many are running) and a `Select` of the most common actions for that context (`attach`, `up`, `list`, `fetch`, `stop`, `help`), instead of the cobra help wall. Outside a terminal help stays, as today. When ADR-0031 lands, `smith` without arguments opens the TUI, and the menu stays for a terminal on which the TUI cannot work (`TERM=dumb`, no alternate screen). Operator decision of 23 October (section 8, question 3).
4. No new command aliases (`ls`, `rm`): completion and questions solve remembering, and every alias duplicates the surface and the cheatsheet.

### D6. Tables and lists: lines and width

- On a terminal `ui.Table` draws a full frame: an outer frame, a line under the header and vertical column separators (box-drawing `┌ ┬ ┐ ├ ┼ ┤ └ ┴ ┘ │ ─`, ASCII `+ - |` when the locale is not UTF-8), with no lines between rows. The frame is dimmed and the cells carry the state color, so the frame guides the eye and the data gets read. The operator chose the full frame because it is easier for him to read (section 8, question 2); a style chosen by the user (a key in the client config or a flag) is an addition after v1, not part of this decision.
- The table knows the terminal width: every column has a priority, and when a row does not fit, low-priority columns drop first (`smith list`: `BACKEND`, then `ACCESS`), then long cells are shortened with `…` (ASCII `...`). `-v` brings back all columns, `--json` always carries everything.
- Times on a terminal are relative (`2 min ago`, `yesterday`), `-v` gives absolute ones (operator decision, section 8, question 5); headers without an underscore (`LAST ACTIVITY`).
- States in color per ADR-0020 (green running, dimmed stopped, red failure, yellow warning); the name in cyan as today.
- `KeyValues` gets sections with a title, so `inspect` and `show` group the pairs (D7).
- Lists (repositories in `init`, offers, `Next`) align the description next to the value like the `Next` block today.
- Outside a terminal the table is byte for byte as today (two spaces, no lines, all columns, absolute times), so `smith list | grep` and logs work. `--json` unchanged.

### D7. Less text: the result of a change is one line, the full view in `inspect` and `show`

| Command | Today | After |
| --- | --- | --- |
| `auth add`, `import`, `rename`, `set`, `enable`, `disable` | full profile view (nine or more pairs) plus notes | one step (`✓ claude-old enabled`), notes about active agents and re-staged sandboxes as today, a `Next` block (`smith auth inspect ALIAS`); `-v` brings back the full view |
| `project add`, `set`, `repo add\|remove`, `auth allow\|revoke` | full project view or table | a step per change, a note when the default profile moved (as today), `Next` (`smith project show NAME`) |
| `setup bind`, `setup default`, `access key add` | full view | step and `Next` |
| `inspect NAME` | all pairs in one block | sections: runtime, agent, access, repositories, setup, policy; identifiers (sandbox, run, runtime ID) and diagnostic fields only with `-v` |
| `project show`, `auth inspect`, `setup show` | everything at once | the same sections, the same `-v` principle |

The rule is ADR-0020 D5 extended to all changes: after a change the operator sees what changed and how to see everything, not everything.

### D8. Terminal safety

- Raw mode lasts only during a question and is restored in every case (defer, signals, panic).
- No label, description or value from the daemon goes to the terminal without `redact.Line`; the rule from `cliout` and the handover (the chapter on terminal sanitization) also applies to questions.
- Secrets are read through `Secret` without echo and are never a proposal, a description or a `same as` line.
- Subprocesses that use the terminal themselves (`ssh`, `code`, `claude auth login` from ADR-0026) get raw streams through `terminalStreams`, as today; a question is never asked while a child holds the terminal.

### D9. Tests

- The key reader is an interface (`KeyReader`), so tests feed key sequences without a pty; terminal size and raw mode are replaceable functions like `IsTerminal` and `TermWidth` in `ui.Options`.
- Golden output for both modes (raw and numbered), with and without colors, ASCII replacement, filter, list scrolling, cancelling, `MultiSelect` with disabled items.
- CLI tests in `cmd/smith` through `run(...)`: every command from D3 with an answer through stdin, with `--non-interactive` (the error names the flag), without a terminal (the same error), with `--json` (no questions), and the `same as` line.
- Tables: golden for a narrow and a wide terminal, columns dropping by priority, shortening, relative times with a fixed `Now`; outside a terminal byte-identical to today's golden files.

## 3. Examples (mockups)

Message text stays in English, like all CLI text; the examples are in English because they show output.

`smith auth add work` without `--type`, on a terminal:

```text
$ smith auth add work

? Profile type
  ▸ claude-subscription   Claude subscription: sign in in the browser, or paste a setup-token
    anthropic-gateway     Anthropic-compatible gateway: base URL and a model map
    git-forge             GitHub or GitLab token for pushes and pull requests
  ↑↓ move · type to filter · enter choose · esc cancel

? Credential
  ▸ login                 sign in at Anthropic in the browser
    from this host        take over a login of the Claude Code on this host
    setup-token           paste the token of `claude setup-token`

  ✓ profile work registered (claude-subscription, login)
  ✓ work is the global default for claude (first profile for the agent)
      same as: smith auth add work --type claude-subscription

Next
  smith project auth allow PROJECT work    let a project use it
```

`smith project auth allow` in a bound folder, without a profile:

```text
$ smith project auth allow
smith project auth allow · project my-project (binding ~/Projects/my-project)

? Profiles to grant to my-project   (space select · a all · enter confirm)
  [x] claude-alice    claude-subscription                  becomes the claude default
  [ ] claude-team     claude-subscription
  [x] gh-alice        git-forge github.com                 matches the project's repositories
  [ ] gl-work         git-forge gitlab.com
      claude-old      disabled; enable it first

  ✓ granted claude-alice to my-project (claude default)
  ✓ granted gh-alice to my-project (*)
      same as: smith project auth allow my-project claude-alice gh-alice
```

`smith attach` in a project with three sandboxes:

```text
$ smith attach
smith attach · project my-project

? Which sandbox?
  ▸ 1  my-project-1   running   claude · agent running     2 min ago
    2  my-project-2   stopped   claude · agent stopped     yesterday
    3  my-project-3   running   codex  · agent running     3 h ago
```

`smith list` on a 100-column terminal (`BACKEND` and `ACCESS` dropped, `-v` brings them back; full frame per the operator decision):

```text
smith list · project my-project

 ┌───┬──────────────┬─────────┬──────────┬──────────────┬───────────────┐
 │ N │ NAME         │ RUNTIME │ AGENT    │ AUTH         │ LAST ACTIVITY │
 ├───┼──────────────┼─────────┼──────────┼──────────────┼───────────────┤
 │ 1 │ my-project-1 │ running │ claude   │ claude-alice │ 2 min ago     │
 │ 2 │ my-project-2 │ stopped │ claude   │ claude-alice │ yesterday     │
 │ 3 │ my-project-3 │ running │ codex ↑  │ codex-work   │ 3 h ago       │
 └───┴──────────────┴─────────┴──────────┴──────────────┴───────────────┘

  · ↑ runs an older image than the lock names: smith upgrade 3
```

The same `smith list | cat`:

```text
N  NAME          RUNTIME  AGENT   AUTH          ACCESS  BACKEND  LAST_ACTIVITY
1  my-project-1  running  claude  claude-alice  ready   docker   2026-10-23T09:12:40Z
```

A change, before and after (D7):

```text
$ smith auth enable claude-old          # today: nine lines of profile
alias:              claude-old
type:               claude-subscription
id:                 7d3f...
...

$ smith auth enable claude-old          # after
  ✓ claude-old enabled

Next
  smith auth inspect claude-old    the whole profile
```

`smith` without arguments on a terminal (D5):

```text
$ smith
smith · project my-project (binding ~/Projects/my-project) · 3 sandboxes, 2 running

? What now?
  ▸ attach    back to a running sandbox
    up        a new sandbox with a task
    list      the sandboxes of this project
    fetch     bring an agent's commits home
    stop      stop a sandbox
    help      every command
```

## 4. Rollout order

1. The `prompt` package (D2), global `--non-interactive` (D4), moving the existing questions to the package, tests (D9). Cheatsheet: the global flag.
2. The questions of highest value (D3): `auth add` (type, credential form and the login on the machine, on top of the ADR-0026 flow that is on `main`), `project auth allow|revoke` with a repeatable `PROFILE`, `init` with `MultiSelect`, sandbox choice for the commands with `[NAME|N]`. Trial on the reference host locally and over SSH.
3. Tables and sections (D6), concise output after changes and `inspect` with sections (D7). Golden tests outside a terminal unchanged.
4. Groups in help, value completion (closes T-0014), `smith` without arguments (D5). Cheatsheet: the Shell completion section and the description of the groups.

Every step is a separate commit with its own cheatsheet update (Rule 2) and goes into its own worktree.

## 5. Consequences

Positive:

- The operator does not remember types, aliases or names: the command offers them. The same call with all flags works as today.
- Scripts and `--json` see no difference: without a terminal there are no questions, tables and errors are the same.
- `auth add` offers the type, the credential form and the login on the machine from one list, instead of the ADR-0026 flags that must be remembered and the numbered list in `--from-host`.
- After a change the change is shown, not the whole object; `inspect` reads by section.

Negative:

- About a thousand lines of new client code (question package, width-aware table, sections), without a new module.
- The CLI surface changes in four places: global `--non-interactive`, `project auth allow|revoke PROJECT PROFILE...`, groups in help, value completion. All of it goes into the cheatsheet in the same commit.
- The text after `auth add` and project changes changes; whoever parsed it moves to `--json` or `-v`.

Risks:

- Raw mode on an exotic terminal (without support for arrow escape sequences) gives wrong keys: the fallback to the numbered list is automatic when `MakeRaw` fails, and when it succeeds but the keys do not get through, the operator can use `--non-interactive` or flags. If that turns out to be frequent, `--plain-prompts` is added; not in advance.
- A question that holds up automation that thought it had a terminal (for example `script`, `expect`): the same as today with `[Y/n]` questions, and `--non-interactive` turns it off.

## 6. Alternatives considered

- **`charm.land/huh/v2` for forms.** Ready and tested, with `Select`, `MultiSelect`, a filter and themes. Rejected for now: 38 modules in a client that has no dependencies, a second source of style next to the ADR-0020 renderer, and an adapter so it writes through the UI on stderr. Reconsidered if ADR-0031 adopts Bubble Tea and if the own package turns out expensive to maintain.
- **`survey` or `promptui`.** Rejected: `survey` was archived on 19 April 2024, `promptui` has had no release since October 2021.
- **`gum` as an external binary.** Rejected: a system dependency of the client, against ADR-0017.
- **Defaults instead of questions.** `--type` already has a default; it does not cover choosing several items (grants) or choosing a sandbox.
- **A command that is always interactive (a wizard).** Rejected: the operator wants flags to work as today; a question replaces what is missing, it is not a flow of its own.
- **Command aliases and renames.** Rejected: they duplicate the surface and the cheatsheet; completion and questions solve remembering.
- **An environment variable for a mode without questions (`SMITH_NON_INTERACTIVE`, `CI`).** Rejected: terminal detection and `--json` already cover automation; the flag is enough for the rest.

## 7. Out of scope

- Smith TUI: ADR-0031.
- The `--json` shape and versioning: no change.
- The daemon and the control protocol: everything in this decision is on the client.
- The plan view of `smith install` and `uninstall`: stays as today; if it turns out too verbose, a separate addendum after a trial.
- Localization of the CLI text.
- The confirmation by typing the name for `destroy --purge` and the confirmations of `--all` commands: deliberate friction, stays.
- A table style chosen by the user (frame or none): after v1, if asked for.

## 8. Operator questions and decisions (23 October 2026)

| Question | Options | Recommendation | Operator decision |
| --- | --- | --- | --- |
| 1. Question package | own on top of `x/term` (D2) or `huh/v2` | own; `huh` again if ADR-0031 brings Bubble Tea and the own package becomes a burden | own package on top of `x/term` |
| 2. Table style | a line under the header without a frame, or a full frame | line without a frame: copying values works, less noise on a narrow terminal | full frame, "it's easier for me to read"; a style chosen by the user can come after v1 |
| 3. `smith` without arguments | a menu of the most common actions right away, or help until ADR-0031 | menu right away; later the same entry point opens the TUI | menu of the most common actions now, after ADR-0031 it opens the TUI |
| 4. `project auth allow\|revoke PROJECT PROFILE...` | repeatable `PROFILE`, or one profile and several commands in the `same as` line | repeatable; without it `MultiSelect` has nothing to map onto | repeatable, as recommended |
| 5. Relative times on a terminal | relative with absolute under `-v`, or absolute everywhere | relative | relative, `-v` absolute |

## 9. Where we are and what comes next

- 23 October 2026: proposal written from the state of the code before the ADR-0026 merge, with a check of the libraries on the Go module proxy the same day. The same day the operator answered all five questions (section 8) and the decision was adopted.
- 23 October 2026, implemented in four commits on branch `feat/adr-0030-interactive-cli` (worktree `.worktrees/adr-0030-interactive-cli`, on top of `main` at `0031620`):
  1. Package `internal/cliout/prompt` (`Confirm`, `Input`, `Select`, `Choose`, `ChooseMany`, `ReadLine`, `ReadSecretTTY`; key decoder, raw mode with restore on a signal, numbered fallback), global `--non-interactive` (the local ones on `install` and `uninstall` removed), `interactiveTerminal` also requires stderr, cancelling a question gives `· cancelled` and exit code 130. Package tests (keys, list, both modes) and a CLI test that `--non-interactive` does not ask.
  2. Questions per D3: `auth add` (alias, type, credential form, forge, gateway URL and models, the login on the machine), `project auth allow|revoke [PROJECT] [PROFILE...]` with `MultiSelect` and a repeatable `PROFILE`, `init` with one `MultiSelect` of grants and a `Select` of the agent, sandbox choice for commands with `[NAME|N]` and for `destroy`, `agent switch`, `auth default set`, `setup bind|default`, `project set` without flags. A `same as` line after every answered question. Check in a pseudo-terminal: raw mode draws the list, Esc cancels, arrow and Enter choose.
  3. Tables on a terminal with a full frame and width (low-priority columns drop with a note, `-v` brings them back, cells are shortened with `…`), relative times in `list`, `setup list` and `access key list`, `KeyValues` in sections (`inspect`: general part, agent, access, workspace, identifiers with `-v`), concise output after changes (`auth add|import|set|enable|disable`, `project add|set|repo|auth allow|revoke|apply`; full view with `-v` and a `Next` block pointing to `inspect`/`show`). Outside a terminal the output is byte-identical to before. Frame check in a pseudo-terminal at 120 and 64 columns.
  4. Value completion in the shell (sandboxes with numbers in the context, profiles, projects, setups, remote machines, closed flag sets; timeout 1.5 s, no output when the daemon is not reachable), groups in `smith --help`, `smith` without arguments as a context menu that runs the chosen command. Closes T-0014.
  Every step carries a cheatsheet update. The whole module passes `go test -race ./...` and `golangci-lint run ./...`.
- 23 October 2026, evening: the operator tried the new client (`task build` in the worktree, `bin/smith` ahead of the installed one in PATH) with the installed smithd v0.1.0-113-gfcfb91a, without an install; the daemon did not change between those two builds, neither in protocol nor in schema (24 migrations in both). Verdict: "it looks to me like everything works". Branch merged into `main`.
- Next: install of the new build on the host with the next `smith install` (not needed for ADR-0030, the client works with the existing daemon); ADR-0031 (TUI) waits for the operator's answers to questions 2 to 5.
