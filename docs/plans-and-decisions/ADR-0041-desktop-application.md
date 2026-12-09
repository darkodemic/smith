# ADR-0041: Smith desktop application: technology and architecture

Status: PROPOSED and implemented for Linux on the operator's word, awaiting the operator's review (26 November 2026). The operator chose Wails v3 (question 1), a separate optional application and the frontend stack of D7 (question 2), and the spike confirmed the shell on Linux (`docs/observations/desktop-spike.md`). The same night the operator lifted the wait for the public release and asked for the whole implementation in one pull request: the client core (`internal/client`), the application (`desktop/`) with its eight screens and the `smith-desktop` package are built and checked slice by slice. Questions 3, 4, 6, 7 and 8 were not answered; the implementation follows the recommendation of each, and section 8 says so per question. Not done: any run on macOS or Windows (the application compiles for both), the acceptance entries that need a person (native dialogs, the installed package, the design), and what D1 lists as not in the first version. The plan is `2026-11-26-desktop-application-implementation.md` | Date: 26 November 2026 | Last amended: 27 November 2026 (see Amendments) | Related: ADR-0031 (`smith tui`, proposed and postponed; the same control API, the same polling, the same sanitization rule), ADR-0033 (default remote on a device: the channel a laptop uses today), ADR-0037 (VM backend), ADR-0017 (packaging: nfpm packages, GitHub Releases, tiers of distributions), ADR-0020 §9 (the `--ui-events` stream of the install root step), ADR-0011 (secrets never leave the daemon), handover (chapters on CLI output and terminal sanitization), the move to the public repository, GitHub issue #7 (Darwin client), the release pipeline (ADR-0042), `internal/control/protocol.go`, `internal/controlapi/api.go`, `internal/remote/transport.go`, `cmd/smith`

## 1. Context

On 26 November 2026 the operator asked for a desktop application for Smith: "a desktop application that lets people use Smith more easily, or at the very least configure it. It does not have to offer a terminal view of the machine right away, but configuration, a view of all boxes, creating profiles, settings and so on". Two constraints came with it: the technology has to be cross-platform, "since the later goal is for this to run on Windows and on Mac too, not only on Linux; with the VM backend we can make the Windows and macOS ports relatively easily", and the implementation starts "later, once we go public". This document is the research and the proposal; the operator reviews it before anything is built.

### What the application attaches to (`origin/main`, measured 26 November 2026)

- **One control channel.** `smith` talks to `smithd` with newline-delimited JSON requests and responses (`internal/control/protocol.go`, protocol version 1): over a Unix socket authorized by `SO_PEERCRED` and the group `smith-control`, or over the stdio of the system `ssh` binary to the forced command `smith-control-stdio` on a registered remote (`internal/remote/transport.go`, ADR-0033). A response is `progress`, `result` or `error`. There is no HTTP API and no listening TCP port.
- **The API covers what the application has to show and change.** `internal/controlapi/api.go` has about 90 methods: `sandbox.*` (list, inspect, lifecycle, logs, upgrade), `system.info|stats|gc`, `auth.*` (profiles, routes, defaults, usage), `project.*` (repositories, grants, defaults), `setup.*` (agent setup revisions, secrets, OAuth), `access.key.*`, `image.status`, `image.refresh.status`, `egress.log`.
- **The client logic lives in `package main`.** `cmd/smith` has 22,028 lines in 64 files without tests. Besides the command definitions it holds the client flows: the browser login for subscriptions, the local repository transfer of `smith up`, `fetch`, `put` and `get` over SFTP, the reconciliation of Herdr and herdr-core machines, the SSH aliases, the remotes file, the project context. Nothing outside `cmd/smith` can import it.
- **Client builds per OS.** `GOOS=darwin GOARCH=arm64 go build ./cmd/smith` passes (since 23 November 2026; never run on a Mac, issue #7). `GOOS=windows GOARCH=amd64 go build ./cmd/smith` fails in `internal/quietrun` (`Setsid`, `syscall.Kill`), `internal/filelock` (`unix.Flock`), `internal/auth/secrets` (`syscall.Stat_t`, `O_NOFOLLOW`) and `internal/securedir`.
- **The module graph.** Smith has 105 modules in its graph; the development build of `smith` is 31.2 MB.
- **Host configuration is a root-owned file.** `/etc/smith/config.yaml` is `root:root 0644` and is written by `smith install` (ADR-0034). No control method changes it, and in remote mode the client does not read it.

### What the daemon does not give yet

| Gap | Effect on the application | Where it is already recorded |
| --- | --- | --- |
| No `watch` or `subscribe` method | the application polls, like the TUI proposal | ADR-0031 D4 (`system.watch` as a later addition; the protocol allows it without a change) |
| `operation.get` only, no operation list | the application shows only the operations it started itself | ADR-0031 section 1 |
| `sandbox.logs` is bounded, no `follow` | the log view refreshes | ADR-0031 section 1 |
| No method that changes the host configuration | host settings are read-only in the application until a separate decision (D1, question 6) | this document |

### Candidates (state on 26 November 2026)

Versions of Go modules come from the Go module proxy (`go list -m -json MODULE@latest`), the others from the projects' own release pages; the sources are in section 10.

| Candidate | Newest release | UI is written in | Rendering engine | Notes |
| --- | --- | --- | --- | --- |
| **Wails v3** | v3.1.0, 1 November 2026; v3.0.0, the first stable v3, 26 October 2026 | web (HTML, CSS, TypeScript), backend in Go in the same process | system webview: WebView2 on Windows, WKWebView on macOS, WebKitGTK on Linux | MIT. Requires Go 1.26 or newer. Weekly releases: "minor version numbers advance with time, not with features". Release notes of v3.0.0: in-app updater, server builds (the same application as an HTTP server without a window), packaging to NSIS, MSIX, DMG, AppImage, deb, rpm and Arch packages; one published advisory (GHSA-2p5f-2gx8-mh8m) is "only partly fixed". v2.17.1 (1 November 2026) is still maintained |
| **Tauri 2** | `tauri` v2.12.7, 18 November 2026; 2.12 announced 26 September 2026 | web, backend in Rust | the same system webviews; on Linux `webkit2gtk-4.1` (GTK 3) | MIT or Apache-2.0. Rust 1.90 or newer. An external binary ships as a "sidecar" (`bundle.externalBin`, one file per target triple). The updater needs its own signing key and on Linux updates only an AppImage |
| **Electron** | 45.5.0, 24 November 2026 (Chromium 156, Node.js 24) | web, backend in Node.js | bundled Chromium | MIT. "The latest three stable major versions are supported"; a new major every 8 weeks, so a release line is supported for about half a year. Podman Desktop (`electron` 45.4.1 in its `package.json`) and Rancher Desktop ("an Electron application that is mainly written in TypeScript", with the Go CLI `rdctl` next to it) use it |
| **Flutter desktop** | 3.50.0 (from the release notes page as updated on 23 November 2026; the date of the release was not on the page) | Dart | own renderer | BSD-3-Clause. The Multipass GUI is a Flutter project (`src/client/gui` with `pubspec.yaml` and an `ffi` directory) |
| **Fyne** | v2.8.3, 20 November 2026 | Go | own renderer on OpenGL | BSD-3-Clause. No web stack at all |
| **Gio** | v0.10.3, 28 September 2026 | Go | own renderer, immediate mode | MIT or Unlicense. Still 0.x |
| **Qt through miqt** | v0.15.0, 9 October 2026 | Go bindings over C++ Qt | Qt | 0.x bindings, cgo, Qt libraries to ship or depend on |
| **A local web UI served by `smith`** | no dependency | web | the operator's browser | The Syncthing model. Needs a listening loopback port in front of the control channel |

### Measurements on the reference host (26 November 2026)

A minimal Wails v3.1.0 program (one empty window) in an empty module, built with `-trimpath -ldflags "-s -w"`:

| Build | Result |
| --- | --- |
| modules in the graph | 147 (Smith itself: 105) |
| `GOOS=windows GOARCH=amd64 CGO_ENABLED=0` from Linux | builds, 12.5 MB |
| `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0` from Linux | refused by a build guard; with `-tags purego` (the experimental cgo-free backend added in v3.1.0) builds, 11.2 MB; not run |
| Linux, default | needs `gtk4` and `webkitgtk-6.0` through pkg-config; the reference host has `gtk4` 4.24.1 but not `webkitgtk-6.0`, so the build fails |
| Linux, `-tags gtk3` | builds against `gtk+-3.0` and `webkit2gtk-4.1` (2.54.3 on the host), 12.2 MB. The v3.0.0 notes say the GTK 3 stack "is still available with -tags gtk3 until v3.1"; v3.1.0 still has it |

None of these binaries was started; whether a window renders and behaves is the spike's job (D9).

### The Linux webview

WebKitGTK ships three API versions. `webkit2gtk-4.0` (GTK 3, libsoup 2) was announced for removal with WebKitGTK 2.52 (announcement of 7 October 2025); `webkit2gtk-4.1` is the GTK 3 API that Tauri 2 builds against; `webkitgtk-6.0` is the GTK 4 API that Wails v3 uses by default. No removal date for 4.1 was found. Which of the tier 1 and tier 2 distributions of ADR-0017 D7 package `webkitgtk-6.0` was not checked; that is a spike item.

## 2. Comparison

What decides is how much of Smith the application can reuse, who is responsible for the browser engine, and how many toolchains the repository gains.

| Criterion | Wails v3 | Tauri 2 | Electron | Flutter | Fyne or Gio |
| --- | --- | --- | --- | --- | --- |
| Smith's Go client code | linked in process | separate Go process (sidecar) behind Rust glue | separate Go process behind Node.js | separate Go process or FFI | linked in process |
| Languages in the repository afterwards | Go, TypeScript | Go, TypeScript, Rust | Go, TypeScript (Node.js main process) | Go, Dart | Go |
| Who patches the rendering engine | the OS or the distribution | the OS or the distribution | Smith, by following Electron majors | Flutter releases | not a browser engine |
| Same rendering on every OS | no (three engines) | no (three engines) | yes | yes | yes |
| Linux dependency | `gtk4`, `webkitgtk-6.0` from the distribution | `webkit2gtk-4.1` from the distribution | none, Chromium is in the package | GTK | OpenGL |
| A terminal view later | xterm.js (6.0.0) in the webview; rendering in WebKitGTK to be checked | the same | xterm.js on Chromium, the common case | a Dart terminal widget, not checked | no widget of comparable maturity found |
| Maturity | v3 stable for one month, weekly releases, small project | v2 at its twelfth minor release, 113k stars | the default of this product category | stable; desktop is not Flutter's main target | Fyne stable 2.x, Gio 0.x |
| Cross-compiling from Linux | Windows yes (measured); macOS needs a Mac or the experimental backend | per-OS runners | per-OS runners for packaging | per-OS runners | cgo and OpenGL per OS |
| Main risk | youth of v3 and the pace of its releases | a third language for glue only | a browser to keep current, a Node.js process with full rights | Go code is out of process, another UI language | UI quality for forms, tables and a terminal; no reuse of web components |

## 3. Decision

### D1. What the application is and what it is not

`smith-desktop` is a graphical client of the same control API as the CLI, with the same rights: membership in `smith-control` on the host, or a registered remote. It adds no privilege and no second way into the daemon.

First version, in the operator's words "configuration, a view of all boxes, creating profiles, settings":

| Screen | Shows and changes | Control methods |
| --- | --- | --- |
| Sandboxes | the fleet by project, state, agent, profile, resources, older-image marker; details; start, stop, pause, destroy, upgrade; create (`up`) | `sandbox.*`, `system.stats`, `agent.*` |
| Projects | repositories, grants, defaults | `project.*` |
| Auth profiles | list, add (key, gateway, subscription login), routes, enable and disable, check, usage | `auth.*` |
| Agent setup | revisions, bindings, secrets (write-only), OAuth entries | `setup.*` |
| Access | SSH keys and their scopes | `access.key.*` |
| Devices and remotes | the remotes of this device, the current one, sync | the client's `remotes.yaml` (ADR-0033) |
| Host | versions, image and refresh state, the host configuration read-only | `system.info`, `image.status`, `image.refresh.status` |

It is not a replacement for the CLI: every action exists as a command, scripts stay on commands and `--json`. It does not install or uninstall Smith and does not edit `/etc/smith/config.yaml` in the first version; a host change stays `smith install` in a terminal (question 6). It has no terminal view in the first version; the choice of technology must not block one (D8).

### D2. The shell is Wails v3, the interface is a web frontend

The application is a Go program built with Wails v3 that shows a web frontend in the system webview. Reasons, by weight:

1. **Smith's client is Go, and the hard part of the client is not the screens.** The control protocol, the SSH transport with its pinned host keys, the remotes file, the login flows and the machine reconciliation exist in Go and are tested. In a Wails application they are ordinary function calls. Every other web shell puts them behind a process boundary and makes a JSON contract out of them; Flutter does the same in a fourth language.
2. **No bundled browser.** With the system webview the distribution or the OS patches the engine, which fits "dependencies only from official sources" (ADR-0004). With Electron, Smith would ship Chromium and would have to follow a new major every 8 weeks to stay inside the supported three.
3. **One toolchain more, not two.** The frontend needs Node.js at build time under every web option. Tauri adds Rust on top, for glue code only.
4. **The web frontend keeps the way out open.** Most of the work is the frontend. Written against a narrow interface (D3), it moves to Electron or Tauri without a rewrite if Wails disappoints.
5. **The later terminal view** is xterm.js in every web option; Fyne and Gio have nothing comparable.

What speaks against it and is accepted: Wails v3 became stable on 26 October 2026, one month before this document; its release pace is weekly; one published advisory is only partly fixed; the Linux default needs `webkitgtk-6.0`. The answer to that is the spike (D9), an exact pinned version (ADR-0027 style, raised deliberately), and the fallback in D9.

### D3. Architecture: a shared client core, a narrow interface, a separate binary

```mermaid
flowchart LR
    subgraph desktop["smith-desktop (one process)"]
        FE["web frontend<br/>TypeScript"]
        API["SmithAPI<br/>narrow typed interface"]
        FE --> API
    end
    subgraph core["internal/client (Go)"]
        FLOWS["client flows<br/>login, up, remotes, machines"]
        CTL["control.Client"]
        FLOWS --> CTL
    end
    CLI["smith CLI<br/>cobra, cliout"]
    SD["smithd"]
    RSD["smithd on a remote"]
    API -->|"Wails bindings, in process"| FLOWS
    CLI --> FLOWS
    CTL -->|"unix socket, SO_PEERCRED"| SD
    CTL -->|"ssh stdio, smith-control-stdio"| RSD
```

- **`internal/client`.** The client flows move out of `cmd/smith` (`package main`) into an importable package without cobra and without terminal output: input as structs, progress as a callback, errors as `ops.Error`. `cmd/smith` becomes the terminal front end of that package, the desktop application the graphical one. This is the largest piece of work in this ADR and it is worth doing whatever the shell is; the TUI of ADR-0031 would use the same package. The TUI proposal avoided it by handing the terminal to a `smith` subprocess (ADR-0031 D3); a graphical application has no terminal to hand over, so flows such as the browser login and `up` with a local repository have to be callable.
- **`SmithAPI`.** The frontend calls one TypeScript interface (list sandboxes, start, add profile, subscribe to progress). The Wails bindings are one implementation; a fake is the second, for frontend tests and for developing screens without a daemon. A shell change replaces the implementation, not the screens.
- **A separate binary, `smith-desktop`, in its own Go module** (`desktop/go.mod`, module path `github.com/darkodemic/smith/desktop`). Wails brings 147 modules into an empty project; kept in its own module they stay out of the graph that `smith` and `smithd` are built and scanned from. Whether a nested module may import the parent's `internal/` packages the way the Go rule (import path prefix) says is confirmed in the spike; if not, the client core gets a non-internal path. Question 3.
- **Separate does not undo the reason for Wails.** What D2 relies on is that the Go client code and the interface are one process, not that the application ships inside `smith`. `smith-desktop` links `internal/client` itself, so it does not depend on an installed `smith` CLI and there is no version pairing between two packages; the only contract is the control protocol with `smithd`, the one the CLI has too. The opposite, a `smith gui` command in the one binary, would link the CLI against `gtk4` and `webkitgtk-6.0` through cgo, so `smith` on a headless host would need the GUI libraries to start at all. The operator's view of 26 November 2026 is the same: the desktop client is an optional application a user may install or leave out.
- **Refresh by polling** with the intervals and the unreachable-daemon behaviour of ADR-0031 D4; `system.watch` stays a later, separate addition.
- **The frontend build** (Node.js, a lockfile, `npm ci`) is pinned in `mise.toml` next to Go; its output is embedded with `go:embed` and is not committed.

### D4. How the application reaches the daemon

Through `control.Client`, exactly as the CLI: the local socket when a daemon runs on the device, otherwise the current remote from `remotes.yaml`. The application opens no listening port. Wails server builds are not used: a loopback HTTP port in front of the control channel would hand the operator's rights to every local process and to any web page that reaches the port, which the socket with `SO_PEERCRED` exists to prevent.

### D5. Platforms, in this order

| Step | Device | Daemon | Needs |
| --- | --- | --- | --- |
| 1 | Linux | local socket or a remote | this ADR |
| 2 | macOS | a remote Linux host (ADR-0033) | issue #7 closed (a real pass from a Mac), a Mac build and signing |
| 3 | Windows | a remote Linux host | a Windows build of the client packages that fail today (section 1); the OpenSSH client, an optional Windows feature since Windows 10 build 1809 |
| 4 | macOS and Windows | a Smith host on the same device | a separate ADR: `smithd` depends on systemd, nftables and Linux accounts, so the realistic shape is a managed Linux VM that holds the whole Smith host, reached over the remote channel that already exists |

The application does not change between steps 3 and 4: it talks to a control channel and does not know where the daemon runs. That is the reason the remote channel of ADR-0033, not the application, is the cross-platform seam.

### D6. Security rules for a webview with the operator's rights

Sandbox names, log lines, agent output and error text from a sandbox are untrusted (handover: "agent output is not trusted UI data"). In a webview that is a script injection risk, and a script in this window can call everything the bindings expose.

- Untrusted text is rendered as text nodes only; no `innerHTML`, no markdown or HTML rendering of daemon data. A strict Content-Security-Policy without inline script and without remote origins; the window loads nothing from the network. Inline `style` attributes are allowed, because the component primitives of D7 position popovers and menus that way; inline `<style>` and `<script>` elements are not. That is weaker than a policy without any inline style and is accepted: a style attribute cannot call a binding.
- The bindings expose the narrow `SmithAPI`, not a generic "call method X" passthrough.
- Secrets are write-only from the frontend, as in the CLI: a key goes in and is never returned (ADR-0011). The subscription login opens the system browser, not the webview.
- `destroy`, key revocation and profile removal are confirmed in a native dialog, outside the page.
- Text passes through `redact` before it reaches the frontend, as in `cliout`.

### D7. Frontend stack

Agreed with the operator on 26 November 2026 (question 2). Wails serves whatever the frontend build produces, so the frontend is an ordinary single-page application:

| Part | Choice | Note |
| --- | --- | --- |
| Language and build | TypeScript, React, Vite | no server rendering; the page calls Go through the bindings behind `SmithAPI`, never `fetch` |
| Routing | TanStack Router, **routes defined in code** | the route tree is built explicitly from data in one source file. File-based or path-based route generation is not used, by the operator's explicit requirement. Hash history: the Wails asset server answers an unknown path with 404 (spike, 26 November 2026) |
| Data | TanStack Query as the one cache | reads and mutations on the configuration screens go the usual way (mutate, invalidate); the fleet snapshots that the Go poller pushes are written into the same cache |
| Tables | TanStack Table, major 9 | grouping by project, sorting, filtering. Major 9 is the current release line and has a different API from 8; the spike was ported to it |
| Components and styles | shadcn/ui and Tailwind | the components are copied into the repository, over Radix primitives, so there is no runtime dependency on a component package |
| Icons and fonts | bundled | the window loads nothing from the network (D6) |

Two consequences are recorded where they belong: the style policy in D6, and the minimum WebKit that Tailwind's CSS needs in D9.

### D8. Terminal view, later

Not in the first version. When it comes: xterm.js in the window (the spike measured 200,000 lines, 1.5 MB, drained in about 0.7 s in WebKitGTK, with the WebGL and with the DOM renderer), connected to an SSH session that the Go side opens through the sandbox alias, with the clipboard and OSC policy the handover asks for. The spike checks only that xterm.js renders acceptably in WebKitGTK, so the choice in D2 does not close this door.

### D9. Spike before implementation, and the fallback

In its own worktree, thrown away afterwards; results go to `docs/observations/`.

| Question | How it is checked |
| --- | --- |
| Does a Wails v3 window with a table of sandboxes from the `fake` backend work on the reference host | install `webkitgtk-6.0` from the Arch repository, build without tags, run under Wayland and X11 |
| Does `webkitgtk-6.0` exist in the tier 1 and tier 2 distributions of ADR-0017 D7 | package search per distribution; if a tier 1 distribution lacks it, is `-tags gtk3` still supported in the pinned version |
| Does a nested module import `internal/client` | a `desktop/go.mod` with one import |
| Does xterm.js render and scroll acceptably in WebKitGTK | a local shell in the window, a large scrolling output |
| Does the Windows build start and reach a remote | the cross-compiled binary on a Windows machine with the OpenSSH client; needs the Windows build of the client packages or a stub |
| Does the macOS build work | on a Mac (the operator's), with cgo |
| Does the asset server answer an unknown path with the page, or is hash or memory history required | a route opened directly and after a reload |
| Does the CSS that Tailwind emits work in the three webviews, and which macOS version does that make the minimum | the built page in WebKitGTK on the reference host; the browser versions Tailwind documents against the WebKit of each macOS release |
| What does the Wails updater and packaging do that ADR-0017 does not want | read the generated packages; the default is that Linux updates through the package, not in the application |

The spike passes when the first three rows pass.

**Outcome, 26 November 2026** (`docs/observations/desktop-spike.md`): the window with data from the daemon works under Wayland and X11 with the default GTK 4 build and with the GTK 3 build; the operator looked at it and found it functionally fine, the design is still to be done; `webkitgtk-6.0` is packaged in all tier 1 and tier 2 distributions; the nested module imports `internal/` packages. Three findings change later work: the asset server answers an unknown path with 404, so the router uses hash history; xterm.js inserts `<style>` elements, which the policy of D6 blocks, so the terminal view (D8) needs its own decision on the style policy; and the client core must not import `internal/daemon`, which pulls server-only packages into the client and breaks the Windows build. If the Linux webview is the problem (rendering, the terminal), the fallback is **Electron** with the same frontend and the Go core as a child process that speaks the control framing over stdio; Tauri would hit the same engine. If Wails itself is the problem and the webview is fine, the fallback is **Tauri 2** with the same frontend and the same Go child process.

## 4. Rollout order

1. The operator's answers (section 8).
2. Public release first; nothing below starts before it.
3. Spike D9.
4. `internal/client`: an inventory of `cmd/smith` (which flows are client logic, which are terminal presentation), then the extraction in slices, each a pull request with the CLI behaviour unchanged and the cheatsheet untouched.
5. `smith-desktop` read-only: Sandboxes and Host screens against `fake`, then against the reference host.
6. Actions and the configuration screens (Projects, Auth profiles, Agent setup, Access, Remotes).
7. Packaging: a third nfpm package next to `smith` and `smith-host` (ADR-0017 D9), then the macOS and Windows steps of D5.

## 5. Consequences

**Positive**

- People who do not live in a terminal can set Smith up and see the fleet; the same core serves a TUI later.
- The client logic becomes a tested package instead of 22,000 lines in `package main`.
- One language for everything that touches the control channel; no second implementation of the protocol.

**Negative**

- A Node.js toolchain and an npm dependency tree enter the build; that is a new supply-chain surface to pin and scan (ADR-0039).
- Three rendering engines to test instead of one.
- A new package with distribution dependencies (`gtk4`, `webkitgtk-6.0`), a manual pass per tier 1 distribution, and signing on two more operating systems.

**Risks**

- Wails v3 is one month into its stable line. Mitigation: the spike, an exact pin, the narrow interface and the named fallbacks.
- The extraction of `internal/client` touches most of `cmd/smith` while other branches work there. Mitigation: slices, each small, CLI tests unchanged.
- Signing costs and eligibility were not verified: Apple's page says distribution needs a paid Developer Program membership but the price was not on the page read; Microsoft's Artifact Signing has a Basic and a Premium tier, prices and eligibility per country were not on the pages read. To be checked before step 7.

## 6. Alternatives considered

- **Electron.** The default of this category (Podman Desktop, Rancher Desktop) and the only web option with one rendering engine everywhere. Lost because Smith would ship and follow Chromium, and because the Go client becomes a child process behind a Node.js process. Kept as the fallback when the Linux webview fails the spike.
- **Tauri 2.** Mature, small, the same webviews. Lost because the application core would be Rust glue around a Go sidecar: a third language that carries no Smith logic. Kept as the fallback when Wails itself fails.
- **Flutter.** One renderer on every OS and a precedent in Multipass. Lost because none of Smith's Go code runs in process and the UI language is a fourth one.
- **Fyne, Gio, Qt through miqt.** Pure Go or close to it, no web stack. Lost on the interface itself: forms, dense tables and later a terminal are where the web has finished components, and a shell change would mean rewriting every screen.
- **A local web UI served by `smith`.** No application to package at all. Lost on D4: it needs a loopback port in front of the control channel.
- **The frontend drives `smith --json` as a subprocess.** Works with any shell and needs no extraction. Lost because the CLI's JSON would become a second public contract next to the control API, and the interactive flows (login, prompts) do not fit it.
- **Only the TUI of ADR-0031.** Covers Linux terminals well, not the audience the operator named, and not Windows.

## 7. Out of scope

- Running the Smith host on macOS or Windows (D5 step 4): a separate ADR.
- Installing, uninstalling and reconfiguring the host from the application.
- New daemon methods (`system.watch`, an operation list, log following, configuration changes): each is its own decision when a screen needs it.
- A mobile application, although Wails v3 lists iOS and Android as experimental.
- The release channel, signing keys and the updater: with the release pipeline (ADR-0042).

## 8. Questions for the operator

| Question | Options | Recommendation | Operator's decision |
| --- | --- | --- | --- |
| 1. Shell | Wails v3; Electron; Tauri 2 | Wails v3, confirmed by the spike, Electron as the fallback for a webview problem | answered on 26 November 2026: Wails v3, "let's try it, it sounds like it solves the hardest part of the problem best"; the spike still decides |
| 2. Frontend | React; Svelte; Vue (all with TypeScript and Vite) | React | answered on 26 November 2026: React, TypeScript, TanStack Router with routes defined in code (no file-based routing), TanStack Query and Table, shadcn/ui, Tailwind (D7) |
| 3. Module layout | own module under `desktop/`; the main module with a new `cmd/smith-desktop` | own module, so 147 modules stay out of the graph of `smith` and `smithd` | open; built as recommended (`desktop/`, module `github.com/darkodemic/smith/desktop`) |
| 4. First shipped slice | read-only fleet and host; or with the configuration screens at once | read-only first, so the shell and the core are checked on the reference host; the configuration screens follow directly, since the operator named configuration as the minimum | overtaken on 26 November 2026: the operator asked for all slices in one pull request; they were built in the recommended order, each reviewed before the next |
| 5. Name | `smith-desktop`; `smith-ui`; `smith gui` as a command of the client | `smith-desktop`, a separate binary and package | partly answered on 26 November 2026: a separate, optional application, not a command of the client; the name itself is open, and the binary, the package and the application id (`io.github.darkodemic.SmithDesktop`) were built under the recommended name |
| 6. Host configuration | read-only in the first version; or the application drives `smith install` through the `--ui-events` stream with a graphical privilege prompt | read-only; the second is its own decision after the first version | open; built as recommended (the Host screen reads) |
| 7. Platform order | Linux, macOS client, Windows client (D5); or Windows before macOS | as in D5: the Darwin client already builds, the Windows one does not | open; no order was needed yet: the application compiles for both and ran on neither |
| 8. The TUI (ADR-0031) | stays postponed and later builds on `internal/client`; or is withdrawn in favour of the application | stays postponed | open; nothing in the implementation touches ADR-0031 |

## 9. Where we are and what comes next

- 26 November 2026: research and proposal written from `origin/main` of that day, with the versions and the measurements of that day. Nothing implemented, the spike was not done, no Wails window was started.
- 26 November 2026, later: the operator chose Wails v3 and a separate optional application (questions 1 and 5), and asked for an implementation plan; it is `2026-11-26-desktop-application-implementation.md`, awaiting approval.
- 26 November 2026, later still: the frontend stack agreed (D7), with the operator's requirement that routes are defined in code; the operator approved the plan ("you can write it down and start"). The spike started.
- 26 November 2026, evening: the automated part of the spike done and recorded in `docs/observations/desktop-spike.md`; outcome under D9.
- 26 November 2026, night: the operator installed `webkitgtk-6.0`; the GTK 4 runs pass with the same results; the table moved to TanStack Table 9 on the operator's question; the operator looked at the window ("renders fine, functionally"; the design did not impress and will be done properly) and postponed the Windows and macOS runs. The spike is closed for Linux.
- 26 November 2026, late night: the operator lifted the wait for the public release and asked for the whole implementation unattended, in one pull request, with a review by a subagent between the slices. Built: the client core, the application with the Sandboxes, Sandbox, Projects, Auth profiles, Agent setup, Access, Remotes and Host screens, the actions and the create form, the `smith-desktop` package, and the cross-compile check for macOS and Windows. The plan's section 9 has the log per slice, and the checks document what was checked and what each review changed.
- Next, for the operator: review the pull request; look at the design, which was built without being shown first (`task desktop-demo`, and the screenshots in the checks document); run the acceptance entries that need a person; answer questions 3 and 5 to 8, or confirm the recommendations they were built on.

## Amendments

**26 November 2026: what the implementation changed in the decision.** The reasoning above stands as written; these points differ from it or sharpen it.

- **D3, the client core.** The core has its own view types of the daemon's JSON instead of importing the daemon's result types, because those live in server packages a client must not link; a test compares the two by reflection. The machine sync and the managed SSH configuration are a package beside the core (`internal/client/machines`), because they are Unix code. The CLI still renders its own lifecycle steps and keeps two side flows that work on the device (the comparison of a local folder before a stop, the publishing of agent setups before a start); the application refuses what would need them and names the CLI command.
- **D6, confirmations.** The decision asked for a native confirmation of destructive actions. The reviews showed that this is too narrow a line: a call that widens access is not destructive and matters as much. Confirmed natively now are also registering a device key (with its fingerprint), going to another workstation, and deleting a stored secret. A question settles which daemon it is about before it is asked, and one question is open at a time.
- **D6, the daemon in effect.** A call from the window is refused while the daemon in effect differs from the one whose data is on the screen, which the decision did not foresee: `smith remote use` in a terminal changes it under the application.
- **D1, not in the first version**, beyond the list there: the transfer of a local folder (`smith up`, `smith fetch`), the browser logins of subscriptions, `smith setup push`, the settings of account rotation, operator keys of a remote, and the managed SSH configuration on Windows.
- **D1 and D6, git-forge profiles (27 November 2026).** The first version left them to the CLI; the operator asked for them in the application after the first look. The token of a forge is created on the forge's own page, which the Go side opens in the person's browser from the description of the token; the window names no address. The token is checked against the forge before it is stored, and one known secret is removed from everything such a call returns, an error text included, because the forge's answer is the one way it could come back. Granting such a profile to a project is confirmed natively: the daemon stages the token into running sandboxes at once, which widens access right away. A forge other than github.com and gitlab.com is contacted only after a native question that names the host. Replacing the token of a profile and changing its identity or signing key follow in the second round.
- **D6, the runtime of the toolkit (27 November 2026).** The review of the git-forge profiles found that "the bindings expose the narrow SmithAPI" did not hold as built: Wails serves its whole runtime to the page (opening any address, the clipboard, dialogs, window control) beside the bound services. The application now refuses every runtime request that is not a call of a bound method or its cancellation (`desktop/runtimeguard`), and the self-test of a build checks it from the real webview. A bump of Wails checks the object numbers again.
- **D1 and D6, the second round (27 November 2026).** On the operator's word the application took on what the first version left to the CLI, slice by slice (E1 to E13; its plan was a working record that is not in this repository). Two of its slices sharpen D6. The login of a subscription runs the agent's own login command on the person's device: it is confirmed natively before anything starts, with everything the page chose for it (the alias, a new profile or an existing one again, the default, the address that is filled in, the daemon), because the provider's own consent page says none of that; the command gets none of its program's own environment variables; the login is bounded from its start; and it is stored into the profile the question was about or not at all. A claude.ai login from macOS is refused until the Keychain is read. And the changes of one sandbox the first version had not: a switch of the agent's auth profile and turning account rotation on are confirmed natively, an upgrade is applied only between the two images its dialog showed, and every question is followed by a second read of what it was about before the call goes out.
- **D5, platforms.** On a device that cannot run smithd the application says that it is a client and points at Remotes. The Windows binary is built by `task desktop-cross`; the macOS build needs a Mac.

## 10. Sources (read 26 November 2026)

- Go module proxy, `go list -m -json MODULE@latest`: `github.com/wailsapp/wails/v3` v3.1.0, `github.com/wailsapp/wails/v2` v2.17.1, `fyne.io/fyne/v2` v2.8.3, `gioui.org` v0.10.3, `github.com/mappu/miqt` v0.15.0; the Wails v3.1.0 module source for the Go version, the cgo pkg-config lines and the server-mode files.
- Wails: <https://github.com/wailsapp/wails/releases/tag/v3.0.0>, <https://github.com/wailsapp/wails/releases/tag/v3.1.0>, <https://github.com/wailsapp/wails> (README status table). The documentation site `v3.wails.io` refused automated reading and was not used.
- Tauri: <https://github.com/tauri-apps/tauri/releases>, <https://v2.tauri.app/blog/tauri-2.12/>, <https://v2.tauri.app/start/prerequisites/>, <https://v2.tauri.app/develop/sidecar/>, <https://v2.tauri.app/plugin/updater/>.
- Electron: <https://releases.electronjs.org/>, <https://www.electronjs.org/docs/latest/tutorial/electron-timelines>.
- Flutter: <https://docs.flutter.dev/release/release-notes>, <https://docs.flutter.dev/platform-integration/desktop>.
- xterm.js: <https://github.com/xtermjs/xterm.js/releases>.
- WebKitGTK: <https://webkitgtk.org/2025/10/07/webkitgtk-soup2-deprecation.html>, <https://blogs.gnome.org/mcatanzaro/2025/04/28/webkitgtk-api-versions/>.
- Precedents: <https://github.com/podman-desktop/podman-desktop/blob/main/package.json>, <https://github.com/rancher-sandbox/rancher-desktop>, <https://github.com/canonical/multipass/tree/main/src/client/gui>.
- Windows: <https://learn.microsoft.com/en-us/windows-server/administration/openssh/openssh_install_firstuse>.
- Signing (incomplete, see Risks): <https://developer.apple.com/support/compare-memberships/>, <https://azure.microsoft.com/pricing/details/artifact-signing/>.
