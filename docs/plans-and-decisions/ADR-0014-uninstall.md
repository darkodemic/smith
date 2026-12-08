# ADR-0014: `smith setup --uninstall`, full removal of Smith from the host

Status: ADOPTED (operator, 6 September 2026) and implemented, with the addenda below; the command is `smith uninstall` since ADR-0025 D9 | Date: 6 September 2026 | Relates to ADR-0004, ADR-0013, handover chapters 6 and 25, `docs/runbooks/recovery-and-lifecycle.md` section 5

## Context

The operator wants to install Smith for production on their own machine, develop new versions, and at any moment be able to remove everything Smith set up and return the host to its previous state. The development mode in the home directory (ADR-0013) does not solve this, because it does not simulate the accounts, nftables, sshd or slice limits. Today uninstall exists only as a manual runbook of six steps.

## What already exists

The plan that `smith setup` builds has thirteen steps. Ten of the twelve root steps already carry `Rollback` commands that undo them: `rm` of the binaries, `userdel` and `groupdel`, `usermod --del-subuids`, `loginctl disable-linger`, `dockerd-rootless-setuptool.sh uninstall`, `rm` of the unit files plus `daemon-reload`, `nft delete table`, `rm` of the sshd drop-in plus `reload`, `systemctl disable --now`. Today `Apply` only **prints** them when a step fails; nothing runs them. Uninstall is therefore largely "run the rollbacks in reverse order", plus filling the gaps below.

## What is missing

| Gap | Why it is a problem | What is needed |
| --- | --- | --- |
| The `directories` step has no rollback | `/etc/smith/*` and `/var/lib/smith` (registry, identities, secret store, configuration revisions, backups) remain | explicit removal with a decision about the data |
| `userdel` without `-r` | the home `/var/lib/smith-runtime` holds the rootless Docker data root: all images and all session volumes; deleting the account without the home leaves a directory with a dangling UID, deleting it with the home deletes all session data | `--purge-data` as a conscious decision; by default the data is kept and its location is reported |
| Setup-state does not record what was actually created | the plan records "account already exists, the existing one is used", the sshd step sometimes rewrites `/etc/ssh/sshd_config` to add `Include`, the packages may already have been installed; uninstall must not delete an account it did not create or touch an `sshd_config` it did not change | an **installation manifest** in the setup-state, filled during `Apply` |
| The order is not a simple inverse | `dockerd-rootless-setuptool.sh uninstall` must run as `smith-runtime` while the account and its user manager still exist; sessions and relay processes must stop before the services are shut down | a fixed order for the uninstall plan |
| Packages from the distro repositories | `rootlesskit`, `slirp4netns`, `passt`, `fuse-overlayfs` are system packages and others may use them | never removed; static tarball artifacts that setup put into `/usr/local/bin` are removed only if their SHA-256 matches the recorded one |
| `/var/empty` | a shared name other services use too | never deleted |
| The operator's files | `~/.ssh/smith.conf`, `~/.ssh/smith_known_hosts`, `~/.ssh/id_ed25519_smith`, the `Include` line in `~/.ssh/config`, `~/.config/smith/remotes.yaml`, the Herdr client in `~/.local/bin` | a separate non-root step `--client`; `~/.ssh/config` is not changed automatically (handover chapter 6), the line the operator removes is printed |
| Registrations on laptops | `smith remote add` on other machines is out of the host's reach | uninstall lists them as a manual step |

## Decision (proposal)

`sudo smith setup --uninstall`, the same flow as installation: plan, `--diff`, `--approved <hash>`, apply, report. Without `--approved` it only shows what it would do.

**Installation manifest.** `Apply` extends the setup-state with `Installed`: for every step, what was actually created. Files with their path and SHA-256, accounts and groups marked `created` or `reused`, whether `sshd_config` was changed, whether linger was turned on by this setup, which packages were installed and which already existed, which artifacts were downloaded and where. Uninstall builds the plan from the manifest, not from a new `Build` over the current host facts, because those facts changed precisely because of the installation (sshd is now active, the drop-in exists).

**Order of the uninstall plan**, every step idempotent and tolerant of something already removed:

1. `sessions`: `smithd` stops all sessions (`stop`), shuts down the relay processes; blocks if a session cannot stop, except with `--force`.
2. `services`: `systemctl disable --now smithd smith-egress smith-nft`, `smith-ingress@*`.
3. `nftables`: `nft delete table inet smith_egress`, `smith_ssh` if it exists.
4. `sshd`: removal of the drop-in; the `Include` line from `sshd_config` only if the manifest says setup added it; `sshd -t`; `reload`, or `disable --now` if setup turned on an sshd that was not running before. The operator's access is not touched.
5. `rootless-docker`: as `smith-runtime`, while the account still exists: `systemctl --user stop docker`, `dockerd-rootless-setuptool.sh uninstall`, removal of the proxy drop-in.
6. `systemd-units`: `rm` of the unit files and slice drop-ins, `daemon-reload`.
7. `data`: by default `/var/lib/smith-runtime/.local/share/docker` (session volumes) and `/var/lib/smith` (registry, identities, secret store) are **kept**; the report prints the paths and size. `--purge-data` deletes them; `--export-first DIR` exports every session like `smith export` before deletion.
8. `directories`: `/etc/smith` as a whole; `/var/lib/smith` only with `--purge-data`.
9. `linger`, `subids`: `disable-linger`, `--del-subuids/--del-subgids` by the range from the setup-state.
10. `accounts`: `userdel` only for accounts marked `created` and with the exact UID from the setup-state; with `--purge-data` also `-r`; `groupdel smith-control` and removal of the operator from it; `/var/empty` stays.
11. `binaries`: `rm` from `/usr/local/bin` and `/usr/local/libexec` only if the SHA-256 matches the manifest; the same for static tarball artifacts. Distro packages are not touched, the report prints which ones this setup installed so the operator can decide.
12. `state`: the setup-state is deleted last, because until then it is the source of truth; before that it is copied to `/var/tmp/smith-uninstall-<date>.json` so the report stays verifiable.
13. `client` (non-root, as the operator, only with `--client`): `~/.ssh/smith.conf`, `smith_known_hosts`, `remotes.yaml`; the key `~/.ssh/id_ed25519_smith` only with `--purge-data`; the `Include` line is printed, not removed. The Herdr client is not removed: `install --client` does not record who installed it, so `uninstall --client` leaves it and prints where it is (corrected on 23 October 2026, code review finding D14; earlier this said it is removed when setup installed it).

`smith doctor` after uninstall must report a host without Smith traces: no accounts, no tables, no units, no drop-ins. That is the acceptance test of uninstall.

## Development loop without a full uninstall

The operator's real flow is "install, change code, install again". A full uninstall on every change is overkill. `smith setup --apply` is already idempotent: a new plan over an installed host contains only the `binaries` step (new versions) and `services` (restart), so the loop is `make build && sudo smith setup --apply --approved <hash>`. Uninstall is for cleanup and for proof that the host returns to its previous state, not for every iteration.

## Work estimate

| Part | Size | Note |
| --- | --- | --- |
| Manifest in the setup-state (`Installed`) | small | extension of `State` and `Apply`; migration of an old state without a manifest: uninstall then asks for `--from-plan` and warns |
| Uninstall plan builder | medium | inverse steps, order, data decision, account identity checks by UID |
| Apply | small | the existing `Apply` over the same `Step` type |
| `--client` step | small | non-root, like the Herdr step today |
| T0 tests | medium | the existing `fakeApply` harness; scenarios: clean host, partially removed host, a `reused` account is not deleted, an `sshd_config` without our `Include` is not touched |
| T2 evidence | depends on batch 2 | a full cycle `--apply` then `--uninstall` on the reference host, `doctor` before and after; this is exactly the operator's use case |

Overall: medium, not hard. Most inverses already exist as rollback commands that nobody runs. The real work is the manifest, the order and the data decision.

## Consequences

- Runbook section 5 (uninstall) becomes a description of what the command does, with a manual remainder: the `Include` line and the laptops.
- ADR-0004 gets a note that `setup` is also the only way Smith is removed.
- Uninstall without `--purge-data` leaves data with a dangling UID if the account is deleted; that is why the default behavior **does not delete the `smith-runtime` account** when the data is kept, but leaves it and reports it. Full removal of the account happens only with `--purge-data`.

## Operator decisions (6 September 2026)

1. **Fenced changes to shared files.** Every change setup makes to a file it does not own (today only `/etc/ssh/sshd_config`) stands between the markers `# BEGIN smith` and `# END smith`. Uninstall deletes only the content between the markers and the markers themselves, nothing else in the file. The manifest still records that the file was changed, so these are two independent checks: the manifest says "we changed it", the markers say "exactly this".
2. **Question about the data, purge at the end.** Uninstall asks interactively whether the session data (volumes, images, registry, identities, secret store) is deleted too. The answer is recorded in the plan, so the plan hash also covers that decision. When the answer is yes, the data deletion is the last step of the plan, after everything else, and goes through the same logic as `smith destroy --purge` for every session before the data root is removed. `--purge-data yes|no` is the non-interactive equivalent.
3. **Order as an explicit dependency graph**, not as a reversed list. Every uninstall step declares which steps it depends on; the plan is sorted topologically and rejects a cycle. That way the order cannot be broken by accident when a step is added. The graph is written down below.
4. **System packages stay.** `rootlesskit`, `slirp4netns`, `passt`, `fuse-overlayfs`, `uidmap`, `nftables`, `openssh` are host dependencies, not part of the Smith installation; uninstall lists them in the report and does not touch them. This also holds for artifacts from the static tarball that setup put into a system path when something else uses them too; they are deleted only if their SHA-256 matches the manifest and setup put them there.

```mermaid
flowchart TD
    sessions["sessions<br/>stop all sessions, shut down relays"] --> services["services<br/>disable --now smithd, egress, nft, ingress@"]
    services --> nftables["nftables<br/>delete table smith_egress, smith_ssh"]
    services --> sshd["sshd<br/>drop-in, fenced part of sshd_config, reload"]
    services --> docker["rootless-docker<br/>as smith-runtime: stop docker, setuptool uninstall"]
    services --> units["systemd-units<br/>rm units and slice drop-ins, daemon-reload"]
    docker --> linger["linger<br/>disable-linger"]
    docker --> dirs["directories<br/>/etc/smith; state dir only with purge"]
    linger --> subids["subids<br/>del-subuids, del-subgids"]
    subids --> accounts["accounts<br/>userdel only created; groupdel smith-control"]
    dirs --> accounts
    units --> binaries["binaries<br/>rm only if SHA-256 matches the manifest"]
    accounts --> state["state<br/>copy to /var/tmp, then delete"]
    binaries --> state
    nftables --> state
    sshd --> state
    state --> purge["purge (only with a yes answer)<br/>destroy --purge per session, data root, registry, secrets"]
```

Without purge the `smith-runtime` account is **not deleted** because its home holds data; it stays and is reported. With purge `userdel -r` runs in the `purge` step, after `state`.

## Implementation (6 September 2026)

- `internal/setup/manifest.go`: `Manifest` in the setup-state (`installed`), `Fenced`/`StripFenced`, merging of `created` marks on a repeated apply (`Inputs.Previous`).
- `internal/setup/plan.go`: the install plan fills the manifest while it builds the steps; the `sshd_config` `Include` goes inside the fence; `Step.DependsOn`, `Plan.Kind`, `Plan.Uninstall`.
- `internal/setup/uninstall.go`: `BuildUninstall` with the dependency graph (`orderSteps`, topological sort, rejects a cycle and an unknown dependency), `guardedRm` (deletion only with a matching SHA-256), steps tolerant of something already removed.
- `internal/setup/apply.go`: `HashFile` fills the checksums of the copied files before the state is written; the uninstall plan does not write the state, the `state` step is a command (copy then `rm`).
- `internal/hostfacts`: the markers `SmithFenceBegin`/`SmithFenceEnd` and `SSHD.SmithFenced`.
- `cmd/smith/setup.go`: `--uninstall`, `--purge-data yes|no`, `--client`; the data question when the flag is not given; `--apply` without an answer is rejected.
- Purge mechanism: at the moment of the purge `smithd` and rootless Docker no longer run, so the data is deleted as a whole (`userdel -r smith-runtime`, `rm -rf` of the state and config directories) instead of `destroy --purge` per session; the outcome is the same, and the step is last as decided.

## Addendum after the review (7 September 2026)

- Commands that uninstall and install run as `smith-runtime` go through `systemd-run --machine=<account>@.host --user --pipe --wait --collect --quiet`, not through `machinectl shell`, because the latter does not pass on the exit code (man machinectl), so a failed `dockerd-rootless-setuptool.sh` would pass as a success. Verified on the host: the exit code is passed on, `XDG_RUNTIME_DIR` and the session bus are set.
- The copy of the setup-state before deletion goes to `/var/lib/smith-uninstall-state.json` (root only), not to `/var/tmp`.
- Graph: `accounts` also depends on `sshd` (the drop-in names the accounts), `binaries` on `rootless-docker` (the setup tool is one of the downloaded files).
- Leftovers: empty download directories and `images/` are removed; the operator and the relay account are removed from the `smith-control` group when the group existed before setup.

## Addendum, 7 September 2026 (the operator's `~/.ssh/config`)

The first production pass showed that the manual `Include ~/.ssh/smith.conf` line is not just an inconvenience: without it `smith attach` and `smith code` fail with `Could not resolve hostname smith-<session>`, which looks like a DNS problem but is not. Decision: the same rule this ADR already applies to `sshd_config` also applies to the operator's `~/.ssh/config`. `setup --client` writes the `Include` inside the fence `# BEGIN smith` / `# END smith`, at the top of the file (because an `Include` inside a `Host` block applies only to that block), idempotently; a manually added line is only fenced where it stands; `--no-ssh-config` skips the change. `--uninstall --client` removes exactly the fenced block, and leaves an unfenced line to the operator. The file is written atomically with mode 0600.

In addition, `--client` recognizes a key whose private half is in the SSH agent (only `.pub` on disk) and does not generate a new pair over it; `--uninstall --client --purge-data yes` does not delete such a `.pub`, because setup did not create it.

## Terminology note (8 September 2026)

The word **session** in this document means what since ADR-0015 is called a **sandbox**: one isolated environment with its own volumes and boundary, in which one runtime (a container or a microVM) runs. The text was not rewritten, because it describes the decision as it was made; the vocabulary is fixed in ADR-0015.

## Addendum, 22 September 2026 (ADR-0017, installation modes)

The installation manifest records `mode`: `tarball` or `package`; an empty value is a manifest written before the field existed and means tarball. In package mode the manifest records neither the binaries nor the distribution packages, because the package manager owns them, and uninstall never deletes, overwrites or lists for deletion any file under the package's unit directory (`paths.Unitdir`) or under its binary directories, whatever the manifest says; such an item is reported and skipped. The host drop-ins `/etc/systemd/system/<unit>.d/50-smith-host.conf` are setup files in both modes: written under the `systemd-units` step with the checksum of what was written, deleted with a checksum check, and every deletion is followed by removal of the then empty `<unit>.d` directory. The `units` list still means "units that setup turned on" and runs `systemctl disable --now`; which unit files are deleted is decided only by the `files` list. Docker's rootless scripts on Arch stay a setup download under `/usr/local/libexec/docker-rootless` in both modes and are deleted by checksum as before. The mode that decides the uninstall plan is the one from the manifest, not the one from the running build; a mismatch is reported. Acceptance P07 in package mode: after `setup --uninstall`, `pacman -Qkk`, `dpkg -V` and `rpm -V` are clean and no `50-smith-host.conf` remains.

## Addendum, 22 October 2026 (shell completion, ADR-0017)

The tarball installation writes the command completion scripts under `/usr/local/share` into the manifest, under the `completions` step. Uninstall deletes them with a checksum check, and the directory of each script and its parent only when they are empty. `install --client` can, with the operator's consent, add one fenced line at the end of `.zshrc`. For `.zshrc` the same rule holds as for `~/.ssh/config`: `uninstall --client` removes exactly the fenced block, and leaves an unfenced line to the operator. The bash and fish scripts that `install --client` writes into user directories carry a marker, and `uninstall --client` deletes only those. The details are in the ADR-0017 addendum of 22 October 2026.

## Addendum, 30 October 2026 (VM backend, ADR-0037)

For the VM backend uninstall gets: the `sessions` step also shuts down VM runtimes (QMP `system_powerdown`, then the transient units); the `accounts` step removes `smith-runtime` from the `kvm` group through `@if-member` (T-0030) before `userdel`; the `data` step by default keeps `/var/lib/smith/sandboxes/*` (virtiofs directories and `docker.qcow2`), `images/vm/` and `tools/` until `--purge-data`, with the size printed, because VM data is much larger than named volumes. If `setup` adds a udev rule for `/dev/vhost-vsock` on some distribution, it goes into the manifest and is removed by it. Acceptance stays the same: `doctor` after uninstall shows no traces.

Implemented on 7 November 2026 (ADR-0037 slice 4): the manifest gets `runtime_in_groups` (groups setup did not create, but to which it added `smith-runtime`; today `kvm`) and `vm_backend` (installation planned with `backends.qemu.enabled`); the `sandboxes` step of uninstall runs `@stop-runtime-vms ACCOUNT UID` (QMP `system_powerdown` on every `/run/user/UID/smith-vm/*/qmp.sock`, waiting up to 30 s, then `systemctl --user stop smith-vm.slice` as the account) before `@stop-runtime-containers`; the `accounts` step removes the memberships from `runtime_in_groups` through `@if-member` before any `userdel`; the description of the `state` step names the VM data that stays without `--purge-data` (`sandboxes/`, `images/vm/`, `tools/`) and how to see its size; a udev rule was not needed on any supported distribution (the devices are `root:kvm`, membership in the group is enough).

## Addendum, 23 November 2026 (current command, flags that were not built)

`smith setup --uninstall` is the command `smith uninstall` since ADR-0025 D9, with the flags `--apply`, `--approved`, `--purge-data yes|no`, `--client`, `--diff` and `--state` (`cmd/smith/setup_uninstall.go`, `internal/setup/uninstall.go`); `setup --client` and `--no-ssh-config` are on `smith install`. Three flags of the proposal were not built: `--force` (step 1), `--export-first DIR` (step 7) and `--from-plan` (work estimate). The first step is called `sandboxes`; it stops `smithd` and then the runtimes of the runtime account, it does not ask `smithd` to stop them. The development loop is `task build` (ADR-0023) and `smith install --reapply` (ADR-0018 §11).
