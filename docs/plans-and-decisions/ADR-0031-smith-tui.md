# ADR-0031: Smith TUI, a fleet view of sandboxes and the lifecycle in the terminal

Status: PROPOSED, POSTPONED (23 October 2026; spike from D8 before implementation, questions for the operator in section 8; nothing implemented; on 26 October 2026 the operator postponed it with no deadline, "no rush") | Date: 23 October 2026 | Related: handover (chapter 1 "CLI before a separate Smith TUI", the chapter on CLI output "a separate Smith dashboard/TUI comes only once the CLI and Herdr workflow work", 27.5 "an optional upgrade, not a replacement for Herdr", the chapters on terminal sanitization), `IMPLEMENTATION_MILESTONES.md` §5 (P5), ADR-0020 (palette, symbols, flows), ADR-0028 (sandboxes as Herdr machines), ADR-0026 D5, D6 and D8 (`smith usage`, token history, account rotation; on `main` since 22 October 2026), ADR-0027 D5 (`smith list` and an older image), ADR-0030 (questions and tables in the CLI; entry point `smith` without arguments), ADR-0017 (the `smith` package), `internal/controlapi/api.go`, `internal/control/protocol.go`

## 1. Context

The handover deliberately postponed the TUI: "CLI before a separate Smith TUI", "a separate Smith dashboard/TUI comes only once the CLI and Herdr workflow work", and in P4 "the Smith dashboard/TUI is an optional upgrade, not a replacement for Herdr". The milestone plan keeps it in P5, "what is not done in this execution". That precondition is met: v0.1.0 is tagged, the everyday flow (`init`, `up`, `attach`, `fetch`, `stop`) and the output per ADR-0020 are verified on the reference host, the Herdr machines from ADR-0028 work. On 23 October 2026 the operator asked for an ADR for the TUI: "I think a lot of people would appreciate this".

### What already exists

- **Herdr** is the terminal in the sandbox: panes, tabs, the agent conversation. Since 0.9 the host Herdr client shows the workspaces, tabs and agents of every saved machine in its sidebar, and ADR-0028 keeps every sandbox as a machine `smith-<name>`. Herdr knows nothing about the lifecycle (stopped, paused, older image), policy (projects, grants), accounts or usage; that is Smith's.
- **The CLI** gives all the data, but one command at a time: `list`, `stats`, `inspect`, `logs`, `auth list`, `project show`, `setup list`, `image status`, `usage`. The only live view is `smith usage --watch`, which repeats the output every 30 s. To get the picture "what is running, what is waiting, what is using resources", the operator today puts together three to four commands.

### What the daemon provides (controlapi, 23 October 2026, `main` after the ADR-0026 merge)

| Method | Contents | For the TUI |
| --- | --- | --- |
| `sandbox.list` | `Summary`: name, project, runtime state, agent, auth alias, access, backend, last activity, `older_image` | main table |
| `sandbox.inspect` (with `checks`) | full `SandboxInfo`, repositories, setup, git identity, checks in the sandbox | details panel |
| `system.stats` | per sandbox CPU, memory and PIDs (used / allowed); a stopped sandbox gives the budget without a sample; "unknown" is never zero | resource columns |
| `sandbox.logs` | bounded runtime output (`limit`), no following (`follow` does not exist) | log view by refreshing |
| `operation.get` | one operation by ID; there is no operation list | operations the TUI started itself |
| `image.status`, `image.refresh.status` | the image from the lock and the state of the daily refresh (ADR-0027) | host screen |
| `auth.list`, `project.list`, `project.show`, `setup.list`, `auth.default.list` | profiles, projects, grants, setups | projects and accounts screens |
| methods behind `smith usage` and `agent.rotation` | usage windows per `login` profile with `SEEN`, token history, account rotation per project and sandbox (ADR-0026 D5, D6, D8) | Auth screen, rotation marker on a sandbox |
| `sandbox.start\|stop\|pause\|unpause\|destroy\|upgrade`, `agent.stop\|resume\|switch` | actions with progress | actions from the TUI |

The protocol (`internal/control/protocol.go`) has three response types: `progress`, `result`, `error`. Progress flows only within one call; a method that would report changes (`watch`, `subscribe`) does not exist. The TUI therefore refreshes by polling (D4). The agent state on the wire is `AgentState` (`NONE`, `STARTING`, `RUNNING`, `STOPPING`, `STOPPED`, `FAILED`); the finer provider signal (`working`, `blocked`, `idle`, `exited` in `internal/terminal`) is "display signal only", and the spike should check whether `inspect` exposes it.

### Requirements from the handover for the terminal

"Sanitize untrusted text in TUI tables and the log viewer, including terminal escape sequences. A raw interactive terminal must have a clear policy for clipboard/OSC functions; agent output is not trusted UI data." `cliout` (`redact.Line`, `redact.Terminal`) already enforces the same rule for the CLI.

### Libraries (Go module proxy, verified 23 October 2026)

| Library | Latest release | Modules in the graph of an empty project | Note |
| --- | --- | --- | --- |
| `charm.land/bubbletea/v2` | v2.1.0, 8 October 2026 | 28 together with `bubbles/v2` v2.2.1 and `lipgloss/v2` v2.0.6 | Elm model (`Init`, `Update`, `View`), widgets `table`, `list`, `viewport`, `textinput`, `help`, `key`; MIT; v2 under the `charm.land` path |
| `github.com/rivo/tview` + `github.com/gdamore/tcell/v2` | v0.42.0 (27 August 2025), v2.13.10 (6 May 2026) | 18 | imperative widgets; MIT and Apache-2.0 |

Smith has 107 modules in its graph (the same before and after the ADR-0026 merge) and a client binary of 29.6 MB (a development build from before that merge, without `-ldflags`). smithd is a separate binary and does not import client packages (T-0001 takes care of its size).

## 2. Decision

### D1. What the TUI is and what it is not

`smith tui` is a command in the same binary that takes over the whole terminal and shows the fleet: the sandboxes of all projects (or of one, in a bound folder), their state, agents, accounts, resources and the host. Lifecycle actions are started from it. It is a client of the same control API as the CLI, with the same rights (membership in `smith-control`, or `--remote`).

It is not a replacement for Herdr: the agent conversation, panes and tabs stay in Herdr, and `Enter` on a sandbox hands the terminal to `smith attach`. It is not a replacement for the CLI: every action from the TUI exists as a command, and scripts stay on commands and `--json`. It does not show conversation contents or agent output; it shows only what the daemon knows.

### D2. Screens and actions

| Screen | Shows | Actions |
| --- | --- | --- |
| **Sandboxes** (start screen) | a table grouped by project: `N`, name, runtime, agent and agent state, auth profile, CPU and memory from `stats`, last activity, older-image marker; filter by typing (`/`); details panel on the right from `inspect` by section (ADR-0030 D7) | `Enter` attach; `s` start or stop; `p` pause or unpause; `r` agent resume; `x` agent stop; `u` new sandbox for the project (`up`, asks for the task); `f` fetch; `g` upgrade; `l` logs; `d` destroy with typing the name as in the CLI; `i` details panel; `R` refresh now |
| **Projects** | projects: repositories (primary `*`), grants (the default marked, outdated `!`), defaults, number of sandboxes | `a` grant profiles (`MultiSelect` from ADR-0030), `v` revoke, `e` defaults, `u` new sandbox |
| **Auth** | profiles: alias, type, credential form (ADR-0026), state, secret, expiry and days until expiry, grants, sandboxes, rotation; usage windows with `SEEN` as in `smith usage`, and token history per period | `e` enable or disable, `c` check, `i` import (handoff to the CLI), `h` history |
| **Host** | version and build of smithd and the client, backend, the image from the lock versus the one the sandboxes run, refresh state (ADR-0027), `doctor` summary, resource totals, operations in progress that the TUI started | `D` doctor (handoff), `G` gc without applying |
| **Logs** | bounded runtime output of one sandbox, refreshed, sanitized, scrolling | `l` or `Esc` closes, `G` end |

Status bar at the bottom: context (host or `--remote`), smithd availability, the operation in progress with a spinner and elapsed time (the same braille sequence as ADR-0020), short key help; `?` opens the whole keymap. `Tab` or the numbers `1` to `4` switch screens. Arrows and `j`/`k` do the same; `q` quits.

An action error is shown as an ADR-0020 block (`✗ error`, `cause`, `fix`, `op`) in a modal, so the operator sees the same as in the CLI. Confirmations are the same as in the CLI: `destroy --purge` asks for the name, actions that interrupt the agent ask.

### D3. Architecture: directly to the daemon for simple things, handoff to the CLI for complex ones

```mermaid
flowchart LR
    subgraph term["operator's terminal"]
        TUI["smith tui<br/>internal/tui"]
        CLI["smith COMMAND<br/>subprocess in the same terminal"]
        H["herdr --remote smith-NAME"]
    end
    SD["smithd"]
    S["sandbox"]
    TUI -->|"control.Client: list, inspect, stats,<br/>start, stop, pause, destroy, agent"| SD
    TUI -->|"terminal handoff: attach, up, fetch,<br/>auth add, import, doctor, install"| CLI
    CLI --> SD
    CLI -->|"attach"| H
    H -->|"SSH alias"| S
    SD --> S
```

- A new package `internal/tui` with Bubble Tea v2 (D7): one application model, submodels per screen, messages for call results and polling ticks. `cmd/smith/tui.go` is a thin command that creates a `control.Client` like the other commands (`a.connect`) and starts the program.
- Simple calls (list, inspect, stats, logs, start, stop, pause, unpause, destroy, upgrade, agent stop, resume, switch, enable, disable, allow, revoke) go directly through `control.Client`, with `progress` messages in the status bar. These are the same calls the CLI commands make in a few lines, so there is no duplicated logic.
- Complex client flows (attach with a choice of Herdr or SSH, `up` with transfer of a local repository, `fetch`, `auth add` with a browser login or a forge form, `install`, `doctor`, `put`, `get`, `setup push`) stay in the CLI. The TUI leaves the alternate screen, runs `smith <command> <arguments>` (`os.Executable()`, with the `--remote` and `--config` it got itself) in the same terminal, waits, then comes back and refreshes. That way Herdr and SSH get a real terminal, as through `terminalStreams` today, and no flow is written twice.
- On `--remote` the TUI works like the CLI: the same SSH control channel, the same rights; attach still goes through the local `smith attach --remote`.

### D4. Refresh by polling, with room for a stream later

- Sandboxes screen: `sandbox.list` and `system.stats` every 2 s while it is visible; `inspect` of the selected sandbox every 2 s while the panel is open; logs every 1 s while they are open; the other screens every 5 s. Polling stops while a subprocess holds the terminal, and while the terminal is not in focus if Bubble Tea reports focus.
- When smithd does not answer: the bar shows `smithd unreachable, retrying`, the interval grows to 10 s, the last known data stays on the screen marked as stale.
- The cost on smithd is measured in the spike (D8). If it turns out to be a problem, the addition is `system.watch`: a long-running call that sends changes as `progress` messages, which the protocol already allows without a change; that is a separate step after the TUI, not part of this decision.

### D5. Look

- Palette and symbols from ADR-0020 D2: green running, dimmed stopped, red failure, yellow warning, cyan names and commands; `✓ ✗ ! ·` and the braille spinner; ASCII replacements when the locale is not UTF-8. Lip Gloss styles are defined once, from the same constants as `ui.Style`, so the TUI and the CLI look like one tool.
- `NO_COLOR` and `--color never` give a monochrome view with a bold or inverted selection; `TERM=dumb` and a terminal without an alternate screen get an error with instructions (`smith list`, `smith stats`).
- Minimum size 80x24; a smaller terminal gets a "terminal too small" screen until it is enlarged. Resizing is tracked.
- Tables with a full border as in the CLI (ADR-0030 D6, the operator's decision of 23 October); the mockup in section 3 is older and has no border. Times are relative, as in ADR-0030 D6; mouse off in the first version (the keyboard is enough, and the mouse in an SSH session depends on the terminal); no background colors except the inverted selection row.

### D6. Security and the terminal

- Every string from the daemon, the sandbox and the logs goes through `redact.Line` (tables, panel) or `redact.Terminal` (log viewer) before drawing; no escape sequence from the data reaches the terminal. A test pins this with a name and a log that contain escape sequences.
- The TUI never sends OSC sequences (clipboard, window title, hyperlinks); the output is only SGR and positioning.
- The alternate screen and raw mode are restored on exit, panic, SIGINT, SIGTERM and SIGHUP, and before every handoff to a subprocess.
- Secrets are not shown (the daemon does not even send them; `auth.list` is "never credentials").
- The same principal and rights as the CLI; the TUI adds no listener, port or file.

### D7. Dependency: Bubble Tea v2, only in the client

- `charm.land/bubbletea/v2` v2.1.0, `charm.land/bubbles/v2` v2.2.1, `charm.land/lipgloss/v2` v2.0.6 (MIT), pinned in `go.mod` like the other dependencies. The graph grows from 107 to about 135 modules. Only `internal/tui` imports them, so smithd, `smith-egress` and the helpers stay without them; the `smith-host` package does not change.
- The reason for Bubble Tea and not tview: the Elm model gives `Update` as a pure function, so a screen is tested with messages without a pty (D9); `bubbles` brings a table, a viewport and input that match D2; v2 has been stable through 2026 (v2.0.x and v2.1.0), and `survey`, which is archived, points to it as the ecosystem successor. tview has fewer modules (18) and stays the fallback if the spike shows a problem with Bubble Tea v2.
- Binary growth and build time are measured in the spike and written into the decision.
- ADR-0030 D2 stays: one-off questions in commands are on a small package over `x/term`, not on Bubble Tea, so that a command without the TUI does not pull in a framework for one question.

### D8. Spike before implementation

Like ADR-0026 and ADR-0028, the decision is confirmed by a spike of one to two days, with a record in `docs/observations/tui-spike.md`:

| # | Check | Confirms |
| --- | --- | --- |
| S1 | a table from `sandbox.list` and `system.stats` with polling every 2 s; CPU of `smith tui` and smithd with ten sandboxes | D4 |
| S2 | handoff to `smith attach` (Herdr native and the SSH fallback) and return to the TUI with a correct screen | D3 |
| S3 | one action with progress (`stop`) and one error (`destroy` of a running one) in a modal | D2, D3 |
| S4 | `smith tui --remote devbox` from a laptop over SSH, resizing, a dropped connection | D3, D4 |
| S5 | `NO_COLOR`, `TERM=dumb`, a locale without UTF-8, a 60x20 terminal | D5 |
| S6 | binary size and build time before and after | D7 |
| S7 | a sandbox with a name and a log that contain escape sequences: nothing gets through | D6 |
| S8 | whether `inspect` exposes the provider signal (`working`, `blocked`, `idle`) and what it costs | D2 |

If S2 or S4 fail, D3 is reconsidered before anything else.

### D9. Tests

- Unit tests of the model: messages (list result, tick, key) go into `Update`, the state is checked and `View` as golden text at 80x24 and 120x40, without colors; resizing, filter, an empty list, an unreachable smithd, stale data.
- Sanitization (S7) as a unit test with fixed input.
- A test of the handoff to a subprocess with a fake executable (like today's CLI tests with a fake `ssh`).
- Integration on T1 (development backend) later, when the TUI gets actions; the first version is checked by hand on the reference host per the spike table.

### D10. Entry point and relation to ADR-0030

- The command is `smith tui`. On 23 October (ADR-0030, section 8, question 3) the operator decided: `smith` without arguments offers a menu of the most common actions until the TUI arrives, and afterwards opens the TUI; the menu stays for a terminal on which the TUI cannot work.
- Questions inside the TUI (`MultiSelect` of grants, typing the name on destroy) have the same text and the same rules as in the CLI; the implementation is a Bubble Tea widget in `internal/tui`, and the CLI keeps its own package.

## 3. Mockup

Start screen, a 120x30 terminal, the project from the bound folder on top, the others below:

```text
 smith tui · the reference host · smithd v0.1.0 · 5 sandboxes, 3 running                                        ⠹ stopping my-project-2  4s

 my-project (binding ~/Projects/my-project)
  N  NAME            RUNTIME   AGENT                 AUTH           CPU    MEM          LAST ACTIVITY
  ─  ──────────────  ────────  ────────────────────  ─────────────  ─────  ───────────  ─────────────
 ▸1  my-project-1    running   claude · running      claude-alice   12%    1.9/8 GiB    2 min ago
  2  my-project-2    stopping  claude · stopping     claude-alice   -      -            1 h ago
  3  my-project-3    running   codex ↑ · running     codex-work     3%     0.8/8 GiB    3 h ago

 demo-app
  1  demo-app-1      stopped   claude · stopped      claude-team    -      -/8 GiB      yesterday
  2  demo-app-2      paused    claude · running      claude-team    -      2.4/8 GiB    2 d ago
 ┌ my-project-1 ─────────────────────────────────────────────────────────────────────────────────────────────────────┐
 │ runtime   running since 09:12 (2 h) · image smith-runtime:ubuntu-26.04-v1 · egress allowlist                       │
 │ agent     claude · running · profile claude-alice · conversation resumed 2x                                        │
 │ access    ssh smith-my-project-1 · 1 live connection (alice-laptop)                                                │
 │ repos     my-project (main, primary) · workspace transferred from ~/Projects/my-project                             │
 └────────────────────────────────────────────────────────────────────────────────────────────────────────────────────┘
 enter attach · s stop · p pause · u up · f fetch · l logs · d destroy · / filter · tab projects · ? help · q quit
```

The fields in the panel are an example layout; the exact set comes from today's `inspect`, grouped per ADR-0030 D7.

## 4. Rollout order

1. Spike (D8), record in `docs/observations/tui-spike.md`, addendum to this decision (D7 confirmed or replaced).
2. The Sandboxes screen read-only, with the details panel and `Enter` attach (handoff). Cheatsheet: `smith tui` (Rule 2).
3. Lifecycle actions with progress and errors (`s`, `p`, `r`, `x`, `g`, `d`), handoff for `u` and `f`.
4. The Projects, Auth and Host screens; logs.
5. `system.watch` if the measurement from D4 calls for it; a combined view of several remote machines.

Each step is a separate commit in its own worktree, with an addendum to the cheatsheet and to this decision.

## 5. Consequences

Positive:

- One screen answers "what is running, what is waiting, what is using resources", instead of three to four commands; attach is `Enter`.
- Works over SSH and on `--remote`, without a new port, service or rights; the same posture as the CLI.
- The daemon does not change; everything is client.
- No flow is written twice: the complex stays in the CLI, the TUI calls it.

Negative:

- About 28 more modules in `go.mod` and a larger client binary (measured in the spike); new code surface to maintain.
- Polling every 2 s adds work to smithd while the TUI is open.
- A second implementation of selection and confirmations (Bubble Tea widget) next to the ADR-0030 package; the text and the rules are shared, the code is not.

Risks:

- The Bubble Tea v2 API still changes between releases; the pin in `go.mod` and the spike mitigate this, tview is the fallback.
- Handing the terminal to a subprocess and coming back are sensitive to the terminal (alternate screen, raw mode); S2 and S4 check this before everything else.
- The agent state display can mislead if it relies on the provider signal ("display signal only"); the TUI shows the daemon's `AgentState` as the truth, and the provider signal only as an addition and marked as such.

## 6. Alternatives considered

- **Web dashboard.** Rejected: a new listener, authentication and attack surface on a host that is deliberately closed; the TUI works over SSH with what already exists. The BYO spec already excludes "a new web dashboard".
- **Herdr plugin or sidebar.** Rejected: Herdr plugins run on the server in the sandbox and see only that machine; Herdr has no hooks or events for machines (ADR-0028). The Herdr sidebar already shows what Herdr knows; the rest is Smith's.
- **tview and tcell.** Fewer modules and mature, but an imperative model without a pure `Update`, so screens are tested the harder way. Stays the fallback.
- **`watch smith list`, shell aliases.** No actions, details or agent state; that is today's state.
- **A separate `smith-tui` binary.** Rejected: ADR-0017 has one client package, and the client and TUI versions would have to be kept in sync; `internal/tui` is imported only from `smith`.
- **The TUI as a replacement for the CLI.** Rejected per the handover (CLI first, scripts on `--json`); the TUI calls the CLI, not the other way round.
- **Events from the daemon right away (`system.watch`).** Postponed: it needs a daemon change before we know that polling is a problem; the protocol already allows it, so it is added when a measurement shows the need.

## 7. Out of scope

- Conversation contents and agent output: Herdr.
- Editing `config.yaml`, the lock and the install plan from the TUI: CLI, through a handoff.
- Several remote machines in one view: one machine per run (`--remote NAME`), like the CLI; a combined view is a later addition.
- Mouse, themes, a configurable keymap.
- Windows client (P5 lists it separately).

## 8. Questions for the operator (question 1 answered on 23 October 2026, the others open)

| Question | Options | Recommendation | Operator's decision |
| --- | --- | --- | --- |
| 1. Entry point | `smith tui` only; `smith` without arguments opens the TUI; the menu from ADR-0030, then the TUI | `smith tui`, the menu from ADR-0030 until then, then a `tui` item in the menu | answered on 23 October through ADR-0030 question 3: the menu now, afterwards `smith` without arguments opens the TUI |
| 2. First shipped slice | read-only and attach (step 2), or with actions right away (steps 2 and 3) | step 2 alone, so the terminal handoff is checked on the reference host before the actions | open |
| 3. Priority | before ADR-0030, after it, or in parallel in its own worktree | after ADR-0030 steps 1 and 2 (question package, sandbox selection), in parallel with steps 3 and 4 | open |
| 4. Framework | Bubble Tea v2 (D7) or tview | Bubble Tea, confirmed by the spike | open |
| 5. Table grouping | by project (mockup) or one flat table with a project column | by project; in a bound folder that project first | open |

## 9. Where we are and what comes next

- 23 October 2026: proposal written from the state of the code that day and a check of the libraries on the Go module proxy the same day. Nothing implemented, the spike was not done.
- Next: the operator's decisions per section 8, then spike D8 in its own worktree, then step 2 from section 4.
- 26 October 2026: the operator postponed the TUI with no deadline ("we can also move the TUI to later, no rush"); open tickets take priority (T-0016, then a separate supervisor exit code). The proposal and questions 2 to 5 stand as they are.
