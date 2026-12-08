# Spike: herdr-core (`hc`) as a second terminal provider

Date: 21 November 2026, section 9 added on 22 November 2026 | Script: `tests/spikes/12-herdr-core/spike.sh` (27 steps, exit 0) | Host the reference host, dev rootless daemon, image `smith-runtime:ubuntu-26.04-v1` (Herdr 0.9.5, Claude Code 2.1.308, Codex 0.164.0) | herdr-core 0.1.21 and 0.1.20, `linux-x86_64`, archives checked against the SHA-256 of `releases.herdr.dev/core/<version>/manifest.json`

Goal: Herdr now ships three programs: Herdr TUI (`herdr`, what Smith integrates), herdr-core (`hc`, a new server) and a desktop app built on herdr-core. The app, the phone app and herdr-core do not share agents with Herdr TUI (herdr.dev, read on 21 November 2026). This spike checks whether herdr-core can sit behind `internal/terminal.Provider` next to the Herdr TUI adapter, and what a client-side integration like ADR-0028 would look like. No decision is recorded here; the decisions are in ADR-0038.

Sources read: the `herdrdev/herdr-core` repository at tag `v0.1.21` (`README.md`, `docs/commands.md`, `docs/machines.md`, `docs/security.md`, `schema/README.md`, `CHANGELOG.md`, `distribution/install.sh`), Apache-2.0.

## 1. Result

herdr-core fits the provider contract, and more directly than Herdr TUI does. Every method of `terminal.Provider` maps to one documented CLI call with JSON output. Nothing blocks an adapter. Three properties need a design answer before one is written (section 6), and five checks are still open (section 7).

## 2. Setup

Both parts run on the dev rootless daemon, with the hardening of the earlier spikes (`--cap-drop ALL`, `no-new-privileges`, read-only root, tmpfs `/tmp` and `/run`), as the user `dev`. The `hc` build is mounted read-only at `/usr/local/bin/herdr-core` and `/usr/local/bin/hc`, where an image would install it.

- Part 1: one container from the runtime image, home on a volume.
- Part 2: two containers on one network. `hc-box` runs an sshd stand-in (`box-entry.sh`, key login for `dev`, capability set of the interactive profile) and plays the sandbox. `hc-cli` holds a throwaway key and an SSH alias `smith-box`, and plays the operator's device.

- Part 3: a real sandbox on the reference host, `smith create hc-spike --agent fake --project hc-spike --no-setup --start`, reached through its alias `smith-hc-spike`. `dev` cannot write to `/usr/local/bin`, so the build was copied to `~/.local/bin/herdr-core` of that scratch home, with a `hc` link. Part 3 was run by hand and is not in the script.

## 3. Part 1: headless core in the runtime image

| # | Checked | Result |
| --- | --- | --- |
| 1.2 | Start without systemd, without `XDG_RUNTIME_DIR` | The first CLI call starts `hc serve` in the background, with the warning `no systemd user manager here: the core ends with whatever started it`. `hc server status --json` gives `version`, `pid`, `live`, `finished`, `installed_by: "system package manager"` |
| 1.3 | State and socket | `~/.local/state/herdr-core/default/` (mode 0700): `core.json`, `core.log`, `terminals.json`, `screens/`, `default.sock`. No config file is needed. `XDG_STATE_HOME`, `XDG_CONFIG_HOME`, `HC_SOCKET` and `HC_SESSION` move them (documented; `HC_SESSION` checked) |
| 1.4 | Launch | `hc run --bg --name agent --cwd /workspace --label smith=1 -- <argv>` returns `{"address":"t1","name":"agent","state":"live"}`. The program is started from the argv; nothing is typed into a shell. `hc get agent --json` has `pid`, `argv`, `foreground{pid,argv,cwd}`, `state`, `exit_code`, `reason`, `signal`, `status`, `labels` |
| 1.5 | Exit | `hc wait` returns `exit_code: 7`; the record stays as `state: finished`, `reason: exited`, `exit_code: 7`. `hc ls` hides finished records, `hc ls --all` shows them, `hc rm` deletes one |
| 1.6 | Names | A live name is unique (`name_taken`, exit 1); a finished name can be used again, so finished records with the same name pile up until removed |
| 1.7 | Agent state | Status is only what the program reports through OSC 7501: `working`, then `blocked` with `kind: permission`. `hc send` to a blocked terminal is refused (exit 9) without `--force`. A program that reports nothing has `status: null`, `reported: false` |
| 1.8 | Status query | The terminal answers `OSC 7501 ; ?` with `states=idle,working,done,blocked,error:kinds=permission…`. Claude Code 2.1.308 contains this probe (`PROGRAM_STATUS:7501`, "probe: OSC 7501 reply") and Codex 0.164.0 contains `]7501;state=`; Herdr 0.9.5 contains neither |
| 1.9 | Environment | `TERM=xterm-256color`, `TERM_PROGRAM=ghostty`, `COLORTERM=truecolor`, `HC_TERMINAL_ID`, `HC_TERMINAL_SOCKET`, `HC_SCOPE`; 120 rows by 200 columns without a viewer |
| 1.10 | Attach | `hc attach <t>` through a pty types into the program, `ctrl+\` detaches with exit 0. `hc attach --observe` shows the terminal and its input never arrives |
| 1.11 | Events | `hc events --json`: a snapshot, then one JSON line per change (`created`, `status`, `foreground`, `turn`, `finished` with the exit code, `removed`) |
| 1.12 | Core dies | After `SIGTERM` and after `SIGKILL` to the core, the holder process and the program keep running; the next CLI call starts a core that finds them (same PID, `state: live`). After `SIGKILL`, `hc read` marks older output as possibly missing |
| 1.13 | Restart and stop | `hc server restart` keeps programs. `hc server stop` ends them: `state: finished`, `reason: server_stop`, the holder is gone |
| 1.14 | Supervision | `hc serve` stays in the foreground under its parent and exits 0 on `SIGTERM`, but the holder and the program survive that signal |
| 1.15 | Sandbox stop and start | After a container restart nothing runs. The old record is `finished`, `reason: stopped_by_restart`. Nothing is started again |
| 1.16 | Native restore | Only a terminal started with `--keep` comes back, as a fresh shell (`argv: ["/bin/sh"]`); the original command is never run again |
| 1.17 | Self-update | With the binary in a root-owned, read-only `/usr/local/bin`, `hc update` is refused (`/usr/local/bin isn't writable by you`), and nothing is written to the home |
| 1.18 | No network | In a `--network none` container the core starts and runs programs; `core.log` holds only the systemd warning; `hc update` fails with `unavailable` |
| 1.19 | Hosts | The only Herdr host named in the binary is `releases.herdr.dev`. No packet capture was taken, so "no calls on its own" rests on this and on 1.18 |

## 4. Part 2: a client reaches the sandbox core over SSH

| # | Checked | Result |
| --- | --- | --- |
| 2.1 | `hc machine add smith-box --name spike` without a TTY | Exit 0 in under a second. On the box the core and the agent keep their PIDs, the only new process is `herdr-core connect` under the SSH session, and no file appears in the home |
| 2.2 | Use through the machine | `hc machine ls --json` has `id`, `name`, `target`, `session`, `state`, `version`. `hc ls` lists `spike/t1`; `hc read spike/agent` and `hc attach spike/sh1` work |
| 2.3 | Second add of the same target | Refused: `already_added`, "that core is already added as spike". The identity is the core's id from its state directory, not the SSH target |
| 2.4 | Box stops and starts | State `unreachable` with a `why`; the client retries by itself and was `connected` again within 5 to 15 s after the start. `hc machine` has no `enable` or `disable` |
| 2.5 | No core on the box | The SSH connection starts one (`herdr-core connect` starts `herdr-core serve`). It outlives the connection (reparented to PID 1), and the client reconnects |
| 2.6 | `hc machine rm` | Removes the connection on the client only; the core and its programs on the box keep running |
| 2.7 | Box 0.1.20, client 0.1.21 | `add` works without installing anything (both are protocol generation 1). `hc machine update` copies the client's build to `~/.local/bin/herdr-core` on the box and restarts the core from there; terminals survive. The `hc` on the box's `PATH` is still 0.1.20 |
| 2.8 | No `hc` on the box | `add` fails with `hc_missing` without a TTY. With `--install` it installs `~/.local/bin/herdr-core` and a `hc` link, and starts the core from the home |

## 5. Part 3: the real sandbox on the reference host

| # | Checked | Result |
| --- | --- | --- |
| 3.1 | A non-interactive SSH command in the sandbox | `PATH=/home/dev/.local/share/mise/shims:/home/dev/.local/bin:/usr/local/bin:/usr/bin:/bin`, `SHELL=/bin/zsh`, no `XDG_RUNTIME_DIR`, the proxy variables set. `~/.local/bin` comes before `/usr/local/bin`, so a build in the home wins over the image's |
| 3.2 | A core next to Herdr 0.9.5 under session-init | `hc run --bg --name agent2 --cwd /workspace -- …` starts `herdr-core serve` (parent PID 1) with its holder. The Herdr server keeps its PID, `herdr status server --json` still reports 0.9.5 with protocol 22, and its pane `w1:p1` with the fake agent is untouched. `installed_by` is `null` for a build in the home |
| 3.3 | What a terminal inherits | The proxy variables and the `PATH` of the caller that started the core |
| 3.4 | New files in the home | Only `~/.local/state/herdr-core/default/` (and the copied binary) |
| 3.5 | `hc update` from the sandbox | It reached the release service and answered `updated: false` (already the latest). This sandbox ran with public egress, the choice of this host's configuration, so the result says nothing about allowlist mode: the allowlist template names `herdr.dev` only, not `releases.herdr.dev` |
| 3.6 | `hc machine add smith-hc-spike --name hc-spike --temp` from the host's own herdr-core 0.1.21 (a separate `HC_SESSION`, no TTY) | Exit 0 through the Smith alias and the operator's SSH agent. `hc machine ls`: `connected`, `temporary: true`, version 0.1.21. `hc ls` lists `hc-spike/t1`, `hc read hc-spike/agent2` prints the terminal, `hc attach --observe` shows it and detaches. In the sandbox the only new process is `herdr-core connect` |

## 6. Mapping to `terminal.Provider`

| Method | Herdr TUI adapter today | herdr-core |
| --- | --- | --- |
| `Probe` | `herdr --version`, `status server --json` (version, protocol) | `hc --version`; `hc server status --json` has `version`. The protocol generation is in the release manifest (`"generation": 1`); reading it from the binary was not checked |
| `EnsureServer` | session-init runs `herdr server`; the adapter checks the managed config keeps `resume_agents_on_restore = false` | session-init runs `hc serve` (1.14). No config check: nothing is restored unless a terminal was started with `--keep` (1.15, 1.16), so the adapter never passes `--keep` |
| `Launch` | `workspace create`, `pane split`, `pane rename`, then `pane run` types the wrapper line into the pane's shell | one `hc run --bg --name <title> --cwd <dir> --no-parent -- <argv>` (1.4) |
| `InspectAgent` | `pane process-info`, the wrapper's exit file, `kill -0` | one `hc get <address> --json`: `state`, `pid`, `exit_code`, `reason`, `signal`, `status.state` (1.4, 1.5, 1.7) |
| `FindAgent` | `pane list` by title | `hc ls --json` by name or label |
| `StopServer` | `herdr server stop` | `hc server stop` (1.13) |
| `Capabilities` | `Headless`, `Observers` | both true (1.2, 1.10) |

Three properties that need a design answer:

1. **Stopping.** A signal to the core does not stop the agent (1.12, 1.14): holders own the terminals. The supervisor has to call `hc server stop`, or signal the holders as well, where today it signals the Herdr server (ADR-0029).
2. **Who owns the core.** Any `hc` call, and any SSH client, starts a core when none runs (1.2, 2.5). The adapter must not treat "a core answers" as "session-init's core runs"; it compares the PID, or checks the socket before the first call.
3. **The pin can be bypassed from the client.** `hc machine update`, and `add --install` when the image has no `hc`, put a build into the sandbox's persistent home and run the core from it (2.7, 2.8). It survives `smith upgrade`, the same problem ADR-0028 found for Herdr TUI. The image always shipping `hc` closes 2.8. For 2.7, session-init starts the core by its absolute image path and removes or reports `~/.local/bin/herdr-core`; a doctor row would show it.

Differences that matter on the client (ADR-0028):

- A stopped sandbox needs no `disable`: the profile is `unreachable` and the client retries (2.4). Whether the app shows that quietly was not checked.
- Duplicates cannot appear (2.3). A purged home gives the core a new id, so a sandbox created again under the same name is a new machine.
- `hc machine add --temp` marks a short-lived machine so that clients can show it apart.
- `smith attach` would run `hc attach <machine>/<terminal>`, or leave it to the app.

Following its development, by the rule of ADR-0027:

- The release manifest `https://releases.herdr.dev/core/latest.json` has `version`, `generation` and a `url` and `sha256` per target, so the lock entry and the refresh policy can take the shape of the Herdr entry (`follow: latest` while the generation stays 1, with a minimum age).
- The assets are on `releases.herdr.dev`, not on GitHub releases (the repository has tags only). The checksum comes over HTTPS from the same service; there is no separately signed manifest (`docs/security.md` says so).
- Releases 0.1.17 to 0.1.21 came between 2 and 12 November 2026. The API is labelled "preview (protocol generation 1, version 0.x)" and "only grows"; a test in the repository fails on a breaking change within a generation.
- The static binary is 8 MB (Herdr 0.9.5 is 30 MB).

## 7. Open

| # | What | Needs |
| --- | --- | --- |
| O1 | What the egress proxy logs while the core runs in an allowlist-mode sandbox, and whether `releases.herdr.dev` should be on the allowlist at all. Closed on 22 November 2026 (`herdr-core-host-check.md`, row 9): herdr-core works in such a sandbox with no host of its own, and `releases.herdr.dev` stays off the allowlist. The proxy's log for the refresh was read the same day (row 1): `releases.herdr.dev` is allowed under the refresh's own token, which does not use the allowlist. The log of the allowlist sandbox was read too (row 9): the core asked for no host while it ran and its terminal was used | closed |
| O2 | The Herdr app: adding, entering, a stopped sandbox and its return after a start are checked (section 9). Closed on 23 November 2026, checked with herdr-core 0.1.22 on 23 November 2026 (`herdr-core-host-check.md` section 8): neither the client nor the app runs `machine update` by itself, and the operator's own run puts a build into the sandbox home (2.7), which Smith reports and refuses to launch under. The app announces updates of itself and of the desktop's herdr-core with a popup; for a sandbox at an older herdr-core the operator noticed neither a mark nor an offer (section 9 there). What the app shows of a sandbox's terminals was looked at on 23 November 2026 (`herdr-core-host-check.md` section 6, ADR-0038 D10) | - |
| O3 | Claude Code and Codex in an `hc` terminal: the status they report (the binaries carry the protocol, 1.8). The `hc` agent notes say Codex must run with `--no-daemon`, "or its commands execute outside hc". Closed on 22 November 2026 (`herdr-core-host-check.md`, rows 4, 10, 14 and 15): both report their status, and Codex runs its commands inside the terminal without `--no-daemon`, because a sandbox has no shared Codex server | - |
| O4 | The VM backend: `hc` in the guest, through the tools generation. Closed on 22 November 2026 (`herdr-core-host-check.md`, row 10) | - |
| O5 | The protocol generation as the binary reports it: closed by 8.11 for `hc schema`; the `hello` result was not read | a client of the socket protocol |

## 8. Checks made while writing the adapter

21 November 2026, herdr-core 0.1.21, the same image on the dev rootless daemon. The supervisor of this branch (`smith-session-init --profile container-interactive --terminal herdr-core`) ran as container root with the capability set of the interactive profile, a read-only root and `no-new-privileges`; the adapter (`internal/terminal/herdrcore`) was driven through `docker exec`. The decisions these led to are in ADR-0038.

| # | Checked | Result |
| --- | --- | --- |
| 8.1 | Which calls start a core | `hc server status` starts one when none answers, like the first call in 1.2. `hc server stop` with no core answers `{"stopped":false}` and starts nothing. `hc --version` prints `hc 0.1.21` and starts nothing |
| 8.2 | Errors | A refusal is a JSON document on stderr, `{"error":{"kind","message","hint"}}`, after a plain notice line when there is no systemd user manager. Exit 3 for `not_found`, 1 for `name_taken` |
| 8.3 | A launch through a wrapper that execs | `hc get` right after `hc run --bg` has no `foreground` key; it was there two seconds later. After the exec the terminal's `pid` is unchanged and `foreground.argv` is the new program's |
| 8.4 | Names | With two finished records of one name, `hc get <name>` answers with the newer one; `hc rm <address>` removes exactly one |
| 8.5 | A program ended by a signal | `state: finished`, `reason: exited`, `signal: 15`, `exit_code: null` |
| 8.6 | The state directory | `~/.local/state/herdr-core/default/` is mode 0700 and the socket in it 0777. Container root in the interactive profile gets `Permission denied` on a stat of the socket; the supervisor checks it as the sandbox user |
| 8.7 | The supervised core | `herdr-core serve` under the supervisor keeps its pid (the OOM wrapper execs it), and `hc server status` reports that pid. The holder is the core's child in a session of its own |
| 8.8 | The adapter end to end | `Probe`, `EnsureServer`, a staged launch of the fake agent in 0.2 to 0.5 s, `InspectAgent` (working), `FindAgent` (the same reference), a second launch refused as a conflict, exit 0 after `SIGTERM` to the agent, a relaunch in a new terminal after the finished record was removed, an agent that exits with 7 reported with its status |
| 8.9 | Sandbox stop | `docker stop`: the supervisor runs `herdr-core server stop`, the agent's record ends as `finished` with `reason: server_stop`, no signal is sent, the runtime exits 0 after 182 ms. `server stop` took 1 s with a program that ignores `HUP`, `TERM` and `INT` |
| 8.10 | The supervised core is killed while a terminal lives | The supervisor records `exited` (137) and removes `HERDR_CORE_READY`. Within seconds the holder starts a new core by itself (its parent is the holder), without any `hc` call. `EnsureServer` refuses a launch from the supervisor's record alone. At the sandbox stop the stop command still runs and ends that core and its terminal (`{"stopped":true}`, exit 0) |
| 8.11 | The protocol generation from the binary (O5) | `hc schema` is an OpenRPC document; the generation is only in the prose of `info.description` ("Protocol generation 1"), not a field |

## 9. The Herdr app (the operator's check, reported on 22 November 2026)

Checked by the operator at the desktop, with the app on the host's herdr-core 0.1.21 and the sandbox `hc-spike` of part 3 running.

| # | Checked | Result |
| --- | --- | --- |
| 9.1 | The add-machine dialog | It lists the sandbox's SSH alias `smith-hc-spike`, which Smith wrote into its own file that `~/.ssh/config` includes. One click on add, the SSH agent asked for the key once, and the machine was added |
| 9.2 | Entering the machine from the sidebar | A terminal with an empty shell opens in the sandbox. No agent is listed, as expected: the fake agent of this sandbox runs in the Herdr TUI server, not in herdr-core |
| 9.3 | `smith stop` of the sandbox | The sandbox stops cleanly. The sidebar shows the machine as `unreachable`; nothing pops up. The open terminal stays open and reads `[line to smith-hc-spike lost; reconnecting...]` |
| 9.4 | `smith start` of the sandbox | After a short wait the machine is reachable again without anything done in the app and without a second SSH approval being reported. The terminal that read `reconnecting` shows a working shell again |

9.4 is about a terminal the app opened itself. The programs of a stopped sandbox are gone, so the shell after the start is a new one in the same terminal record; whether the app opens its terminals with `keep` was not looked at. An agent terminal that Smith starts never has `keep` (ADR-0038 D5), so it ends with the sandbox and Smith's cold resume starts the agent again.

`machine update` was looked at on 23 November 2026 with herdr-core 0.1.22 (`herdr-core-host-check.md` section 8); the app showed the operator nothing about a sandbox at an older herdr-core (section 9 there).

## 10. The machine commands as JSON (checked while writing the client side, 22 November 2026)

herdr-core 0.1.21 in a container without a network (`ubuntu:26.04` on the development daemon, the binary mounted read-only as `/usr/local/bin/herdr-core` with the `hc` link), two sessions of one core binary: session `a` is the client, and the machine is session `b`, reached with `--via 'sh -c'`. Nothing ran on the host for this.

| # | Call (without a terminal, stdin from the null device) | Result |
| --- | --- | --- |
| 10.1 | `hc machine ls --json`, no machine | `{"machines":[]}`, exit 0. A line `hc: no systemd user manager here: ...` precedes it on standard error in the container |
| 10.2 | `hc machine add --name box --session b --via 'sh -c' --json` | Exit 0, the machine as one object: `host`, `id`, `name`, `session`, `target`, `temporary`, `version`, `via`, `keeps_running_after_logout`, `logout_linger_user`. `id` is the id of the core at the other end |
| 10.3 | `hc machine ls --json` | `{"machines":[{...}]}`, the same members plus `state` (`connected`) |
| 10.4 | The same core added again under another name | Exit 1, on standard error `{"error":{"kind":"already_added","message":"that core is already added as box","hint":"rename it: hc machine rename box <name>"}}` |
| 10.5 | Another core under a name that is taken | Exit 1, `kind` `name_taken`, `"box" is already a machine here`, hint `pick another with --name` |
| 10.6 | `hc machine add` when the other side has no `herdr-core` on its `PATH` (the binary mounted only as `hc`) | Exit 1, `kind` `hc_missing`, hint `in a terminal, hc machine add ... offers to copy this hc there`. Nothing is copied without a terminal and without `--install` |
| 10.7 | `hc machine rm box --json` | `{"removed":"box"}`, exit 0. For a name that is not a machine: exit 4, `kind` `machine_unknown` |
| 10.8 | The core of session `b` stopped (`hc server stop`) | Three seconds later `machine ls` still says `connected`; the state follows with a delay |

The wrapper `internal/hcmachines` was then run against the same binary on the reference host, in a session of its own (`HC_SESSION` and `XDG_STATE_HOME` set to scratch values, the opt-in test `TestRealHC`): the list parses, the removal of an unknown machine is the error `machine_unknown`, and an add to a host name that does not resolve fails in 27 ms with `kind` `unreachable` (`cannot reach ...: ssh: Could not resolve hostname ...`) and leaves no machine behind.

Not run: an add of a real Smith sandbox by Smith itself into the operator's own `hc` (the CLI tests use a fake `hc` with the behaviour of 10.2 to 10.7). That is part of the check on the reference host (ADR-0038 slice S4).
