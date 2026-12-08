# Spike: a sandbox as a saved Herdr machine

Date: 21 October 2026 | Applies to ADR-0028 (`docs/plans-and-decisions/ADR-0028-herdr-machines.md`) | Host the reference host, local Herdr 0.9.5 (`~/.local/bin/herdr`), Herdr 0.9.5 in the image

Goal: before the decision, check five risks from the discussion about registering sandboxes through `herdr machine add`. The Herdr documentation (herdr.dev/docs/connecting-machines, read on 21 October 2026) describes the commands, but does not say what `add` does with a server that already runs, where it keeps the machine list and what non-interactive use looks like.

## 1. Setup

A trial sandbox with the `fake` agent, in a project without grants and without agent setup, reached through the alias that `smith ssh-config` writes (`smith-herdr-spike` in `~/.ssh/smith.conf`, which `~/.ssh/config` includes). `smith inspect --json` reported `terminal.server_name: default`, `terminal.version: 0.9.5`.

Starting state in the sandbox: one Herdr server (`/usr/local/bin/herdr server`) and the fake agent; `which -a herdr` gives only `/usr/local/bin/herdr`; `PATH` is `/home/dev/.local/share/mise/shims:/home/dev/.local/bin:/usr/local/bin:/usr/bin:/bin`; `~/.local/bin` holds `gh` and `smith-agent`; `herdr session list` shows the session `default`. The PIDs of the server and the agent were noted, and a marker file was created in the home to find new files afterwards.

## 2. Adding without a TTY

```sh
herdr machine add smith-herdr-spike --label herdr-spike --remote-session default </dev/null
# Saved SSH machine <id>. Remote server is ready.
# Open Herdr clients connect automatically.
```

Exit 0, 0.64 s in total.

After adding, in the sandbox:

- The server and the agent have the same PIDs as before. Nothing was restarted.
- The only new process is `/usr/local/bin/herdr remote-client-bridge --idle-timeout-v1`, which the operator's open Herdr client starts. It uses the version from the image.
- There are no new files in the home except the fake agent's files, no installation and nothing in `~/.local/bin`.

Locally Herdr wrote:

- `~/.local/state/herdr/client/endpoints.json` (the machine list, `"version": 1`, an `ssh` array with `id`, `label`, `target`, `session`, `enabled`);
- `~/.local/state/herdr/client/ssh-metadata/<id>.json` (`{"os":"linux","executable":"/usr/local/bin/herdr"}`).

The operator's open Herdr connected on its own, without any action, and the operator confirmed that the machine `herdr-spike` is visible in the sidebar.

## 3. Format and repeated adding

`herdr machine list --json`:

```json
[{"id":"<id>","label":"herdr-spike","target":"smith-herdr-spike","session":"default","enabled":true,"selected":false}]
```

`herdr machine status --json` gives `"status": "reachable"` without any authentication prompt (device key from `smith.conf`).

The same `add` repeated succeeded (exit 0) and created a **second profile** with the same target and label. Herdr does not check for duplicates. `herdr machine remove` accepts only the profile ID.

## 4. Stop, disable, resume, enable

| Step | `herdr machine status --json` |
| --- | --- |
| `smith stop herdr-spike`, alias still in `smith.conf` | `error`: `ssh: connect to host 127.0.0.1 port ...: Connection refused` |
| `smith ssh-config` (alias removed, because the sandbox does not run) | `error`: `ssh: Could not resolve hostname smith-herdr-spike` |
| `herdr machine disable <id>` | `disabled`, `error: null` |
| `smith resume`, `smith ssh-config`, `herdr machine enable <id>` | `reachable` |

The local client log (`~/.config/herdr/herdr-client.log`) shows the handshake at the add, `endpoint transport failed ... connection was lost` at the stop, and a handshake again after `enable`, without any manual action. The sandbox port is the same after resume, so the alias stays the same.

The operator looked at the disabled machine in the sidebar and accepted how it is shown.

## 5. Deletion

`smith destroy herdr-spike` without `--purge` removes only the runtime. The sandbox stays in `smith list` as `STOPPED` and `smith start` brings it back. Only `smith destroy herdr-spike --purge --yes` deletes the volumes, the registry record, the grants and the host identity. The profile was deleted with `herdr machine remove`, and `herdr machine list --json` is `[]` after that.

## 6. Conclusion

| # | Risk | Result |
| --- | --- | --- |
| 1 | `add` restarts or replaces the server that session-init supervises | No: same server and agent PID |
| 2 | `add` installs Herdr into the persistent home of the sandbox | No, without a TTY and with the same versions. The case where the client is newer than the server was not checked, because 0.9.5 is the latest release (`herdr.dev/latest.json`, 21 October) and the same one is in the image |
| 3 | Working without reading the list file | `list --json` gives everything needed (`id`, `label`, `target`, `session`, `enabled`) |
| 4 | Background connection without a password | `status` is `reachable` without a prompt |
| 5 | Stopped sandbox | Without `disable` a constant error and retries; with `disable` a clean state; after `enable` the open client comes back on its own |

Additional findings:

- A repeated `add` creates a duplicate, so reconciliation must read the list first.
- `~/.local/bin` is in the sandbox PATH before `/usr/local/bin`. A Herdr installed in the home would shadow the version from the image and stay after `smith upgrade`, because the home is persistent.

Still to check: `add` when the local client is newer than the Herdr in the sandbox, as soon as a release after 0.9.5 comes out (ticket T-0009).

## 7. Cleanup

The profile and the trial sandbox were removed afterwards (`--purge`); `herdr machine list --json` returns `[]`.

## 8. Implementation check (T-0009)

Date: 21 October 2026, the reference host. The `smith` client built from the ADR-0028 implementation (before the commit), Herdr 0.9.5 locally and in the image, trial sandbox `herdr-e2e` with the `fake` agent.

| Command | Line in the output | Herdr after the command |
| --- | --- | --- |
| `create herdr-e2e ... --start` | `added herdr-e2e to Herdr` | profile `smith-herdr-e2e`, label `herdr-e2e`, session `default`, `enabled`; `status` is `reachable` |
| `stop` | `disabled herdr-e2e in Herdr while it does not run` | `enabled: false` |
| `resume` | `enabled herdr-e2e in Herdr` | `enabled: true` |
| `pause` | `disabled herdr-e2e in Herdr while it does not run` | `enabled: false` |
| `unpause` | `enabled herdr-e2e in Herdr` | `enabled: true` |
| `herdr sync` | `Herdr is in step: 1 sandbox machine` | no change, `reachable` |
| `doctor` | `PASS Herdr machines on; 1 sandbox saved as a Herdr machine` | no change |
| `herdr off` | `removed herdr-e2e from Herdr` | `[]`, switch `off` |
| `herdr on` | `added herdr-e2e to Herdr` | profile added again, switch `on` |
| `stop`, then `destroy` | `disabled ...` on stop, nothing on destroy | the profile stays `enabled: false` |
| `destroy --purge --yes` | `removed herdr-e2e from Herdr` | `[]` |

At the end `smith list` has no sandboxes, and `herdr machine list --json` is `[]`. The switch `~/.config/smith/herdr-machines` stayed `on`, which is also the default state.

Second round, after the fixes from the review (same day):

- `create herdr-e2e` without `--start`, then `start --no-agent`: the sandbox has no terminal binding (`inspect` does not return it), but `runtime.Labels["smith.component.herdr"]` is `0.9.5`, so the machine was added and is `reachable`. The version from the image label works even without an agent.
- `smith ssh-config` after that: `Herdr is in step`, file written once, without a second write from reconciliation.
- `stop`, `destroy`, `destroy --purge --yes`: `disabled`, the profile stays disabled, then `removed`.
- During that `destroy` reconciliation also added another sandbox that was running on the same host with the same Herdr version at the time. That is correct behavior.

## 9. Check with a newer client (D6)

Date: 21 October 2026, the reference host. Herdr after 0.9.5 has not come out yet (`herdr.dev/latest.json`: 0.9.5), and the runtime daemon has only an image with Herdr 0.9.5, so the direction "local client newer than the server" was set up by hand: local client 0.9.5, server 0.9.3.

Herdr 0.9.5 source (public repository `github.com/herdrdev/herdr`, Apache-2.0, tag `v0.9.5`, commit `2ecf19a`):

- `herdr machine add` without `--remote-session` asks for the session interactively only when stdin and stderr are a terminal; otherwise it takes the given one (`src/cli/machine.rs`, `fn add`).
- `SavedSshSetup::prepare` picks the first remote `herdr` (from `command -v herdr` and known locations) that supports endpoint generation 1 and the capabilities `surface_interest`, `presentation_effects_fence` and `health_check` (`fn prepare_discovered_remote_herdr`, `fn supports_endpoint_requirement` in `src/remote/attach.rs`). The version is not compared. All three capabilities exist in all tags from `v0.9.0` to `v0.9.5`.
- Only when none matches does it go to an installation into `$HOME/.local/bin/herdr`. `confirm_remote_install` without a terminal returns the error "run from an interactive terminal to approve installation", and `confirm_remote_install_with_running_server` and `confirm_remote_server_stop` without a terminal either return an error or only report, they never stop the server. The command's help text says the same: "Missing or incompatible installations require approval in an interactive terminal."

In practice: a trial sandbox `herdr-old` with the `fake` agent, which `smith` added to Herdr on its own at `create --start` (session `default`). Then the official Herdr 0.9.3 (`herdr-linux-x86_64`, SHA-256 from the history of `images/versions.lock.yaml`, verified on download) was put in place as `/home/dev/.local/bin/herdr` (`smith put`, then `chmod 755`). In the sandbox PATH it comes before `/usr/local/bin/herdr` (0.9.5).

```sh
setsid -w herdr machine add smith-herdr-old --label herdr-old-093 --remote-session old </dev/null
# Saved SSH machine <id>. Remote server is ready.
```

| Check | Result |
| --- | --- |
| Exit and duration | 0, 0.45 s |
| Server of the `default` session | the same PID as before, `/usr/local/bin/herdr server` |
| New session `old` | a server from `/home/dev/.local/bin/herdr`; `status server --json`: `version 0.9.3`, `endpoint_protocol_generation 1`, `surface_interest`, `health_check`, `compatible` and `endpoint_compatible` are `true` |
| `~/.local/bin/herdr` | same SHA-256 as before; no new binary in the home |
| New files in the home | only Herdr state (`~/.config/herdr/sessions/old/...`, logs, `release-notes.json`) and `.zcompdump` |
| `herdr machine status --json` | both machines `reachable` |

By the way: the bridge for the `default` session (`remote-client-bridge`) was started from `~/.local/bin/herdr`, so from 0.9.3, because Herdr found it first on the PATH. That is the risk from step 8 of ticket T-0009: a Herdr in the home shadows the version from the image also for connections to a server that runs from `/usr/local/bin`.

Conclusion: adding without a terminal with a newer client installs nothing and stops nothing. D6 moves to the ADR-0027 D1 rule (ADR-0028, Amendments).

Ownership per session (D2, amendment), same day, client built from that change: sandbox `herdr-own` got its machine at `create --start`, and a profile `herdr-own/old` for the `old` session of the same sandbox was added by hand. `smith herdr sync` reported `Herdr is in step: 1 sandbox machine`, `stop` disabled only `herdr-own`, and `destroy --purge` deleted only it; `herdr-own/old` stayed enabled.

The warning for `~/.local/bin/herdr` in `smith inspect` (step 8) is computed by the daemon, so for now it is covered only by a test over a fake backend; on the reference host it shows up after installing a build with that change.

Check on the reference host on 22 October 2026, after installing a build with that change (CLI and daemon): `smith doctor` has the line `PASS Herdr machines on; 0 sandboxes saved as Herdr machines`. The trial sandbox `herdr-warn` was added to Herdr at `create --start`. `smith inspect` without `~/.local/bin/herdr` has no warning. After `smith put` of the official Herdr 0.9.3 to that location and `chmod 755`, `smith inspect` prints the note `/home/dev/.local/bin/herdr comes before the image's /usr/local/bin/herdr on the sandbox user's PATH: ...`, and `smith --json inspect` the same in `warnings`. After the file is deleted the warning disappears. `stop` and `destroy --purge` disabled and then deleted the machine, and `herdr machine list --json` is `[]`.
