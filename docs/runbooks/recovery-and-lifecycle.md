# Runbook: recovery, upgrade, uninstall and a lost device

Date: 6 September 2026 | Applies to handover chapter 25 and milestone M9 | The commands are an implementation contract; everything that changes the host needs operator approval.

Rules that apply everywhere: Smith never restarts an agent on its own, never shuts down healthy sandboxes because of a problem in one, and never deletes data without explicit confirmation. Every command that changes state has `--dry-run` or a plan before it applies.

## 1. The daemon does not come up

1. `systemctl status smithd` and `journalctl -u smithd -n 200` (or the logs of a development run).
2. `smith doctor` still works without the daemon: it checks the configuration, the image lock, host facts and setup drift.
3. Common causes and what they mean:
   - `secret store is not usable`: `<state_dir>/secrets` is not 0700 or is not owned by the daemon's account. Fix the permissions; do not change the owner to root.
   - `rootless docker` checks: the daemon rejects a rootful endpoint and an unknown socket UID; check `SMITH_TEST_DOCKER_HOST` or `runtime.docker_endpoint`.
   - `registry` errors: the database is under `<state_dir>/registry.sqlite`; a migration makes a backup `registry.sqlite.bak-<from>-<to>` before it changes the schema.
4. After a successful start the daemon runs `Startup` on its own: it deletes the locks of the previous instance, fails operations that were in flight and runs reconciliation. No runtime is shut down along that path.
5. The control socket opens **before** reconciliation, so the daemon is reachable right away. While reconciliation runs, every command except `smith info` returns `smithd is starting up and still reconciling sandboxes`; that is a normal state, not an error. `smith info` answers even then and confirms that the daemon runs.
6. At boot `smithd` waits up to 90 seconds for the runtime account's rootless `docker.sock` and writes this to the log (`waiting for the runtime account's docker socket`), because rootlesskit and dockerd start after the user manager. A socket owned by another UID or a rootful endpoint is rejected right away, without waiting.
7. `systemctl restart smithd` does not drop live SSH, VS Code and Herdr connections. Each relay is a transient unit in the user manager of the runtime account (ADR-0008): `sudo -u smith-runtime XDG_RUNTIME_DIR=/run/user/<uid> systemctl --user list-units 'smith-ingress-*'` lists them, and `smith doctor` says through the `relay-launcher` check whether that path works. When there is no user manager, the relays are children of `smithd` and survive thanks to `KillMode=process` in the unit; then `systemctl stop smithd` leaves them running, so they are shut down through `smith stop <sandbox>` or uninstall.
8. If `smith doctor` reports `relay-launcher` FAIL, the user manager of the runtime account runs without linger. Then the manager and all relays die with the last sandbox of that account; `loginctl enable-linger <runtime account>` or another `smith install --apply` fixes it.

## 2. The sandbox is in an unclear state

```sh
smith inspect NAME --json
smith reconcile
smith doctor --auth
```

- `runtime FAILED` after an OOM: `smith inspect` shows `OOMKilled`; raise the limit in the configuration or reduce the load, then `smith start NAME`.
- `agent FAILED`: the runtime runs, the agent does not. `smith logs NAME` shows the runtime output; `smith agent resume NAME` tries again. If the cause is auth, the message carries a code (`AUTH_*`) and instructions; if the cause is the agent setup, `smith inspect NAME` shows `agent setup` and `setup conflicts`, and `docs/runbooks/agent-setup.md` section 6 says what to do next.
- `RECOVERY_REQUIRED` on an agent execution: the daemon crashed in the middle of a launch or switch and found a process it cannot attribute to that launch. `smith agent stop NAME` then `smith agent resume NAME` records a fresh record.
- Stuck lock: a lock has a TTL and expires; `smith reconcile` reports how many expired. A lock is never taken by force while an operation runs.

## 3. Leftover resources

```sh
smith gc            # list only
smith gc --apply    # removes what is listed
```

Listed are runtimes without a live sandbox or replaced by a newer run, volumes of removed sandboxes and port leases without an owner. Volumes of a live sandbox are never listed: for them there is `smith destroy NAME --purge` with ID confirmation.

Several sandboxes at once (ADR-0022):

```sh
smith prune --project NAME                  # list only: what --apply would stop and remove
smith prune --project NAME --apply          # stop then destroy for each; data stays
smith prune --all --purge --apply           # all sandboxes on the host, with data; asks you to type all
```

Without `--project`, a project context (folder binding, `SMITH_PROJECT`) or `--all` the command refuses. A live runtime is stopped first. With `--purge` the same protection applies as for `destroy --purge`: a sandbox whose work from a local folder has not been returned is skipped and stays as it was, the others are deleted, and the exit code is non-zero. Without a terminal `--apply` requires `--yes`. `prune` does not touch what `smith gc` lists; after it `smith gc` shows what was left over. `smith destroy --all` is the same as `smith prune --all --apply` (ADR-0024).

The same operation over all sandboxes on the host (ADR-0024), regardless of the folder you type in:

```sh
smith stop --all          # list, prompt [y/N], then stop everything that runs; without a terminal needs --yes
smith resume --all        # after a reboot: start stopped ones, unpause paused ones; does not ask
smith agent stop --all    # agents only; asks for confirmation like stop
smith agent resume --all  # agents in runtimes that run; does not ask
```

The list says which sandbox is skipped and why (`already stopped`, `not running`, ...); skipping is not an error. Each sandbox goes the same path as a single command, the failure of one does not stop the others, and the exit code is the category of the first failure; running the same command again finishes the rest. `stop`, `pause`, `agent stop`, `upgrade --apply` and `destroy` with `--all` ask for confirmation or `--yes`; `start`, `resume`, `unpause` and `agent resume` do not ask.

### Which conversation a resume continues

A stop, a switch, an upgrade and a resume continue the conversation the agent was last in, also after a `/clear` or a `/resume` in Claude Code (ADR-0005); `smith inspect NAME` shows it in the `conversation` row a moment after the change. To start over from outside, `smith agent stop NAME` and `smith agent resume NAME --new-conversation`.

- The conversations before a `/clear` stay in the sandbox's home; `/resume` in Claude Code lists them.
- A resumed conversation keeps the model it last used. One begun with `/clear` has none until its first answer, so a restart before that continues it on the sandbox's start model (`--model` at create), if it has one, not on a model picked with `/model`.
- Only the agent Smith launched counts. Claude Code sessions you open in other panes, and background sessions, have conversations of their own that Smith does not resume.
- A `/clear` made while smithd is down is known to Smith only after the next prompt. When a restart before that brings the earlier conversation back, `/resume` in Claude Code leads to the other.
- An agent launched by a smithd older than this reports nothing until its next launch, which still continues the recorded conversation: pick the right one with `/resume` once, and Smith keeps it from there.

## 4. Upgrading the image or the provider CLI

The whole flow is in the `smith upgrade NAME` command. Without `--apply` it only reports the preflight and does not touch the sandbox; with `--apply` it stops the sandbox, makes a backup export, re-pins it to the new image, starts it and checks that the conversation continues with the same native ID. If the start on the new image fails, it restores the old pin and starts the sandbox again, so a failed upgrade does not leave the sandbox without a working image.

1. Record the current state: `smith list --json`, `smith inspect NAME --json` for the important sandboxes, `smith lock verify`.
2. Raise the pin in `images/versions.lock.yaml`, build the image on the operator's daemon (`smith-imagebuild`) and move it into the daemon of the `smith-runtime` account with `smith image import REF --from-docker unix:///run/user/<uid>/docker.sock`; `smith lock verify` must be clean. Another `sudo smith install --apply` refreshes the installed copy of the lock file.
3. Preflight on one sandbox: `smith upgrade NAME --image REF`. Read the check table; a `fail` is resolved before going further.
4. Apply on that one sandbox: `smith upgrade NAME --image REF --apply`. The output must say that the smoke check passed and give the backup path.
5. Only after a successful sample repeat it for the others. Do not do a bulk upgrade until one sample has passed. For the others: `smith upgrade --all --image REF` shows the preflight of all in one table (a sandbox that already runs on `REF` is skipped), and `smith upgrade --all --image REF --apply` after confirmation goes one by one, each with its own backup and rollback (ADR-0024); a sandbox returned to the old image is reported as `rolled back`, the others go on.
6. If the upgrade reports `rollback`, the sandbox is on the old image and runs; the problem is in the new image. The backup from step 4 is restored as `smith import FILE --name NEW` and does not depend on whether the old image still exists.
7. If the new provider CLI changes behavior, `docs/observations/*-compatibility.md` gets a new row; unconfirmed semantics are reported as `unverified`, not as supported.

```mermaid
flowchart TD
    P["smith upgrade NAME --image REF"] --> C{"preflight clean?"}
    C -- no --> F["resolve failed checks<br/>do not touch the sandbox"]
    C -- yes --> A["--apply"]
    A --> S["stop"] --> B["backup export"] --> R["re-pin to the new digest"] --> U["start"]
    U --> OK{"start succeeded?"}
    OK -- no --> RB["restore the old pin<br/>start again"] --> END2["sandbox runs on the old image"]
    OK -- yes --> SM{"same conversation?"}
    SM -- no --> W["smoke check failure reported<br/>operator decides"]
    SM -- yes --> END1["upgrade accepted<br/>the other sandboxes can go"]
```

Backups that the upgrade makes live in `<state_dir>/backups/` with 0600 permissions and, like every export, contain no credentials. The operator deletes them; Smith does not rotate them.

## 4a. A failed setup apply

`smith install --apply` stops at the first step that fails and prints the output of that step. The setup-state is written as partial (`partial: true`, `failed_step`), with the manifest of the finished steps and the files the failed step had already written. Three ways forward:

1. **Fix and retry** (default): remove the cause, `smith install` for a new plan (the host changed, so the hash is different), `sudo smith install --apply --approved <hash>`. The plan is idempotent; accounts from an interrupted apply carry the GECOS stamp `Smith <name>` and stay recorded as Smith's.
2. **Remove**: `sudo smith uninstall --apply --approved <hash>` from the partial state deletes exactly what is recorded; an sshd that was never enabled is not stopped.
3. **Manual rollback**: the list of commands that the CLI prints below the output of the failed step; used only when neither of the two above is possible.

`smith doctor` reports a partial state as FAIL until 1 or 2 is done.

## 5. Uninstall

The whole flow is in the `smith uninstall` command (ADR-0014). It works from the install manifest that `smith install --apply` writes into the setup-state: it deletes only files whose SHA-256 still matches what setup put there, only the accounts and groups that setup created, and from `/etc/ssh/sshd_config` only the block between the markers `# BEGIN smith` and `# END smith`. The step order is a dependency graph, not a list, so adding a step cannot break it.

1. Plan without changes, as the operator:

   ```sh
   smith uninstall
   ```

   The command asks whether the sandbox data is deleted too (volumes, images, registry, identities, secret store, configuration). The answer goes into the plan, and so into the plan hash; `--purge-data yes|no` is the same answer without the prompt. `--diff` shows the exact content of `sshd_config` after the fence is removed. Without purge the `smith-runtime` account stays, because its home `/var/lib/smith-runtime` holds every volume and image; the plan says so and lists the paths.

2. Apply, as root, with the hash from the plan:

   ```sh
   sudo smith uninstall --purge-data no --apply --approved <hash>
   ```

   Order: stop `smithd` and all containers, disable the Smith units, delete the nftables tables, the sshd drop-in and the fenced block, `dockerd-rootless-setuptool.sh uninstall` as `smith-runtime`, stop the remaining processes of that account, delete the unit files and the slice drop-in, linger and subid ranges, generated files in `/etc/smith`, the accounts setup created, the binaries and the command completion scripts under `/usr/local/share` with a checksum check, then the setup-state (copied to `/var/tmp/smith-uninstall-state.json`, then deleted). With `--purge-data yes` the last step deletes `smith-runtime` with its home, `/var/lib/smith` and `/etc/smith`.

3. Client files, as the operator:

   ```sh
   smith uninstall --client
   ```

   Deletes `~/.ssh/smith.conf`, `~/.ssh/smith_known_hosts` and the registry of remote hosts; the key `~/.ssh/id_ed25519_smith` only with `--purge-data yes`. From `~/.ssh/config` it removes the fenced `Include` block that `--client` wrote; an `Include` that the operator wrote themselves and never let setup fence stays theirs and is only mentioned. A `.pub` without a private key (key in the agent) is not deleted even with purge, because setup did not create it. The same applies to command completion: from `.zshrc` it removes only the fenced line that `--client` added, and it deletes the bash and fish scripts only if they carry the `--client` marker. Laptops registered with `smith remote add` keep their entry in their own registry; it is deleted there.

4. Evidence: `smith doctor` after uninstall must not find Smith accounts, units, nftables tables or an sshd drop-in.

What uninstall deliberately does not touch: distro packages (`rootlesskit`, `slirp4netns`, `passt`, `fuse-overlayfs`, `uidmap`, `nftables`, `openssh`) are host dependencies and are listed in the plan; `/var/empty` is shared with other services; a file that the operator changed after setup is kept and named in the output instead of being silently deleted. A setup-state without a manifest (created before ADR-0014) blocks the plan: run `sudo smith install --apply` once more so that the manifest is written, or remove things by hand in the order above.

The development loop does not need uninstall: `smith install --apply` is idempotent, so another plan over an installed host contains only the new binaries and a service restart.

## 6. Sandbox export and import

```sh
smith stop NAME
smith export NAME --out /path/sandbox.tar
smith import /path/sandbox.tar --name NEW --dry-run
smith import /path/sandbox.tar --name NEW
```

The archive carries the workspace and the persistent home without vendor auth paths, keys and files with credential names, plus a manifest with the conversation identity and the profile names as information. Credentials, auth grants and host policy do not travel: on the new host they are approved again (`smith auth ...`, `smith project auth allow`, `smith setup bind`). Instructions and transcripts can contain text that the user pasted there, so the archive should be reviewed before sharing.

## 7. Lost or stolen device

The device holds a device key for SSH access to sandboxes and possibly an operator key for the control channel.

1. `smith access key list` and identification of that device's keys.
2. `smith access key revoke DEVICE --disconnect` for each: the manifest is published again right away, and `--disconnect` drops the live connections of the sandboxes that key could reach (it also affects other devices of those sandboxes).
3. If the device had an operator key (`remote-control` scope), revoke it too; without it the remote CLI can no longer open a channel.
4. If the device could read a secret (for example from a transcript), follow `auth-profiles.md` section 5: disable, stop the affected sandboxes, upstream revocation, new import.
5. `smith doctor` and `smith access key list` confirm the state at the end.

Revocation is local access control: it prevents future authentication, but it does not undo what the device already took.

## 8. What Smith does not promise

- That after revocation or rotation the old secret is gone from process memory, a snapshot or an earlier backup.
- That an export contains nothing sensitive: known paths and names are excluded, not arbitrary text.
- That `gc --apply` can bring back deleted volumes: before it there is `smith gc` without `--apply`.
