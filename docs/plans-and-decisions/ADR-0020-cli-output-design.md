# ADR-0020: Output design of the `smith` CLI (structure, colors, symbols, questions)

Status: ADOPTED and implemented (10 October 2026: palette and symbols as in D2, a live line with a spinner and elapsed time, `-v` and `-q`, all commands moved over; sections 6 to 8; addendum 26 October 2026: the root step under `sudo` sends UI events that the parent draws as its own steps, section 9); extended by ADR-0030 (section 10) | Date: 10 October 2026 | Last addendum: 23 November 2026 (section 10) | Related: ADR-0018 (`smith up`, `smith init`, `smith setup`, today `smith install`), ADR-0019 (transfer of the local repository), ADR-0030 (extension, adopted and implemented on 23 October 2026: questions instead of missing flags, tables with lines and width, a condensed printout after changes)

## 1. Context

On 10 October 2026 the operator tried the everyday flow on the reference host (`smith setup`, `smith init`, `smith up`, `smith fetch`) and judged the output like this: "we print a lot and it is badly formatted, just text after text with no lines, no space in between, no colors, no visualization that makes it clear what is happening and what is expected from the user".

State of the code (10 October 2026):

- `internal/cliout` has only the JSON envelope, an error message with remediation, `Table` and `KeyValues`; every untrusted string goes through terminal sanitization. There are no colors, symbols or terminal detection in that package.
- `cmd/smith` writes directly with 46 `Fprint*(a.stderr, ...)` and 142 `Fprint*(a.stdout, ...)` calls, each with its own format.
- Daemon progress goes as `  ... stage: message` line by line, regardless of how important the step is.
- After `smith up --no-attach` the whole `inspect` block is printed (ID, run ID, runtime ID...), although the operator needs the sandbox name and the next command.
- Questions (`[Y/n]`) look the same as the plain text around them, so they are easy to miss, as are notes like `N untracked files stay local`, because of which the first trial of ADR-0019 produced an empty `/workspace`.
- Dependencies: `golang.org/x/term` already exists (terminal detection, width); there is no color library.

## 2. Decision (proposal)

### D1. One shared renderer

A new package (for example `internal/cliout/ui`) provides a few elements and all flows use them instead of free-form `Fprintf`:

| Element | Look | When |
| --- | --- | --- |
| header | `smith up · project test-repo (binding ~/Projects/test-repo)` | first line of a command that has a context |
| step | `  ✓ sandbox test-repo-2 created` | every finished step; `✗` for a failure, `!` for a warning, `·` for a skipped one |
| detail | `      main · 3 uncommitted · 2 untracked` (dimmed) | addition to a step, indented below it |
| question | `? Run smith init here? [Y/n]` (bold, an empty line before) | every prompt |
| note | `! 2 files look like secrets and stay local: .env, id_rsa` (yellow) | something that changes the outcome but is not an error |
| next steps | a `Next` block with commands (cyan) and a short description | end of a command that leaves something for the operator |
| error | `✗ error` + message, then `  fix` + remediation, operation ID dimmed | every error |

The message text stays in English, like all CLI text today; the examples in this ADR were in Serbian only for the readability of the proposal.

### D2. Colors and symbols only where they make sense

- Colors (ANSI SGR) only when the corresponding stream is a terminal, `NO_COLOR` is not set (no-color.org) and `TERM` is not `dumb`; `CLICOLOR_FORCE=1` turns them on even without a terminal. Global `--color auto|always|never`, default `auto`.
- Symbols `✓ ✗ ! · → ?` with an ASCII fallback (`ok`, `x`, `!`, `-`, `->`, `?`) when the locale is not UTF-8.
- Palette: green success, red error, yellow warning, cyan names and commands, dim for IDs and details, bold for questions. No background colors.
- No new dependency: the SGR codes are a few constants, terminal and width from `golang.org/x/term`.

### D3. Streams and automation do not change

- stdout carries the result, stderr the progress, notes and questions, as today.
- `--json` stays byte for byte the same; the renderer never touches it.
- Outside a terminal the output is the same text without colors and without line rewriting, so logs and `grep` work.
- Sanitization of untrusted strings from `cliout` stays mandatory for every element.

### D4. Progress of long steps

On a terminal a long step (create, start, transfer, image build and import) shows one live line with elapsed time (`⠋ starting runtime… 12s`), which is replaced by the step line when it finishes. Outside a terminal only the step line when it finishes. The raw daemon stage messages appear only with `-v`.

### D5. Less, but more important

- After `up`, `create`, `start`, `stop` the printout is condensed (name, state, next command); the full block stays in `smith inspect`.
- Every decision that changes the outcome (skipped files, an empty `/workspace`, unfetched work) is a note, not a line among the others.

## 3. Examples (mockups)

`smith up` in a bound folder, on a terminal:

```text
smith up · project test-repo (binding ~/Projects/test-repo)

  ✓ sandbox test-repo-2 created
  ✓ runtime started, SSH ready                                   8s
  ✓ local repositories transferred
      test-repo   main · 3 uncommitted · 2 untracked             1s
  ! .env looks like a credential and stays local (answered no)
  ✓ agent started (claude, new conversation, task handed over)

Next
  smith attach 2      back to this sandbox later
  smith fetch 2       bring the agent's commits home
```

`smith up` with an empty folder (ADR-0019 decision C: not an error, but visible):

```text
smith up · project scratch (binding ~/Projects/scratch)

  ✓ sandbox scratch-1 created
  ✓ runtime started, SSH ready                                   7s
  · nothing to transfer: ~/Projects/scratch has no files the sandbox would get
  ✓ agent started (claude, new conversation)
```

Error:

```text
✗ error  scratch-1 holds commits your local checkouts do not have: app: main
  fix    smith fetch scratch-1, then purge again; or add --discard-unfetched
  op     2f6c1e0a (smith operation get 2f6c1e0a)
```

When the error wraps the error of another program (git, ssh, sftp), a `cause` line with what that program said stands between the message and `fix` (addendum 10 October, after the trial on the reference host, where `fix the cause` stood without a cause):

```text
✗ error  cannot record the uncommitted changes of /home/alice/smith-trial-git2
  cause  git add --update -- :/: error: pathspec ':/' did not match any file(s) known to git
  fix    fix the cause; the sandbox smith-trial-git2-1 runs without its agent: ...
```

Question:

```text

? No project is bound to ~/Projects/test-repo. Run smith init here now? [Y/n]
```

## 4. Rollout order

1. Renderer, rules for colors and symbols, tests (golden output with and without colors, `NO_COLOR`, ASCII fallback, width).
2. The everyday flow: `up`, `init`, `attach`, `fetch`, `stop`, `destroy`, `setup` (phases, plan, questions), errors of all commands.
3. The other commands, when they are touched for other reasons.

## 5. Consequences

- New global flags `--color`, `-v`/`--verbose` and `-q`/`--quiet` (cheatsheet, Rule 2).
- The error text changes (`error (category): ...` and `remediation:` become `✗ error`, `fix`, `op`); the category is visible with `-v`, and scripts that read it move to `--json`, where nothing changes.
- Questions move to stderr (setup wrote them to stdout), so `smith ... > file` still asks on the terminal.
- Tests that compare output text are adjusted (the renderer without colors gives stable text).
- `--json` and all scripts that use it: no change.

## 6. Operator decisions (10 October 2026)

| Question | Answer | Consequence |
| --- | --- | --- |
| 1. Palette and symbols | As proposed; changes if the colors get in the way | D2 holds |
| 2. Live line | Yes, with animation where it makes sense | D4 holds; section 7 says where |
| 3. `-v` and `-q` | Both | Global `-v`/`--verbose` and `-q`/`--quiet` |
| 4. Order | All commands in turn, then a revision after use | Section 4 points 2 and 3 go together |

## 7. Live elements: where and how

The operator asked where loading states, animations or animated emoji could go.

| Element | Look (terminal) | Where |
| --- | --- | --- |
| Spinner with elapsed time | `  ⠹ starting runtime, waiting for SSH   12s`; when finished the step line `✓ ... 14s` | Every daemon call that takes time (create, start, stop, pause, unpause, destroy, upgrade, export, import, gc, reconcile, agent resume), waiting for SSH and for smithd after a restart, `doctor` checks, `attach` until the terminal is taken over |
| Progress bar | `  ⠹ transferring test-repo  ━━━━━━━━╸━━━━━━  57%  84/142 files` | Where the total is known: transfer of folders and files (`up`, `fetch`, `put`, `get`), image import when the size is known |
| Subprocess output | indented and dimmed below the step (`    │ ...`), the spinner stays in the step header | Image build and other tools that write on their own. The root step under `sudo` is not such a tool: since 26 October 2026 it sends events and is drawn as the parent's steps (section 9) |

Rules:

- The spinner is the braille sequence `⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏` (ASCII `|/-\`), refreshes 10 times a second and writes only to stderr when it is a terminal. Outside a terminal there is no animation and no line rewriting, only the final step line.
- Animated emoji are not used: emoji width depends on the terminal and font (one or two columns), so line rewriting and alignment break; a braille character is always one column.
- Before every question, before the terminal is taken over (`attach`, `ssh`) and before every other printout the live line is cleared, and after the printout it is drawn again, so nothing gets mixed.
- The live line is cut to the terminal width, so it does not wrap into two lines.
- `-q` turns off the header, steps, details and the `Next` block; notes, questions, errors and the result on stdout stay. `-v` adds the raw daemon messages as details, the error category and other details that otherwise get in the way.

## 8. Implementation (10 October 2026)

| Topic | How it was done |
| --- | --- |
| Package | `internal/cliout/ui`: `UI` with the elements `Header`, `Section`, `Step`, `Detail`, `Note`, `Info`, `Next`, `Error`, `Question`/`Answered` and `Begin`, which returns a `Task` (`Update`, `Status`, `Progress`, `Done`, `Fail`, `Warn`, `Skip`, `End`, `Discard`); `Table` and `KeyValues` with color that does not break alignment; no new dependency |
| Streams | `app.out()` creates the UI after flag parsing; `a.stdout` and `a.stderr` become wrapped UI writers, so every printout (also one that does not use the elements yet) first clears the live line and draws it again afterwards |
| Live line | Only when stderr is a terminal, `TERM` is not `dumb` and there is no `-q`/`--json`; refresh every 100 ms in one goroutine under the same mutex as printing; the line is cut to the terminal width (first the detail goes, then the bar, the text last); `exec` in `attach`/`ssh` and starting a child stop the animation first |
| Questions | All go through the UI to stderr (`?`, bold, an empty line before); while a question waits, the live line is not drawn; when the answer is not echoed (stdin is not a terminal) the UI finishes the line itself |
| Errors | `main` draws them through `UI.Error`: `✗ error`, `cause`, `fix`, `op`; `cause` is the text of the wrapped error when it does not repeat the message (without `hint:` lines, the last three lines, secrets masked); `internal` shows as `✗ internal error`, the other categories with `-v` (`kind`) |
| Locale and colors | Unicode symbols when `LC_ALL`/`LC_CTYPE`/`LANG` is UTF-8, otherwise ASCII; colors by `--color`, `NO_COLOR`, `CLICOLOR_FORCE`, `TERM=dumb`, separately for stdout and stderr |
| Instructions | `Instruction(text, target)`: what the operator does outside smith (URL for a token, `sudo ... --apply`, `newgrp`, the `Include` line, key registration), with the target on its own line in the command color; visible also with `-q`, like a question |
| Subprocess output | The image build goes below the step behind `│`, line by line, sanitized, of a line rewritten with `\r` the last state stays; with `-q` it is not shown, except the last 20 lines when the child fails. The root step under `sudo` took the same path until 26 October 2026; since then it sends events (section 9), and behind `│` it keeps only what `sudo` or the package manager print themselves. Subprocesses that use the terminal themselves (`ssh`, `code`, `ssh-keygen`, the continuation of the chain under `sg`) get the real streams (`terminalStreams`), not the wrapped UI writers, which would give them a pipe |
| `--apply` | One live line per plan step, titled as in the plan; the line ends when the applier writes `ID STATUS` for that step (log parsing from `internal/setup/apply.go`). Under a parent (`smith install` that started the root step) these lines draw nothing in the child but travel as events and the parent draws them (section 9) |
| `Next` block | Aligns the descriptions next to commands up to 40 characters; a longer command (the sudo line with the plan hash) does not push the other descriptions |
| Result after a change | `auth add`/`import`/`rename`/`enable`/`disable` and project changes still write the full view to stdout, with a step line on stderr; D5 (summary only) is for now applied to the sandbox lifecycle (`create`, `start`, `stop`, `pause`, `resume`, `destroy`, `up`) |
| Tests | Golden output without colors, color rules, ASCII, wrapping with a hanging indent, `-q`, `-v`, the live line around another printout and around a question, width, a race with the timer (`-race`); CLI tests are bound to `LC_ALL=C.UTF-8` (TestMain) |

## 9. Addendum, 26 October 2026 (root step as an event stream)

**Reason.** On 26 October 2026 the operator noticed that under `smith install` the steps of the root step (`sudo smith install --apply --approved HASH`) stand gray and indented behind `│`, without a line above them, while the same command started by hand draws green steps with a spinner. The cause was by design from section 7: the root step is a separate process, its stdout and stderr are a pipe to the parent, the parent strips all ANSI sequences and prints every line dimmed behind the gutter, and there are no step headers because the parent turns off the spinner before the `sudo` password prompt. The line `✓ root step applied` comes only at the end, so the gray block hangs without a line above it.

**Options considered.**

| Option | What it gives | Outcome |
| --- | --- | --- |
| A. A step line (`applying the plan as root`) before the `sudo` prompt | The gray block gets a header like the image build | Rejected: the steps of the root step stay gray and without time, and still look like someone else's output |
| B. The child directly on the terminal (`runTerminal` with `out == nil`, like the continuation of the chain under `sg`) | The child draws green steps itself | Rejected: sanitization, `-q` and the replay of the last 20 lines on failure are lost; two processes write on the same terminal |
| C. The child sends structured output, the parent draws it | The steps of the root step are the parent's steps: the parent's color, spinner, elapsed time, `-q` and `-v` | **Chosen** (operator, 26 October 2026): the only one that keeps the model from section 7 and gives real steps |

**Decision (C).**

- A global hidden flag `--ui-events` (not in `--help`, excludes `--json`): the UI draws nothing, but writes every element as one JSON line to stderr, for example `{"e":"step","status":"ok","text":"install Smith binaries [binaries]"}`. The event kinds follow the UI elements: `header`, `section`, `step`, `detail`, `instruction`, `next`, `error`, `question`, `answered`, `gap`, `stop`, `begin`, `update`, `status`, `progress`, `end`, `discard`; with them `child` (a line the child wrote to stderr outside the UI, or a line of its grandchild) and `out` (a line written to stdout outside the UI). The flag is a contract between two smith processes of the same build, not something the operator types; that is why it is hidden, and it is recorded as such in the cheatsheet.
- The parent (`hostPhase`) adds `--ui-events` only to the command it runs itself. The command it shows to the operator (the question `Apply this plan now?`, the instruction `not applied; apply it later as root`, the cheatsheet) stays without it: that one is typed by hand and draws itself.
- Only the writer for the root step (`eventChildWriter`) first tries every line as an event (`ui.Player`): `begin` and `end` become the parent's `Begin` and `Done`/`Fail`/`Skip`/`Warn`, so the step has the parent's spinner and elapsed time; `step`, `detail`, `note`, `error` and the others go through the same methods as if the parent had called them. A line that is not an event (`sudo`, `pacman`, `apt`) stays behind the gutter as before, with the same `-q` behavior (kept, replay of the last 20 on failure); before a failure is drawn (`end` or `step` with `failed`, `error`) the held lines are printed, so what led to the failure stays above it. An event line may be longer than a plain one (64 KiB instead of 4 KiB), because reading from the pipe can cut it anywhere. The writers for `smith-imagebuild` and the Herdr installer (`childWriter`) do not decode events: a line of another program that looks like an event is text like any other and cannot pose as a smith step.
- The child's `-q` and `-v` are not looked at: the child sends everything, `verbose` details marked, and the parent filters by its own flags. The parent measures the step time, from `begin` to `end`.
- The child's error travels as an `error` event (category, code, message, fix, op, `cause` already reduced to the line the error block shows, so the event stays short however much the command printed) and the parent draws it with its `Error`; below it still comes the parent's error `the root step failed` with a hint to fix the cause above, but without a `cause` line with the exit status when the child already explained the failure. The exit status stays the cause only when the child did not say anything at all (`sudo` refused, the binary did not start).
- `smith-imagebuild` and the Herdr installer stay behind the gutter: they are not smith and do not speak events.

**Consequences.**

- The "Subprocess output" row in section 7 holds for tools that write on their own; the root step is from now on an exception that the parent draws. The "structured callback" candidate from section 8 (`--apply`) is hereby implemented at the process boundary; the applier inside the child still writes the `ID STATUS` log.
- Every future smith subprocess (if there is one) gets the same treatment with the same flag; the protocol is in `internal/cliout/ui/events.go`.
- Tests: round-trip in `ui` (the same calls drawn directly and through events give the same output, including the replacement of a running step and `Stop` with a step in progress; the parent's `-q` and `-v`; step time; text outside the UI; lines that are not events; failure announcement and `Errored`; a long `cause`), `childOutput` (the writer without decoding leaves an event-like line behind the gutter; the root step writer draws events, a long event line in two parts, `-q` replay without events and the order around a failure), `hostPhase` with events, with a root step failure and with `sudo` refusing, `install --apply --ui-events` without root sends only events, the flag is not in `--help` and excludes `--json`.

## 10. Addendum, 23 November 2026 (what ADR-0030 added)

ADR-0030 (adopted and implemented on 23 October 2026) builds on this decision, and section 8 describes the state before it in two places. The row "Result after a change" no longer holds: after every change, `auth` and project changes included, the step line is the result and a `Next` line points at `inspect` or `show`; the full view comes with `-v` (ADR-0030 D7). `Table` draws a frame and fits the terminal width on a terminal; piped output is the plain table as before (ADR-0030 D6). `smith setup` in sections 1 and 4 is today's `smith install` (ADR-0025 D9).
