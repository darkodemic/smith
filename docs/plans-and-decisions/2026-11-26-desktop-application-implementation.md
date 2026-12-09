# Desktop application: implementation plan (ADR-0041)

- **Status:** APPROVED (26 November 2026: the operator read ADR-0041, agreed the frontend stack and said "you can write it down and start"). Slice S, the spike, is done for Linux (`docs/observations/desktop-spike.md`). The same night the operator lifted the wait for the public release (P1, amended) and asked for the whole implementation in one pull request, with a review by a subagent between the slices. Section 9 says which slices are done: all of them as far as a Linux machine goes; the Windows and macOS runs of D6 and D7 need the machines.
- **Date:** 26 November 2026
- **Related:** ADR-0041 (desktop application: technology and architecture), ADR-0031 (TUI, postponed; would use the same client core), ADR-0033 (remotes), ADR-0030 D4 (`--non-interactive`: every flow has a form without questions), ADR-0020 §9 (the UI event stream), ADR-0017 (packaging), ADR-0036 (git hooks), ADR-0039 (CI pins), the move to the public repository, GitHub issue #7 (Darwin client), the release pipeline (ADR-0042)

This plan refines ADR-0041 and does not change it. It says in what order the work goes, where the code lives, what each slice delivers and how it is checked. The facts about the code are from `origin/main` on 26 November 2026.

## 1. What the code looks like today

`cmd/smith` is `package main`, 22,028 lines in 64 files without tests. Almost every file mixes three things: the cobra command definition, the client flow (calls to `smithd`, local work) and the terminal presentation. The shared state is the `app` struct (`cmd/smith/app.go`): output streams and the UI renderer, the global flags, the remote, the project context, the prompter, and the test seams (`execFn`, `sftpFn`, `gitFn`, `sshRunFn`). `app.connect` (`cmd/smith/client.go`) picks the local socket or the SSH relay and returns a client with `call(ctx, method, params, result, progress, timeout)`.

What the desktop application needs from it, by area:

| Area | Files today | Lines | Needed for |
| --- | --- | --- | --- |
| Session: connect, call, remote resolution, project context | `client.go`, `remote_context.go`, `context.go`, `clientdir.go` | about 750 | everything |
| Sandbox views and lifecycle | `sandboxes.go`, `inspect.go`, `agent.go`, `upgrade.go`, `bulk_lifecycle.go`, `usage.go`, `image.go` | about 3,100 | Sandboxes and Host screens |
| Machine sync after a lifecycle action | `herdr.go`, `herdrcore_machines.go` | about 1,200 | actions (the CLI syncs the Herdr and herdr-core machines after every lifecycle command) |
| Projects, grants, repositories, git identity | `project.go`, `project_grants.go`, `repos.go`, `gitidentity.go` | about 1,400 | Projects screen |
| Auth profiles and login | `auth*.go` (9 files) | about 3,350 | Auth profiles screen |
| Agent setup | `agentsetup*.go` (5 files) | about 1,400 | Agent setup screen |
| Access keys, remotes | `access.go`, `remote.go` | about 620 | Access and Remotes screens |
| Create and `up` with a local repository | `up.go`, `localrepo*.go`, `localfolder.go` | about 1,860 | creating a sandbox |

Not needed by the first version and left in `cmd/smith` as they are: the install, uninstall and doctor flows (`setup*.go`, `doctor.go`), file transfer, the SSH aliases and attach, prune, completion, the menu.

The safety net exists: `cmd/smith` has command-level tests that run each command against a daemon with the `fake` backend. They stay unchanged through the extraction; a slice that needs a test changed has changed behaviour.

## 2. Plan decisions

**P1. The spike runs first; the rest follows in one pull request.** The spike is a throwaway worktree that touches nothing on `main`, and its result could have overturned the shell choice. Only its observation document is merged. The first form of this decision made everything after the spike wait for the public release. The operator lifted that on 26 November 2026, after the spike passed: "continue the desktop implementation to the end, with reviews by a subagent between every iteration, and make one pull request with the whole work at the end; commit freely while you work". So the slices of section 4 are commits of one branch (`feat/desktop-app`) and one pull request, not a pull request each, and each slice is reviewed by a subagent before the next one starts. One thing stays open from the first form: the issue of the move to the public repository still had "check the module path", and the desktop module path derives from it; a change of the root module path renames `desktop/go.mod` with it.

**P2. The client core is the non-interactive form of each flow.** ADR-0030 D4 already guarantees that every command works without questions when its input is complete. `internal/client` holds exactly that form: a function takes a struct with the complete input and a reporter, and returns a typed result or an `ops.Error`. Questions stay in `cmd/smith` (ask, then call the core); the desktop application collects the same input in a form. The core never prompts and never writes to a stream.

**P3. Progress goes through one `Reporter` interface.** Steps, notes, warnings and daemon `progress` messages reach the caller as events. The CLI renders them with the existing UI; the desktop application forwards them to the frontend. The event set starts from what the `--ui-events` stream already carries (ADR-0020 §9); the inventory in slice C0 confirms whether it is enough.

**P4. Vertical slices.** The extraction is not done as one block before the application. Each application slice is preceded by the extraction it needs, so the first window with real data appears after two slices and every extraction is exercised by two front ends at once.

**P5. The Go side polls, the frontend listens.** The polling intervals, the backoff when `smithd` is unreachable and the pause when the window is hidden (ADR-0031 D4) live in Go, in one place. The frontend receives snapshots as events and holds no timers of its own.

**P6. The frontend sees its own types, not `controlapi` types.** The Go services of the application return structs written for the screens. That keeps secrets out by construction (a type without a secret field cannot leak one) and keeps the frontend stable when a control method gains a field.

**P7. The desktop module is checked separately.** `go build ./...`, `task lint`, `task test` and `task vuln` at the repository root do not descend into a nested module, so they stay as they are. The desktop module gets its own tasks and its own CI job; the git hooks run them only when files under `desktop/` changed.

**P8. Pins.** Wails is an exact version in `desktop/go.mod`; the `wails3` command and Node.js are pinned in `mise.toml`; npm dependencies are installed with `npm ci` from a committed lockfile. A Wails bump is its own pull request with the manual pass of section 6 repeated.

**P9. The frontend stack is ADR-0041 D7.** React, TypeScript, Vite, TanStack Router, Query and Table (major 9), shadcn/ui, Tailwind. The route tree is written in code, in one file, as data: no file-based or path-based route generation and no router plugin in the Vite configuration (the operator's explicit requirement of 26 November 2026).

**P10. The core has its own view of the daemon's results.** The result types of the sandbox methods (`sandbox.SandboxInfo`, `sandbox.Summary`, `sandbox.SandboxStats`) live in `internal/sandbox`, the service package, and nest types of `internal/store` and `internal/backend`. `internal/sandbox` links the supervisor, the store and the backends and does not build for Windows, so the core cannot import it (the spike finding behind slice C1). `internal/client` therefore declares view types for the same JSON, with the fields a front end shows (`internal/client/views.go`), and a test compares every view with the daemon's type by JSON name and kind, so a renamed field fails a test and not a window. The CLI, which is built with the daemon's types anyway, decodes into them through the `...Into` form of the same core function. Types of `internal/controlapi`, which is a leaf package, are used as they are. Moving the wire types out of the service packages into a leaf package would remove the duplication; it touches the store and every caller and is not part of this work.

**P11. The tests of the core run against a shared harness.** `internal/daemontest` runs `smithd` in-process over the `fake` backend, as the `cmd/smith` tests do in their own test files, as a package the core's tests and the nested desktop module can import. The `cmd/smith` tests keep their own harness. Unit tests of code that moves into the core move with it (the session tests of `cmd/smith/client_test.go` moved in slice C1); the command-level tests stay where they are and stay unchanged.

## 3. Layout

```
internal/client/          the client core (root module)
  session.go              target (local socket or remote), dial, call, version skew
  reporter.go             Reporter interface and event types
  views.go                the core's view types of the daemon's results (P10)
  reads.go, ...           one file per group of flows
internal/daemontest/      smithd in-process over the fake backend, for tests (P11)
desktop/                  module github.com/darkodemic/smith/desktop
  go.mod                  requires the root module (replace => ../), Wails pinned, wails3 as a tool
  main.go                 application, window, content security policy, service registration
  selftest.go             the self-test in the real webview and the start options
  services/               Go services bound to the frontend: screen types, the poller, cleaning of untrusted text
  frontend/
    package.json, package-lock.json, vite.config.ts, tsconfig.json, eslint.config.js
    src/api/              SmithAPI interface; wails.ts over the generated bindings; fake.ts
    src/routes.tsx        the route tree, defined in code (P9)
    src/navigation.ts     the sidebar, as data
    src/screens/          one directory per screen
    src/components/       page frame, state, untrusted text, problem note, meter; ui/ holds the primitives
    src/index.css         the design tokens of both themes
```

The generated TypeScript bindings (`desktop/frontend/bindings/`) and the frontend build (`desktop/frontend/dist/`) are not committed; `task desktop-bindings` and `task desktop-frontend` produce them. `cmd/smith` keeps its file names; each file shrinks to the cobra definition, the questions and the rendering.

## 4. Slices

Each slice is one or more commits of the one pull request (P1), reviewed by a subagent before the next slice starts. "C" slices change the root module and leave the CLI's behaviour and the cheatsheet untouched; "D" slices change only `desktop/` and the build files.

| Slice | Delivers | Done when |
| --- | --- | --- |
| **S. Spike** (throwaway) | answers to the questions of ADR-0041 D9 | `docs/observations/desktop-spike.md` records each answer with the command and the output; the first three questions pass, or the fallback of ADR-0041 D9 is proposed |
| **C0. Inventory** | a table in this document: every file of the areas in section 1, split into flow, questions and rendering, with the `app` fields each flow reads | the table is complete and the slices C1 to C7 are confirmed or corrected against it |
| **C1. Session and reporter** | `internal/client`: `Session`, `Reporter`; `app.connect` becomes a thin wrapper. The package does not import `internal/daemon` (spike finding: it pulls `internal/sessioninit` and other server-only code into the client); the socket path helper moves to a package without server code | all `cmd/smith` tests pass unchanged; `GOOS=darwin` still builds; a CI check lists the imports of `internal/client` and fails on a server-only package |
| **C2. Sandbox reads** | list, inspect, stats, logs, system info, image status, usage as core functions | as C1 |
| **D1. Application skeleton, read-only** | `desktop/` module, window, the visual design of the application (layout, type, colour, the component set; shown to the operator before the screens are built out), Sandboxes and Host screens, polling, the unreachable state, `SmithAPI` with the fake; tasks, CI job, hooks | DSK01 to DSK05 pass on the reference host |
| **C3. Lifecycle and machine sync** | start, stop, pause, unpause, destroy, upgrade, agent stop, resume and switch, with the machine sync, in the core | as C1 |
| **D2. Actions** | actions on the Sandboxes screen with progress, native confirmation for destroy | DSK06 to DSK08 |
| **C4. Projects, C5. Auth profiles and login, C6. Agent setup, C7. Access and remotes** | the configuration flows in the core | as C1, each |
| **D3. Configuration screens** | Projects, Auth profiles, Agent setup, Access, Remotes | DSK09 to DSK14 |
| **C8. Create and `up`** | create and `up` with a repository or a local folder in the core | as C1 |
| **D4. Create a sandbox** | the create form | DSK15 |
| **D5. Package** | a third nfpm package `smith-desktop` (ADR-0017 D9), desktop entry, icon | DSK16; install and removal on the reference host |
| **D6. macOS, D7. Windows** | builds, signing, a pass as a client of a remote | DSK17, DSK18; D6 needs issue #7 closed, D7 needs the Windows build of the client packages, which is its own slice before it |

Order: S, then C0, C1, C2, D1, C3, D2, C4 to C7 with D3 interleaved per screen, C8, D4, D5, D6, D7.

### The spike in steps

1. Worktree `.worktrees/desktop-spike`, branch `spike/desktop`; never merged.
2. The operator installs `webkitgtk-6.0` from the Arch repository on the reference host (one package from an official repository; the spike does not change the host otherwise).
3. Node.js and `wails3` pinned in the worktree's `mise.toml`.
4. A nested module `desktop/` that imports one package from `internal/`: does the Go toolchain allow it.
5. A Wails window with a React table of sandboxes read through `control.Client` from the daemon of the reference host, read-only. Run under Wayland and under X11.
6. xterm.js in the same window with a local shell: a long scrolling output, resize, copy.
7. Package search for `webkitgtk-6.0` on the tier 1 and tier 2 distributions of ADR-0017 D7; check that the CI runner image has the development package.
8. The Windows binary, cross-compiled, started on a Windows machine; the macOS build on a Mac. These two need the operator's machines and may be reported as not done without failing the spike.
9. Read what the Wails packaging and updater generate; note what conflicts with ADR-0017.
10. Routing: a route opened directly and after a reload, with hash and with browser history, to learn what the asset server does with an unknown path.
11. The CSS that Tailwind emits in WebKitGTK on the reference host, and the minimum browser versions Tailwind documents.

### C0: what the inventory says

The inventory was a working record and is not in this repository. It covered 39 files, 13,857 lines, one row per file with its commands, daemon methods, local work, questions and the `app` state it reads, followed by the cross-cutting helpers, the client-side state files, the path of every secret and a list of surprises. By extraction difficulty the files split into 17 low, 12 medium and 10 high. What follows from it:

| Finding | Consequence for the slices |
| --- | --- |
| The reads are one daemon call each; the rest of those files is rendering | C2 as planned: one core function per read |
| A lifecycle command is not one call. Before a stop the CLI compares the local folders of `smith up` with the sandbox over ssh and records the result (`checkBeforeStop`), which the purge guard relies on; before a start or resume it publishes the agent setups in mode `sync` (`checkSyncSetups`); afterwards it syncs the Herdr and herdr-core machines and rewrites the managed ssh configuration (`syncHerdr`). All three never fail the command | C3 moves the three side flows with the call, or a desktop "Stop" silently skips bookkeeping the CLI does. Until a side flow is in the core, the application does not offer the action that needs it (see "Not in the first version") |
| Questions sit between daemon calls (destroy with purge, the `--all` forms, `setup push`, `auth add` for a gateway, `project auth allow`, `init`) | the core form of such a flow is two functions: one that reads the plan or the options, one that applies with the answers. The CLI asks in between, the application shows a dialog in between |
| About fifteen package-level test seams (`herdrMachinesCLI`, `herdrCoreCLI`, `newGitForgeVerifier`, `browserOpener`, `promptSecret`, ...) and four on `app` (`execFn`, `gitFn`, `sshRunFn`, `sftpFn`) | a flow that moves takes them as fields of an environment value the caller builds; `cmd/smith` builds it from its package variables, so its tests keep working unchanged |
| Implicit process state: the working directory behind every project context and bare sandbox number, `a.remote` (mutated by `remote sync`), one idempotency key per process (`uuid:method`) | core inputs name the remote, the project and the directory explicitly; a long-lived front end opens one session per action, because a repeated method on one session is the same request to the daemon |
| Several flows own the terminal: `up` and `attach` end in `execve` of herdr, ssh or hc; `claude auth login` and `codex login` run as interactive children | not core flows. They stay in `cmd/smith`; the application gets a terminal of its own only with ADR-0041 D8 |
| The client talks to third parties itself: git-forge token verification and signing-key registration, the MCP OAuth flow with a loopback listener, `image import --from-docker` | the MCP OAuth flow and the image import stay in `cmd/smith`. The git-forge flow is in the core since 27 November 2026 (`internal/client/forge.go`, on `internal/gitforge`, which no longer links the host's network code); the CLI still runs its own copy of the orchestration, to be moved onto the core in a slice of its own |
| No daemon result these files use carries secret material; secrets travel only towards the daemon (`AuthAddParams.Secret`, `AuthImportParams.Secret`, `SetupSecretParams.Value`, the OAuth tokens of `SetupOAuthParams`) | P6 holds without filtering: the screen types simply have no field for them; the write path of a secret is a binding that takes the value and returns only the profile view |

**Not in the first version of the application,** and therefore not moved into the core by this work: the local-folder transfer of `smith up` and `smith fetch`, the guided `smith init`, the browser logins of the subscription profiles (the application adds key and token profiles; a subscription login is made with the CLI and then shows up in the list), the MCP OAuth login of an agent setup, `setup push` from local manifests, image import and refresh, the `--all` forms. Each of them keeps working in the CLI as it does today.

## 5. The frontend interface

`SmithAPI` (`desktop/frontend/src/api/index.ts`) is the only thing the screens import to reach the Go side. Its shape after D1:

```ts
interface SmithAPI {
  snapshot(): Promise<FleetSnapshot>;                          // the last snapshot, for the first paint
  onSnapshot(cb: (s: FleetSnapshot) => void): Unsubscribe;     // pushed by the Go poller
  refresh(): Promise<void>;                                    // asks the poller for a snapshot now
  inspect(sandbox: string): Promise<SandboxDetails>;
  logs(sandbox: string): Promise<SandboxLogs>;
  host(): Promise<HostInfo>;
  run(action: Action, onProgress: (p: Progress) => void): Promise<ActionResult>;   // D2
  purgePlan(sandbox: string): Promise<PurgePlan>;                                 // D2
  projects: ProjectsAPI;    // D3: list, add, setDefaults, addRepo, removeRepo, allow, revoke
  profiles: ProfilesAPI;    // D3: kinds, list, gatewayModels, add, setEnabled, setDefault, remove
  setups: SetupsAPI;        // D3: list, setDefault, bind, secrets, setSecret, removeSecret
  access: AccessAPI;        // D3: keys, add, revoke
  remotes: RemotesAPI;      // D3: list, add, use, remove, sync
}
```

A snapshot carries the target (local or the remote's name, reachable, the daemon's version, the reason when it is unreachable), the rows, whether they are stale, and the moment it was made; the screens show every relative time against that moment and read no clock. The types are the screen types of the Go package `services`, as the bindings generator writes them. Every call rejects with an `ApiError` that carries the category, the message and the remediation of the `ops.Error` behind it.

Two implementations: `wails.ts` over the generated bindings, and `fake.ts` with fixed data, including hostile strings (markup, an event handler, very long names) so that the untrusted-text rule of ADR-0041 D6 is exercised in every screen test. Escape sequences are not in the fake data: the Go side removes them before a string reaches the window, and its own test covers that.

## 6. Tests

- **Core (`internal/client`):** Go tests against the daemon with the `fake` backend, the way the `cmd/smith` tests run today. The existing command tests stay as the regression net.
- **Go services (`desktop/services`):** tests of the screen types and the poller against the same daemon; a test that no screen type has a field that carries a secret.
- **Frontend:** `tsc`, a linter with the rule that forbids raw HTML insertion, component and screen tests against `fake.ts`. They run in Node.js, not in a webview.
- **In the webview:** the self-test (`task desktop-selftest`): the real binary opens its page, the page walks the screens and reports what it sees to the process, which prints it. It runs unattended, also inside a headless compositor, and asserts nothing itself; what it printed was recorded per slice in a working record that is not in this repository. On top of it a manual pass on the reference host per release and per Wails bump, recorded like the other host passes.
- **Acceptance range DSK,** registered in `internal/acceptance/matrix.yaml` with its own scope `desktop`, outside the v1 gate:

| ID | Checks |
| --- | --- |
| DSK01 | the application starts on the reference host and shows the fleet of the local daemon |
| DSK02 | the same against a registered remote; the header names the remote |
| DSK03 | `smithd` stopped: the unreachable state, stale data marked, recovery without a restart |
| DSK04 | a sandbox name and a log line with markup and escape sequences are shown as text |
| DSK05 | the Host screen: versions, image and refresh state, configuration read-only |
| DSK06 | start, stop, pause and unpause with progress; the state matches `smith list` |
| DSK07 | destroy asks in a native dialog and needs the name typed |
| DSK08 | after an action the Herdr or herdr-core machine list matches what the CLI would leave |
| DSK09 | Projects: add, repositories, grants, defaults; `smith project show` agrees |
| DSK10 | Auth profiles: add a key profile; the key is never shown again and is absent from the frontend state |
| DSK11 | Auth profiles: subscription login opens the system browser and ends with a usable profile |
| DSK12 | Agent setup: list, bind, a secret set write-only |
| DSK13 | Access: add and revoke a key |
| DSK14 | Remotes: add, sync, switch the current remote; the fleet follows |
| DSK15 | create a sandbox for a project; it appears and starts |
| DSK16 | install and removal of the `smith-desktop` package; `smith` and `smithd` unaffected |
| DSK17 | macOS as a client of a remote: DSK02, DSK06, DSK10 |
| DSK18 | Windows as a client of a remote: DSK02, DSK06, DSK10 |
| DSK19 | Auth profiles: a git-forge profile from a token created on the forge's page; the token is checked, never shown again, and the profile is granted to a project after a native confirmation; `smith auth inspect` and `smith project show` agree |
| DSK20 | Auth profiles, upkeep: the checks of a profile and the probe of a gateway, a rename, a new key, a second route for a gateway (asked about natively), and for a git-forge profile a new token, a changed commit identity and a removed and remade signing key; `smith auth inspect` agrees after each |
| DSK21 | Export and import: a stopped sandbox exported to a file chosen in the save dialog (asked natively, an existing file never replaced), the archive imported under a new name into a project (the question names the archive's sandbox, its agent and whether the project is registered); `smith inspect` of the new sandbox agrees, and a large archive (hundreds of MiB) shows its progress |
| DSK22 | Commit signing in a sandbox (ADR-0035 D6): a sandbox of a project that grants a git-forge profile with a signing key shows, on its Workspace tab, the host, the profile, the identity and the key, "at the start" while it does not run and "signed" once started; a commit pushed from it shows as verified on the forge; after the key is removed in the application the running sandbox shows "not signed"; a sandbox on an image from before commit signing shows "not signed" with the way out, and its start says so; `smith inspect` agrees each time |

## 7. Risks

- **The extraction is larger than the table suggests.** The `app` struct is shared state, and flows reach into it for flags, the project context and test seams. Mitigation: C0 before any code, and C1 small enough to show the pattern before the rest is sized.
- **Two front ends drift.** A flow fixed in the CLI but not in the core, or the reverse. Mitigation: after its slice a flow exists only in the core; `cmd/smith` holds no second copy.
- **Other branches work in `cmd/smith` meanwhile.** Mitigation: one area per pull request, merged quickly; a C slice takes `origin/main` right before review.
- **WebKitGTK behaves differently per distribution.** Mitigation: the spike on the reference host first, the manual pass per tier 1 distribution at D5.
- **The Node.js toolchain.** A new dependency tree to pin and scan. Mitigation: P8, an audit step in the desktop CI job, as few runtime dependencies as the screens allow.
- **Wails moves weekly.** Mitigation: the exact pin and a bump only as a deliberate pull request.

## 8. What the operator has to do or decide

- Answer the open questions of ADR-0041 section 8 (module layout, first slice, the name, host configuration, platform order, the TUI) before D1; until then the work follows the recommendations.
- For the spike: install `webkitgtk-6.0` on the reference host; lend a Mac and a Windows machine for step 8, or accept those two rows as not done.

## 9. Where we are and what is next

- 26 November 2026: plan written and approved; slice S ran in its own worktree (`.worktrees/desktop-spike`, branch `spike/desktop`, not merged). Results: `docs/observations/desktop-spike.md`. What the spike changed in this plan: hash history for the router (ADR-0041 D7), the import rule of C1, and TanStack Table at major 9.
- 26 November 2026, night: the GTK 4 runs pass after the operator installed `webkitgtk-6.0`; the operator looked at the window and asked for a proper design, which is work of slice D1 (the spike page had none). The Windows and macOS runs move to D6 and D7.
- 26 November 2026, late night: the operator lifted the wait for the public release (P1). Done since, each reviewed by a subagent before the next: **C0** (the inventory, conclusions in section 4), **C1** (session and reporter in `internal/client`), **C2** (the reads, the view types of P10, `internal/daemontest`), **D1** (the `desktop/` module: services with the poller, the design, the Sandboxes, Sandbox and Host screens, `SmithAPI` with the fake, tasks, the CI job, the git hooks, the DSK range in the acceptance matrix). What was checked and how was recorded per slice in a working record that is not in this repository. The review of C1 and C2 found one defect, a connection closed as stale under a call still in flight when a session is used from several goroutines; fixed with a test.
- The design of D1 was built without showing it to the operator first, against the wording of the D1 row, because the operator asked for the whole work unattended. It is the first thing for the operator to look at (`task desktop-demo`, screenshots in the checks document).
- **C3** (lifecycle and machine sync): the machine sync of ADR-0028 and ADR-0038 D8 and the managed ssh_config moved out of `cmd/smith` into `internal/client/machines`, a package of its own beside the core, because the helper packages it drives (`internal/herdrmachines`, `internal/hcmachines`) are written for Unix and link more than a Windows client may; `internal/client` itself stays buildable for every client platform. The sync is split into a local preparation and a run against the daemon, so the CLI keeps the order of its refusals. `internal/client` has the lifecycle step (`RunLifecycle` with hooks for the two side flows that stay with the front end), the words and the timeout of every lifecycle method, the reason of an unclean stop, the purge plan and destroy, upgrade and the agent switch. All command tests of `cmd/smith` pass unchanged. Two things of the C3 row were not done and are recorded here instead of being claimed:
  - The CLI still renders the lifecycle step itself (`runLifecycle` with its single and bulk endings) instead of through the `Reporter`; it shares the call's words, timeout and unclean-stop reason with the core. Moving its step rendering onto the `Reporter` is a change of `internal/cliout/ui` call sites across the bulk commands and is left for a slice of its own.
  - The two side flows that work on this device stay in `cmd/smith` as hooks: the comparison of a local folder with its sandbox before a stop (`checkBeforeStop`, `internal/localrepo`) and the publishing of agent setups in mode `sync` before a start (`checkSyncSetups`, `internal/agentsetup/collect`). The application does not run them. Consequence for D2: it refuses to stop or purge a sandbox that `smith up` created from a local folder on this device and names the CLI command instead, and a start from the application uses the agent setup as last published.
- The reviews of D1 and of C3 came back while D2 was being built. D1: no way for untrusted text to become markup, no secret field, no listener; one serious defect (a remote would have flapped, because a transport ended with the context of the call that dialed it) and a dozen smaller ones, each listed with its fix in the checks document. C3: no change of the CLI's behaviour; the comments of the herdr-core half had lost reasons in the move, and `Destroy` had folded "purge" into "has a confirmation", which could have turned a purge without one into a destroy that reports success; both fixed.
- **D2** (actions): the `Actions` service (lifecycle actions through the core's `RunLifecycle`, the machine sync afterwards, remove and delete behind a native confirmation, progress as events, one action per sandbox at a time), `SmithAPI.run` and `purgePlan`, the action controls in the fleet table and on the sandbox screen, the activity list. A delete is asked about twice on purpose: the page has the name typed, as the CLI does, and the Go side then asks in a native dialog with the plan it read itself. The services package also builds for Windows now (the machine sync and the local-folder guard are in a Unix-only file with a stub beside it), which is the first half of what D7 needs.
- **C4 to C7** (configuration flows): `internal/client` has functions and view types for projects (list, show, add, set, repositories, grants), auth profiles (list, defaults, add from a key or a token, the models a gateway offers, enable, disable, remove), agent setups (list, default, bind, secrets) and device keys, and the registry of remotes with the host pin of a sync. The CLI's reads of the same data go through them. Its changes in these areas stay where they are: each is one call whose result the CLI renders in a shape the core's typed functions do not return, and the guided flows around them (`auth add` with its kinds, `project set` with its questions) are the CLI's own; this is the part of "a flow exists only in the core" that C4 to C7 did not reach, and the reason is that there is no second copy of logic to remove, only of a call.
- **D3** (configuration screens): Projects, Auth profiles, Agent setup, Access and Remotes, each with its service, its part of `SmithAPI`, its fake and its tests. Removing a profile, revoking a key and forgetting a remote are confirmed in a native dialog. A credential goes in through a form and nothing returns one.
- The review of D2 found no way for the page to reach a destroy without the native confirmation, and four defects of medium weight, fixed with tests: a cancelled call over SSH waited for ssh (a regression of the fix for the flapping remote), the guard for sandboxes from a local folder let a purge through when its record file could not be read, confirmations could stack, and an action went to whatever daemon was in effect at that instant rather than the one on the screen. The checks document lists them.
- **C8 and D4** (create): `internal/client` has the create flow (`NewSandbox` with the fields a form fills and none of the request's dangerous ones, `CreateSandbox` as a create step and an optional start step, the person's git identity as git resolves it); the CLI's create step shares its words, its call and the identity lookup. The application has a "New sandbox" form. The transfer of a local folder (`smith up` in a bound folder) stays in the CLI, as decided after C0.
- **D5** (package): `smith-desktop` is a third nfpm recipe generated from `internal/packaging`, with a desktop entry, an icon and a license document of its own (Go modules and npm packages); `task desktop-packages` builds the Arch package, the deb and the Fedora rpm. It is apart from `task packages`, depends on GTK 4 and WebKitGTK 6.0 only, and has no rpm for openSUSE or the RHEL family, whose library names were not verified. The packages were built and their contents checked on the reference host; installing one (DSK16) is left to the operator, because it changes the host.
- The reviews of D3 and D4 came back after D5. D4: the form sent the person's git identity without showing it, and a create whose start failed read as a failed create; both fixed, with the smaller ones. D3, reviewed as security-relevant: the Access screen showed every key as reaching no sandbox (a wrong word for the scope, shared by the test double), a revoke closed other devices' connections unasked, three calls that widen access had no native confirmation (registering a key, going to a workstation, deleting a stored secret), the defaults form rounded and re-sent values the person had not touched, and the core's host pin let an empty or a made-up workstation identity through. All fixed; the checks document has the table.
- **D6 and D7** (macOS, Windows), as far as a Linux machine goes: `task desktop-cross`, also a step of the CI job, compiles the client core and the services for both, builds the Windows application as a binary and compiles the macOS one under Wails' `purego` tag. On a device that cannot run smithd, the application says that it is a client and points at Remotes. Nothing was run on either platform; bundles, icons, signing, installers and the runs behind DSK17 and DSK18 need the machines, and the checks document lists each.
- **After the operator's first look (27 November 2026).** The demo shows plain made-up data (the hostile strings of the screen tests stay in the tests, and `SMITH_DESKTOP_DEMO=hostile` shows them in the real webview), and text can be selected in the whole window. On the operator's word ("add it here too") the application got **git-forge profiles**: the core has the flow without prompts (`PlanForge`, `CheckForgeToken`, `ForgeExpiry`, `AddForgeProfile`, `RegisterForgeKey`), the Auth profiles screen a form in two steps (describe the token, then paste it; the forge's page is opened by the Go side from the description, never from an address the window names), the details of a profile with the signing key to add by hand, and the Projects screen grants such a profile after a native confirmation that says the token is staged into running sandboxes at once. Acceptance entry DSK19. Repositories taken from local clones (`--repos-from-path`) stay with the CLI. What followed was the second round, thirteen slices E1 to E13 of which all but the terminal view (E12) are built; its plan was a working record that is not in this repository, and ADR-0041 records what it changed in the decisions (amendments to D1 and D6).
- Next, for the operator: look at the design (`task desktop-demo`), run the manual entries (DSK07 and the other native dialogs, DSK15, DSK16), and decide on a Mac and a Windows machine for D6 and D7. Next in code, each a slice of its own: the CLI's lifecycle rendering on the `Reporter` (left from C3), the transfer of a local folder in the application, and the browser logins.
