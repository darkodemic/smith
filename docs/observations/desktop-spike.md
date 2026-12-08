# Desktop application spike (ADR-0041 D9)

Date: 26 November 2026 | Host: the reference host (Arch, Wayland session with XWayland, WebKitGTK 2.54.3) | Run by: implementer (agent), unattended; the operator looked at the window the same day | Code: throwaway worktree `.worktrees/desktop-spike`, branch `spike/desktop`, from `origin/main` of that day; not merged

The spike answers the questions of ADR-0041 D9 and the two added with the frontend stack (plan, spike steps 10 and 11). The application was started unattended: the page ran its own checks and reported them to the process through a binding, and the process printed them. The tables below are what the page measured. The operator then installed `webkitgtk-6.0`, the runs were repeated with the default GTK 4 build, and the operator looked at the window: it "renders fine, functionally"; the look of the spike did not impress, which is expected of a page without any design work, and the application gets a proper design.

## 1. Result

| Question | Result |
| --- | --- |
| A Wails v3 window with a table read from the daemon of the reference host | **passes** with the default GTK 4 build (`gtk4`, `webkitgtk-6.0` 2.54.3) and with the GTK 3 build (`-tags gtk3`, `webkit2gtk-4.1`), each under Wayland and under X11 |
| Is `webkitgtk-6.0` packaged in the tier 1 and tier 2 distributions | **yes** for all six; openSUSE (tier 3) not checked |
| Does a nested module import the root module's `internal/` packages | **yes** |
| Does xterm.js work in WebKitGTK | **yes**, with one finding about the style policy (section 5) |
| What does the asset server do with an unknown path | answers 404; **hash history is required** |
| Does the CSS that Tailwind emits work in WebKitGTK 2.54 | **yes** |
| Windows and macOS builds | both compile from Linux; neither was run; the Windows build of the client fails in Smith's own packages (section 7) |
| Wails packaging against ADR-0017 | the same tools (nfpm, go-task); the defaults need changing (section 8) |

The three questions that decide the spike (ADR-0041 D9) pass. The spike is closed except for running the Windows and the macOS binary, which the operator postponed.

## 2. Setup

- `wails3` v3.1.0, installed with `go install -tags gtk3` into the worktree. Without the tag the command itself does not build on a host that lacks `webkitgtk-6.0`: the tool links the same libraries as an application.
- `wails3 init -t react` generated the project: Go entry point, a Vite frontend, and a `build/` tree with Taskfiles and packaging input for Linux, Windows, macOS, iOS and Android.
- Frontend as installed on that day: React 18.3.1, Vite 8.4.0, TypeScript 5.9.3, Tailwind 4.3.5, `@tanstack/react-router` 1.170.46, `@tanstack/react-query` 5.108.4, `@tanstack/react-table` 8.21.3, `@radix-ui/react-popover` 1.3.1, `@xterm/xterm` 6.0.0 with the fit and WebGL addons, `@wailsio/runtime` 3.1.0. Node.js 25.9.0, npm 11.12.1.
- `@tanstack/react-table`: the first runs used 8.21.3, because 9.3.1, the current `latest`, has a different API (`useTable` with `tableFeatures`, `table.FlexRender`; `useReactTable` and `getCoreRowModel` are gone). The table was then ported to 9.3.1 following the documentation shipped in the package, and the GTK 4 runs used it; the application uses major 9.
- The production bundle: 815 kB of JavaScript (235 kB gzipped) with the table library at major 9, 14 kB of CSS. The binary with the frontend and Smith's packages: 19.2 MB for either GTK build (`-trimpath -ldflags "-s -w"`).

## 3. The nested module

`desktop/go.mod` declares `module github.com/darkodemic/smith/desktop`, requires the root module and replaces it with `../`. The spike imports `internal/config`, `internal/control`, `internal/controlapi` and `internal/daemon` and builds. The module graph of the nested module has 222 modules (Wails alone: 147; Smith: 105); the root module's graph is unchanged.

`go mod tidy` raised the `go` directive of the nested module to the root module's 1.27.4.

## 4. The window and the data

Six runs, each of about 25 seconds: Wayland with the WebGL terminal renderer, X11 with the same, Wayland with the DOM renderer; first with the GTK 3 build, then with the GTK 4 build. The findings of this section are the same for both builds. The GTK 4 build printed compiler deprecation warnings from Wails's own C code (`gdk_x11_display_get_xdisplay`) and, in one of its three runs, a GLib warning at start ("Error writing credentials to socket: Broken pipe") that had no visible effect.

- The page loads from `wails://localhost/`; no TCP port is opened.
- `system.info` through `control.Dial` on `/run/smith/control.sock` returned `v0.1.0-351-g2b558b2`, backend `docker-rootless`. `sandbox.list` returned no rows (the host had no sandbox), so the table showed the three hostile rows the page adds itself.
- **Hostile text stays text.** A name `<img src=x onerror="window.__pwn=1">`, a project `<b>bold</b>` and a name with CSI and OSC escape sequences were rendered by React as text: no `img` or `b` element appeared in the table, the script did not run. The escape bytes arrive in the cell unchanged, so the redaction of ADR-0041 D6 has to happen on the Go side as planned; the webview does not interpret them, it shows them as invisible characters.
- **Routing.** A route tree built in code from one list (`createRootRoute`, `createRoute`, `addChildren`), no router plugin in the Vite configuration. Navigation to `/host` and `/terminal` worked with hash history (`wails://localhost/#/host`). `fetch("/no/such/path")` returned 404 and not the page, so browser history would break on a reload of any route but `/`.
- **Tailwind.** The classes apply (a background read back as `oklch(0.696 0.17 162.48)`); `oklch`, `color-mix`, `@property`, CSS nesting and `:has()` are supported by this WebKitGTK.
- **Content-Security-Policy,** sent as a response header through the asset server's middleware: `default-src 'none'; script-src 'self'; style-src 'self'; style-src-attr 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'`. With it the Sandboxes and Host screens (React, the router, the query cache, the table, a Radix popover, Tailwind, the Wails bindings) produced **no violation**. The popover was positioned by its inline `style` attribute, which `style-src-attr` allows.

## 5. The terminal

`seq 1 200000` on a pty on the Go side, streamed to xterm.js as events: 1,488,895 bytes.

| Run | Renderer | GTK 3 build | GTK 4 build | Last line in the buffer |
| --- | --- | --- | --- | --- |
| Wayland | WebGL (addon loaded, 2 canvases) | 714 ms | 696 ms | `200000` |
| X11 | WebGL | 618 ms | 590 ms | `200000` |
| Wayland | DOM (111 row elements) | 675 ms | 511 ms | `200000` |

The time is from starting the command until xterm.js had drained the last write.

**Finding: xterm.js violates the policy of section 4.** Opening the terminal produced 10 `style-src-elem` violations with the WebGL renderer and 12 with the DOM renderer: xterm.js inserts `<style>` elements at run time. The data still flowed and the buffer was correct; the operator's look at the window did not single the terminal out, so how much the blocked styles cost visually is still to be judged when the terminal view is built. A terminal view therefore needs a decision of its own on the style policy (a nonce or hashes for those elements, or `style-src 'unsafe-inline'` for that window only). This does not touch the first version, which has no terminal (ADR-0041 D8).

## 6. `webkitgtk-6.0` in the supported distributions

From each distribution's own package index, 26 November 2026:

| Distribution (ADR-0017 D7) | Package | Version |
| --- | --- | --- |
| Arch (tier 1) | `webkitgtk-6.0`, repository extra | 2.54.3-1 |
| Ubuntu 24.04 (tier 1) | `libwebkitgtk-6.0-4`, main; `libwebkitgtk-6.0-dev`, universe | 2.52.6 on amd64 |
| Fedora 44 (tier 1) | `webkitgtk6.0` | 2.54.2 |
| Debian 13 (tier 2) | `libwebkitgtk-6.0-4` | 2.54.3 |
| Ubuntu 26.04 (tier 2) | `libwebkitgtk-6.0-4`, main | 2.52.6 |
| Fedora 43 (tier 2) | `webkitgtk6.0` | 2.54.2 |
| openSUSE (tier 3) | not checked: the package search refused automated reading | |

The GTK 3 package (`webkit2gtk-4.1`) is also still in Arch and in Fedora 43 and 44, so the `gtk3` tag stays available as a way out. Tailwind 4 documents Safari 16.4 as its minimum; which macOS release that makes the oldest supported one was not worked out.

## 7. Other operating systems

- **macOS:** `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -tags purego,production` of the whole spike builds from Linux (17.9 MB), with Wails's experimental cgo-free backend. Not run.
- **Windows:** the same spike does not build, and not because of Wails: `internal/auth/secrets` and `internal/sessioninit` use Unix-only calls. `internal/sessioninit` is the supervisor inside a sandbox; it came in through `internal/daemon`, which the spike imported for one function (`daemon.SocketPath`). **Finding for slice C1:** the client core must not import `internal/daemon`; the socket path helper has to live in a package without server code, and the import set of `internal/client` should be checked in CI with a Windows and a Darwin build. (`creack/pty`, used only by the spike's terminal, does not build on Windows either.)

## 8. What Wails generates for packaging

- The build is driven by go-task Taskfiles and the Linux packages by an nfpm recipe: the tools Smith already pins (ADR-0023, ADR-0017 D3).
- The generated recipe depends on `libgtk-4-1` and `libwebkitgtk-6.0-4` (deb), `gtk4` and `webkitgtk6.0` (rpm), `gtk4` and `webkitgtk-6.0` (Arch); the names agree with section 6.
- Defaults to change: the binary and the desktop entry point at `/usr/local/bin`, where ADR-0017 uses the paths of `internal/paths`; placeholders for the vendor, the licence (MIT) and the homepage; and the generated trees for iOS and Android, which Smith does not need.
- No updater is switched on by the template; it is a package (`pkg/updater`) an application opts into.
- The generated `.npmrc` sets `minimum-release-age`, which npm 11 does not know and warns about; pnpm honours it.

## 9. Not done

- A systematic manual pass: scaling, copy and paste, resize, the terminal with its styles blocked. The operator's look was a general one.
- `wails3 dev` (the live-reload loop).
- Running the Windows and the macOS binary.
- Memory use of the application and its WebKit processes.
- The updater and signing.

## 10. How to look at it

In `.worktrees/desktop-spike/desktop`: `./bin/spike-gtk4` (or `./bin/spike-gtk3`) opens the window with a shell on the Terminal screen. The self-check run is `SPIKE_URL='/?check=1&cmd=seq%201%20200000' SPIKE_QUIT_AFTER=25 ./bin/spike-gtk4`; `GDK_BACKEND=x11` or `wayland` picks the display backend, `&webgl=0` the DOM renderer.
