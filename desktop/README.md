# smith-desktop

The graphical client of `smithd` (ADR-0041): a window over the same control
API as the `smith` command line, with the same rights. It is an optional
install, built from its own Go module, so the `smith` and `smithd` binaries
link nothing of it.

Decisions: `docs/plans-and-decisions/ADR-0041-desktop-application.md`.
Plan and state of the work:
`docs/plans-and-decisions/2026-11-26-desktop-application-implementation.md`.

## Layout

| Path | What it holds |
| --- | --- |
| `main.go` | the application: window, content security policy, the services bound to the page |
| `selftest.go` | the self-test and the start options for looking at a build |
| `services/` | what the page may call and the types it is shown; no toolkit import, tested against a daemon over the fake backend |
| `runtimeguard/` | the handler that lets only calls of the bound services reach the toolkit's runtime |
| `frontend/src/api/` | `SmithAPI`, the only way a screen reaches the Go side; `wails.ts` over the generated bindings, `fake.ts` with fixed data |
| `frontend/src/routes.tsx`, `navigation.ts` | every route and every sidebar entry, written in code as data |
| `frontend/src/screens/` | one directory per screen |
| `frontend/src/components/` | the building blocks; `components/ui/` are the primitives |
| `frontend/src/index.css` | the design tokens of both themes |

The client flows themselves live in `internal/client` of the root module;
this module only puts a window in front of them.

## Rules of this module

- **Untrusted text.** A sandbox name, a log line, a reason or an error text
  can be written by what runs inside a sandbox. The Go side removes terminal
  escapes and control characters from every string (`services.clean`); the
  page renders such text through `components/text.tsx` as a text node. No
  file of the frontend inserts HTML; `eslint.config.js` fails the lint on
  it. The page loads nothing from the network and runs under the content
  security policy in `main.go`.
- **Narrow bindings.** The page calls the methods of `services`, not the
  control API, and nothing else of the toolkit: `runtimeguard` refuses the
  rest of the Wails runtime (opening an address, the clipboard, dialogs,
  windows) before the toolkit sees the request. The page names no address
  to open: the token page of a forge is derived by the Go side from the
  description of the token (`Profiles.OpenForgePage`). A screen type has no field for a secret
  (`TestNoWindowTypeCarriesASecret`).
- **The Go side polls.** The fleet is pushed to the page as snapshots; a
  screen holds no timer and reads no clock. Relative times are relative to
  the snapshot.
- **Routes in code.** No route is generated from a file name, and the Vite
  configuration has no router plugin (`src/routes.test.ts` checks it).
- **Pins.** Wails is an exact version in `go.mod`, and the `wails3` command
  is a `tool` of the same file. npm packages are exact versions installed
  with `npm ci`. A Wails bump is its own change with the self-test and a
  look at the window repeated.

## Working on it

Needs Go and Node.js as pinned in `mise.toml`, and the GTK 4 and WebKitGTK
6.0 development packages of the distribution (`gtk4` and `webkitgtk-6.0` on
Arch, `libgtk-4-dev` and `libwebkitgtk-6.0-dev` on Debian and Ubuntu, `gtk4-devel`
and `webkitgtk6.0-devel` on Fedora).

| Task (from the repository root) | Does |
| --- | --- |
| `task desktop-build` | builds `bin/smith-desktop`: dependencies, bindings, frontend, binary |
| `task desktop-run` | builds and starts it against the daemon in effect (the local one, or the remote `smith remote use` chose) |
| `task desktop-demo` | builds and starts it on the plain made-up data of `fake.ts`; nothing is read from a daemon and nothing is changed on one |
| `task desktop-test` | the Go tests of `services` and the frontend tests |
| `task desktop-lint` | `go mod tidy -diff`, golangci-lint, `tsc`, eslint |
| `task desktop-vuln` | govulncheck and `npm audit` of the runtime dependencies |
| `task desktop-selftest` | starts the build in the real webview; the page walks its screens and the process prints what it saw as `SELFTEST` lines |

The screens can also be worked on in a browser: `npm run dev` in `frontend/`
serves them over the fake API (`?hostile=1` for the hostile strings).

Environment variables of the binary, all optional and meant for development:
`SMITH_CONFIG` (the host configuration file, as for `smith`),
`SMITH_DESKTOP_DEMO=1` (the made-up data; `hostile` in place of `1`
puts the hostile strings of the screen tests into it), `SMITH_DESKTOP_ROUTE=/host` (the
screen to open on), `SMITH_DESKTOP_THEME=light|dark`,
`SMITH_DESKTOP_SELFTEST=1` with `SMITH_DESKTOP_SELFTEST_TIMEOUT` in seconds.
