# ADR-0013: What `smith setup` generates instead of the operator; no development mode

Status: ADOPTED (operator, 6 September 2026) and implemented, reshaped after ADR-0014; amended 20 October 2026 (the image refresh builds one layer in the daemon of the `smith-runtime` account without network, ADR-0027), corrected 22 October 2026 (deletion through Smith also removes the intermediate layers, T-0005); amended 22 October 2026 (`smith install` builds a new full image when the full build inputs change and starts a refresh right after the import, T-0003); the commands are `smith install` and `smith uninstall` since ADR-0025 D9, and one `smith install` runs the whole sequence since ADR-0018 D9 (addendum of 23 November 2026) | Date: 6 September 2026 | Relates to ADR-0004, ADR-0007, ADR-0014, handover chapters 6, 10, 23

## Context

The first proposal of this ADR was a non-root `smith setup --dev` mode that would generate the configuration, directories, user unit, image and SSH key in the operator's home, so that the development quickstart would not need files written by hand. The operator noticed that the home variant is not a simulation of everything production has (accounts, nftables, sshd, slice limits), so the question became: what is really gained and what is lost.

The answer is recorded below ("Why production needs root"). Conclusion: root is not needed for functionality but for the trust boundary, and exactly once, for `smith setup --apply`. With `smith setup --uninstall` (ADR-0014) the operator's real flow is a production installation on their own host, development, and clean removal when needed. A development mode has nothing to solve there.

The review also found two holes in the production path that do not depend on the development mode:

1. **The lock file is not installed.** The generated config carries `runtime.image_lock: images/versions.lock.yaml`, relative to the config directory, so `/etc/smith/images/versions.lock.yaml`. No plan step writes it, so `smith doctor` and `smith lock verify` cannot find the lock after a production setup.
2. **The image does not reach the daemon of the `smith-runtime` account.** `smith-imagebuild` builds against the current user's socket. The production `smithd` runs as `smith-runtime` and uses its rootless daemon, whose socket the operator cannot open.

## Decision

| Item | Decision |
| --- | --- |
| `smith setup --dev` | **not done**. A second branch of the plan, a second setup-state and a `doctor` with two profiles for a case the operator no longer has. Integration tests do not depend on it: the harness builds the config in Go and targets the operator's rootless daemon, which after a production installation lives in parallel with the daemon of the `smith-runtime` account. |
| Lock file | setup installs a copy of `images/versions.lock.yaml` into `/etc/smith/images/versions.lock.yaml` and writes the absolute path into the generated config; reapplying refreshes the copy. The file is in the manifest as generated (not operator-owned). |
| Delivery of the image into the daemon of the `smith-runtime` account | `smith image import`: the operator builds the image on their own daemon (`smith-imagebuild`), and the command transfers it through the control channel into the daemon of the `smith-runtime` account in chunks limited to the protocol line size; the daemon assembles it into a temporary file under the state directory and hands it to the backend (`ImageLoader`, Docker `images/load`). No network and no shell for `smith-runtime`, the digest is checked after loading. The alternative, a build as `smith-runtime`, was rejected because it gives that account network egress and tools it otherwise does not need. |
| Code change loop | reapplying `smith setup --apply` restarts `smithd` and `smith-egress` only when their binary was replaced (it checks whether `/proc/<pid>/exe` still points to the installed file). The plan hash stays the same because the plan records paths, not contents, so the loop is `make build && sudo smith setup --apply --approved <hash>`. |
| The operator's client key | `smith setup --client` as the operator: generates `~/.ssh/id_ed25519_smith` if it does not exist (Ed25519, `ssh-keygen` asks for a passphrase) and prints the `Include` line. `~/.ssh/config` is not changed (handover chapter 6). The plan has a matching non-root step that `Apply` reports as deferred. |
| Single-account profile | a separate decision, when and if needed; see the analysis below. |

The quickstart becomes the production one: `make build`, `smith setup`, review of the plan, `sudo smith setup --apply --approved <hash>`, `smith setup --client`, `smith-imagebuild`, `smith image import`, `smith create`.

## Why production needs root, and what "production without sudo" would mean

Root is not needed for functionality, but for the trust boundary. Of the thirteen steps of the root plan, twelve need root, and each buys exactly one thing.

| Plan step | What root buys | Without root | Can it be made up for |
| --- | --- | --- | --- |
| `accounts`, `subids`, `linger` | The agent and `smithd` run under `smith-runtime`, an account without a shell, home data, keys and membership in the `docker` group. Container root in rootless Docker maps to the UID of the daemon owner, so a container escape ends up as that account. | A container escape or a compromised `smithd` ends up as the operator: the whole home, SSH and cloud secrets, rootful Docker if the operator is in the `docker` group. | No. UID separation cannot be made without root. |
| `nftables` | Egress ban by `meta skuid smith-runtime` (ADR-0002): the agent does not reach the LAN, VPN or host services, regardless of the Docker network driver. | A rule by UID does not tell the agent from the operator; to apply to the agent, it would also apply to the operator's desktop. | Partly: rules inside the RootlessKit netns (the operator owns it) restrict containers, but they live as long as the daemon and fall together with it; there is no second layer that survives a compromise at the `dockerd` level. ADR-0009 rejected that variant (option C). |
| `sshd`, `binaries` in root paths | The gateway and the operator relay as separate accounts on the host sshd; an `AuthorizedKeysCommand` that sshd accepts only from a root-owned path. | The operator's own sshd on a high port works, but the forced command and the gateway run as the operator; sshd rejects a helper in a user path as `Unsafe AuthorizedKeysCommand`. | Technically yes, security-wise no: a compromised gateway is a compromised operator. |
| `systemd-units` (slice limits) | Aggregate limits over the `user-<uid>.slice` of the `smith-runtime` account, so sessions do not eat the workstation. | Limits on the operator's slice would also choke the desktop. | Yes: a user sub-slice (`systemd-run --user --slice smith.slice` with `MemoryMax`, `CPUWeight`, `TasksMax`), cgroup v2 is delegated to the operator; ADR-0007 already uses it for tests. |
| `directories`, `state`, `services` | Root-owned config, setup-state and units that neither the agent nor an operator process can change. | Config and setup-state are in the operator's home; anything that runs as the operator can change them. | Partly: drift detection works, but does not protect against a process with the same UID. |
| `rootless-docker` for `smith-runtime` | A separate daemon, storage and socket that the operator's processes do not see. | The operator's daemon; every operator process sees the socket and all volumes. | Not without a separate account. |
| `packages` | One-time; does not depend on the model. | The same: packages need root in any case. | Not a question of the model. |

What is **gained** without sudo: no changes on the host outside home, removal is `rm -rf` of two directories and one user unit, it works on a machine where the operator is not an admin, no drift model for accounts, no five system accounts.

What is **lost**: the second layer. All that remains is the container boundary (user namespace, seccomp, cap-drop, no-new-privs, read-only rootfs). That protects against an agent that misbehaves, not against an agent that finds a container escape. Handover chapter 4 names the protected resources: the operator's home, the desktop session, SSH and cloud secrets, other projects, LAN and VPN services. None of them can be protected from a process that runs under the same UID as the operator.

**Sudo is needed once**, for `smith setup --apply --approved <hash>` after a reviewed plan and diff. Everyday work never needs sudo; that is already the design from handover chapter 6.

### Single-account profile, if it is ever needed

For an operator who wants to work on their own workstation without system accounts, this can be a supported, documented profile: everything that can be made up for without root (user sub-slice limits, linger for the operator, nft inside the RootlessKit netns, a user sshd on a high port), and `doctor` and the acceptance report explicitly say which guarantees do not hold (UID separation, host-level egress, gateway separation) as a permanent WARN and `unsupported`, not as FAIL or `not-tested`.

| | Root production | Single-account |
| --- | --- | --- |
| Sudo | once, with a reviewed plan | never |
| A container escape ends up as | `smith-runtime` (no data) | operator |
| Egress ban | host nftables by UID | nft in the RootlessKit netns, the same level as the daemon |
| Laptop access | host sshd, gateway account | user sshd on a high port, as the operator |
| Aggregate limits | `user-<uid>.slice` of the runtime account | user sub-slice |
| Removal | `smith setup --uninstall` | `rm -rf` of the home paths and the unit |
| Intended for | several people, several projects, a LAN with services | one operator who knowingly accepts the risk |

## What the operator still does

- One line `Include ~/.ssh/smith.conf` in `~/.ssh/config`.
- Approval of the plan and `sudo smith setup --apply --approved <hash>`.
- Building the image on their own daemon and `smith image import`.
- Credentials: `smith auth add` stays interactive by design (ADR-0011).

## Consequences

- `docs/runbooks/quickstart.md` is the production quickstart for one host; the development quickstart in home is withdrawn.
- `doctor` does not get a development profile; the T2 items stay WARN with the same text until batch 2.
- Risk: `smith image import` transfers gigabytes through the control channel in chunks; that is slower than a direct `docker load`, but needs neither network nor a shell for `smith-runtime` and also works over `--remote`.

## Implementation (6 September 2026)

- Lock file: `Inputs.LockContent`, a copy in `<config dir>/images/versions.lock.yaml`, `runtime.image_lock` in the generated config points to it; in the manifest as a generated file.
- Restart on re-apply: the primitive `@restart-if-replaced UNIT BINARY` in the `services` step (checks `/proc/<pid>/exe`).
- `smith setup --client`: the key and the `Include` line; a non-root `client` step in the plan, `Apply` reports it as deferred.
- `smith image import`: `backend.ImageLoader` (docker `images/load`, the fake parses `manifest.json`), engine `ImageLoad`/`ImageSave`, control methods `image.import.begin|chunk|commit|abort`, an upload registry in the daemon (`internal/daemon/imageimport.go`) with a size limit, sequential offsets, a SHA-256 check before loading and expiry of abandoned uploads; the CLI reads an archive or a `docker save` stream from the local daemon.
- All plan commands are plain argv: fenced primitives (`internal/setup/primitives.go`) replaced `sh -c` in both the install and the uninstall plan, so the test that forbids shell metacharacters in the plan applies to both.

## Terminology note (8 September 2026)

The word **session** in this document means what since ADR-0015 is called a **sandbox**: one isolated environment with its own volumes and boundary, in which one runtime runs (a container or a microVM). The text was not rewritten, because it describes the decision as it was made; the vocabulary is fixed in ADR-0015.

## Addendum, 20 October 2026 (the image refresh builds in the daemon of the `smith-runtime` account)

The decision above rejected a build as `smith-runtime` because it would give that account network egress and tools it otherwise does not need. The daily refresh from ADR-0027 D3 still builds in that daemon, because it must work without the operator, and the reason for the rejection does not apply there:

- There is no build and no network, and nothing is pulled. A container of the last full image is created and never started; the executables are copied into it, and a commit with labels gives exactly one new layer. The first version did a Dockerfile build (`FROM`, `COPY`, `LABEL`, `networkmode=none`), but on the reference host on 20 October 2026 it left intermediate layers, among them the layer with the copied files, which deleting the finished image does not remove. Correction of 22 October 2026 (T-0005): deletion through Smith (`noprune=0`) does remove those intermediate layers too. The commit stays, because it gives one layer and there are no intermediate layers even while the image exists. The same day (T-0003, point 6 of the addendum below) Smith deletes refreshed images without their parents (`noprune=1`); the intermediate layers of the old refresh on the reference host are gone.
- Before that, smithd downloads the executables through smith-egress, under its own identity `00000000-0000-4000-8000-000000000002` and only from a fixed list of hosts in the code. It verifies them by signature or checksum (ADR-0027 D2, D3), the same way the MCP gateway already goes out through the proxy (ADR-0025 D10).
- The account gets no new tools and no egress right beyond the proxy; the nftables rule stays the same.
- The smoke test runs in a container without network and without capabilities, with a read-only root, under user 65534. The tag moves only when the test passes.

The full build stays as described above: `smith install` and `smith-imagebuild` in the operator's daemon, then `smith image import`. The operator accepted this addendum on 20 October 2026 ("I agree with your question before step 3").

## Addendum, 22 October 2026 (`smith install` builds a new full image when the inputs change, T-0003)

The `image` phase in `smith install` built only when the tag did not exist on the runtime daemon. The tag is fixed in the lock (`smith-runtime:ubuntu-26.04-v1`), so after a change of the helpers, the base image, the component pins or the recipe, install built nothing. On the reference host on 11 October 2026 this had to be worked around with a manual build and `smith image import`. On 22 October 2026 the new supervisor from ADR-0029 did not make it into the image because of this (T-0002, D2).

1. **The full build records its inputs.** `images.Build` computes SHA-256 over exactly what it sends to Docker: the recipe name, the build arguments and the context files (the name, mode and checksum of each file). The result goes onto the image as the label `smith.image.inputs`, together with one label for each part:
   - `.base`: the base image with its digest;
   - `.components`: the other build arguments, so the URL, SHA-256 and version of each component;
   - `.helpers`: the helpers under `context/bin/` and the build argument `UNPINNED`, which lists the helpers that differ from the pin;
   - `.recipe`: the other recipe files (Dockerfile, settings, seed).

   The labels go through the build request, not through the Dockerfile, so no recipe can leave them out. The packages the recipe installs through apt follow the Ubuntu archive snapshot from the lock (`image.apt_snapshot`, build argument `APT_SNAPSHOT`, part of `.components`; addendum of 25 October 2026, T-0023); until then they were neither pinned nor part of the inputs.
2. **Install compares the full build, not the refresh layer.** `image.status` returns the ID of the full build and its input labels. For a refreshed image (`smith.image.refresh-of`) that is the full build below it; when that one is gone, the labels of the refreshed image are used, because the commit inherits the labels of the full build. Install asks `smith-imagebuild --print-inputs interactive`, with the same lock (`--lock`, the one the tag comes from) and the same options as the build, which inputs a build would produce now. That command collects the helpers the same way as the build and builds nothing. The build now also gets `--lock`, so the tag, the comparison and the build come from the same lock. The inputs are computed as with `--allow-unpinned-helpers`: a build that the pin policy accepts even without that option leaves nothing unpinned, so it gets the same inputs in both cases.
3. **When the inputs differ, install builds and imports a new full build and says why:** "the helper programs changed", "the base image is new", "the pinned components changed", "the image recipe changed", and for an image made before this addendum "the image does not record what it was built from". The first `smith install` after this change therefore rebuilds once on every host.
4. **An existing image never fails install.** When it cannot compute the inputs (an installed smith without `smith-imagebuild` next to it, a source tree without Go), the image stays; install says the reason and leaves `smith install --only image` for later, the same as when there is no builder daemon. When the pin policy would refuse a new build (the helpers are not pinned, and install was started without `--allow-unpinned-helpers`), the image also stays, and install says what changed and leaves `smith install --only image --allow-unpinned-helpers`; `--print-inputs` returns a `refused` field for that. If smithd does not return the full build (it is older than this CLI), the image stays as before. An image that does not exist is still built, and a refused build is then an error, as before.
5. **After every import install starts a refresh right away** (ADR-0027 D3), when the daily refresh is on and the imported image is exactly the one the refresh maintains (`sandbox_defaults.image`). The full build carries the pins from the lock, so without this, new sandboxes would get older Claude Code and Codex until the next night. A failed refresh does not fail install: the full build stays, and `smith image refresh` goes into the list for later. Existing sandboxes stay on their image; when there are some, install suggests `smith upgrade --all`.

6. **Importing an image the runtime daemon already has only moves the tag** (finding of the trial on the reference host, 22 October 2026). After a reverted change, the third install of the trial got a byte-identical full build (`a5f901b11b81`), which the runtime daemon still held. A `docker load` of the same image in Docker 29 with the containerd store wrote a parent cycle (A -> B -> A), and deleting the refreshed layer with `noprune=0` walked that cycle endlessly; the refresh, and install with it, hung for a full 30 minutes. It was reproduced on the operator's Docker 29.9.1 too, with small images. The operator chose both protections, plus a time limit:
   - `image.import` reads `manifest.json` and `index.json` from the archive. When the runtime daemon already has every image from it, smithd only moves the tags, without `docker load`. An image is content-addressed, so the result is the same, and the cycle does not arise. The ID depends on Docker's store: the containerd store (the default in Docker 29) uses the digest of the manifest or index that `index.json` lists for the tag, and the classic store the config digest from `manifest.json`; smithd tries both. The first version checked only the config digest, so on the reference host on 23 October 2026 the import still went through `docker load`; that was fixed the same day and is covered by the integration test `TestIntegrationImportTagsAnImageTheDaemonAlreadyHas`.
   - Deleting refreshed images (the cleanup after a refresh, `smith gc`) and removing the candidate's tag go with `noprune=1`. A refreshed image is one committed layer on top of a full build that stays, so the parents need not be walked; that way deletion goes through even when a cycle already exists.
   - Every image deletion in that cleanup and in `smith gc` has a limit of one minute (`backend.RemoveImageTimeout`); an image that does not make it stays for next time, and the refresh does not hold its lock for half an hour.
   - Addendum of 23 October 2026 (T-0015): the cleanup after a refresh runs after the response, in the background, and logs every image that was left.

Points 1 to 3 and the refresh after a new full build are the proposal from ticket T-0003. Point 4 and the refresh also after the first import (when the image did not exist at all) are decisions from the implementation the same day. Without the ADR-0017 D5 addendum of the same day (the source tree always compiles the helpers, T-0004), the comparison would not see a change in `cmd/smith-session-init`, because `bin/linux-amd64` would have stayed from an earlier build.

- 25 October 2026 (T-0023, finding D-I6 of the code review): the apt packages of both recipes come from a snapshot of the Ubuntu archive (`snapshot.ubuntu.com/ubuntu/<id>`), whose id is in `images/versions.lock.yaml` as `image.apt_snapshot` and reaches the build as `APT_SNAPSHOT`. Both source stanzas (`archive` and `security`) point to the snapshot, `Acquire::Check-Valid-Until` is turned off because the snapshot's Release files are older than their validity. The snapshot host speaks only https (a Let's Encrypt certificate, verified 25 October 2026), and the bare `ubuntu:26.04` has no `ca-certificates`, so that package (with `openssl`) comes first, from the live archive; everything else from the snapshot. A stricter variant, the root CA in the recipe as part of the inputs, stays an option if needed. The argument is part of the `.components` input, so moving the snapshot triggers a full rebuild; the image carries the label `smith.image.apt-snapshot`, which `smith image status` shows. An empty argument means the live archive, only for a manual `docker build`.

## Addendum, 30 October 2026 (VM backend, ADR-0037)

`smith image import` for the VM backend transfers files (`rootfs.qcow2` and a manifest) through the same chunk transport into `/var/lib/smith/images/vm/<digest>/`, with SHA-256 per file and atomic publication of the directory; there is no `docker load`. Building the guest does not use the operator's Docker (ADR-0037 D2), and the refresh for VM does not build a layer but a tools generation (the ADR-0027 addendum of the same day).

## Addendum, 23 November 2026 (current command names)

The host installation command of this document, `smith setup`, is `smith install` since ADR-0025 D9: `smith setup --client` is `smith install --client`, and `smith setup --uninstall` is `smith uninstall`. `smith setup` now manages agent setups. `make build` is `task build` (ADR-0023). The sequence in the Decision (plan, `sudo ... --apply --approved <hash>`, client step, `smith-imagebuild`, `smith image import`) is still what happens, but since ADR-0018 D9 one `smith install` run as the operator goes through all of it, and after a new build with an unchanged plan the code change loop is `task build` and `smith install --reapply` (ADR-0018 §11).
