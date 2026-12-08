# ADR-0027: Pins for fast-moving components (Claude Code, Codex, Herdr)

Status: ADOPTED (20 October 2026, operator: D1 "OK", D2 "OK" with a question about where the channels and `min_age` live, D3 and D4 "OK" with the change that the automatic daily refresh is on by default, "we just need to check the UX of how this would look, whether it is churn or not", D5 "I agree"); D1 implemented 20 October; D2.1 (where the policy lives) and D4.1 (how the operator sees the daily refresh) accepted by the operator the same day ("I accept both"); D2 to D5 implemented the same day in five steps and verified on the reference host on 20 and 21 October with real sources through smith-egress; the Herdr pin was raised by hand to 0.9.5 the same day; on 21 October the Codex signature is verified by our own code on the standard library instead of sigstore-go, the trusted root still comes through TUF (go-tuf), see Amendments | Date: 20 October 2026 | Last change: 23 November 2026 (amendment: the values of `follow` and the daily run as built; before that 22 November 2026, herdr-core is a fourth refreshed component, ADR-0038 D6) | Related: ADR-0004 (component provenance, Herdr pin and the client on the host), ADR-0017 (the package builds the image on the host, Claude Code and Codex are not redistributed), ADR-0013 (`smith install`, `smith image import`), ADR-0010 (Claude launch and `~/.claude.json`), `images/versions.lock.yaml`, `docs/observations/agent-setup-host-check.md` (gap: `install` does not build the image when a pin changes)

## 1. Context

The image pins every component to an exact version and SHA-256 in `images/versions.lock.yaml`. The Dockerfile checks the checksum on download and records the versions in the `smith.component.*` labels. A sandbox is bound to the digest of the image it was created with, and `smith upgrade` moves it to a new image. A person raises a pin: downloads the files, checks the checksums, edits the lock, the tests and the documentation, then builds and imports the image.

Three components release much faster than we track them by hand. The numbers were checked on 20 October 2026 against the official sources:

| Component | Pin | Latest | Releases in 30 days | Channel and signature |
| --- | --- | --- | --- | --- |
| Claude Code | 2.1.296 (11 Oct) | 2.1.304 (`stable` and `latest`) | 23 | channels `stable` (about a week behind, skips releases with serious regressions, code.claude.com/docs/en/setup) and `latest`; `manifest.json` with a SHA-256 per platform and a GPG signature `manifest.json.sig`, key `downloads.claude.ai/keys/claude-code.asc` (fingerprint `31DD DE24 DDFA B679 F42D 7BD2 BAA9 29FF 1A7E CACE`) |
| Codex CLI | 0.153.4 (4 Sep) | 0.163.0 | 15 stable and 113 prerelease | GitHub "latest release"; a prerelease has `-` in its tag; sigstore bundle (keyless cosign, identity `.github/workflows/rust-release.yml@refs/tags/rust-v<ver>`, issuer `https://token.actions.githubusercontent.com`), the binary itself is signed, not the tarball; OpenAI does not document this, derived from the workflow |
| Herdr | 0.9.3 (11 Oct), now 0.9.5 | 0.9.5 | 4 | `herdr.dev/latest.json` with SHA-256, no signature; preview releases are a separate channel |

Two different problems turned out to hurt:

1. **Herdr on the host.** `smith attach` requires the local `herdr` to be exactly the same version as the server in the sandbox, otherwise it falls back to SSH (`cmd/smith/attach.go`, `chooseAttach`). Herdr does not require this. Its documentation says "Local and remote versions do not need to match once both support the stable endpoint generation" and "A version difference alone does not replace or restart a running remote server" (herdr.dev/docs/persistence-remote, verified 20 October 2026). `herdr --remote` looks at `endpoint_protocol_generation` and the server capabilities, not at the version number or `protocol`. Generation 1 exists since 0.9.0, and all releases from 0.9.0 to 0.9.5 have it (latest.json). `herdr status server --json` reports it in `capabilities.endpoint_protocol_generation`. The operator's client updates itself (`herdr update`), so our pin keeps sending it back to SSH for no real reason.
2. **Image lag.** Every raise needs a commit, and for the package also a new Smith release. The lock from the package lives in `/usr/share/smith/images/` and the operator does not change it (ADR-0017). After a new image every sandbox still needs `smith upgrade`. On top of that, `smith install` builds the image only when the tag does not exist, and the tag does not change with the pin.

The pin still has three purposes that must not go away:

- **Supply chain:** every file has a verified checksum from an official source (ADR-0004).
- **Reproducibility:** the lock tells exactly what is in the image.
- **Verified combination:** Smith depends on the CLI surface of all three components. For Claude these are `--settings`, `--mcp-config`, `--add-dir` and `--resume`, for Codex the `-c` overrides, `resume` and `codex mcp get`, and for Herdr the CLI/JSON the adapter uses.

Agents do not update themselves in the sandbox. Claude gets `"autoUpdates": false` in `~/.claude.json` (`internal/agent/claude/claude.go`). Codex only checks GitHub at most once every 20 hours and shows a banner, because it has no update action for a bare binary. The sandbox has no egress to those hosts anyway, and `/usr/local/bin` belongs to root.

## 2. Decision

### D1. `smith attach` compares compatibility, not the exact version

Native attach is used when the client and the server are the same version, or when both are Herdr 0.9.0 or newer, which means both have endpoint generation 1. In all other cases it uses SSH, as today, or an error with `--on-mismatch fail`. The error then says which side is too old: `smith upgrade` for an old image, `herdr update` for an old client.

Other changes:
- `doctor` is `pass` for a compatible client and names the version from the image; `fail` stays only for a client that cannot attach natively.
- `smith install` offers the pinned release instead of the installed client only when the client is not compatible.
- Runbooks ask for Herdr 0.9.0 or newer instead of an exact version.

This solves the operator's problem without any change to the pins and can happen right away, independently of D2 to D5.

### D2. The lock gets a follow policy, and the exact pin stays

Every component in the lock gets `follow` (`none`, `patch`, `minor` or a channel), `min_age` and a verification method. The existing exact pin becomes the lower bound: the lowest version Smith verified in the release. A major version is never followed on its own.

| Component | Proposal | Verification |
| --- | --- | --- |
| Claude Code | channel `stable` within 2.x | GPG signature of `manifest.json` with a pinned key fingerprint, then the SHA-256 from the manifest |
| Codex CLI | latest stable release (no prerelease) within 0.x, `min_age` 2 days | sigstore bundle for the extracted binary, with a fixed identity and issuer, then the SHA-256 of the tarball |
| Herdr | latest from `latest.json` while the endpoint generation is 1, `min_age` 1 day | SHA-256 from `latest.json`; that is the same trust level as Herdr's installer, there is no signature |
| mise, gh, base image | `none`, as today | as today |

`min_age` and the `stable` channel protect against a release pulled in its first hours. For Claude, Anthropic's channel already does this.

#### D2.1 Where the policy lives

In three places, each with its own owner:

| What | Where | Who changes it |
| --- | --- | --- |
| default policy (a `refresh` block per component: `follow`, `channel`, `min_age`), verification method and lower bound | lock: `images/versions.lock.yaml` in the repository, `/usr/share/smith/images/versions.lock.yaml` from the package | Smith release |
| operator's policy override and turning the refresh on | `/etc/smith/config.yaml`, new section `image_refresh` (`enabled`, `window`, `components`) | operator |
| what the refresh picked (exact versions, checksums, source, time) | `/var/lib/smith/images/resolved.lock.yaml` | smithd |

Example of an operator override:

```yaml
image_refresh:
  enabled: true                 # default
  components:
    claude-code: {channel: latest}
    codex-cli: {follow: none}   # freeze Codex at the pin from the lock
```

The default policy goes with the lock because it belongs to the release that verified the CLI surface, for example which major version is supported. `smith install` writes `config.yaml` once, and after that the file is the operator's (the package does not ship it), so new default rules would not reach hosts that are already installed. The config can pick a channel, move `min_age` or freeze a component. It cannot skip a major version, go below the lower bound or turn off signature verification. For a lock from the package, the resolved lock lives next to it, and the lock stays untouched.

### D3. `smith image refresh` resolves, verifies and builds on the host

The new command works in this order:
1. Asks the official sources for the latest version the policy allows.
2. Verifies the signatures and checksums from D2.
3. Writes the resolved lock on the host (`/var/lib/smith/images/resolved.lock.yaml`, with exact versions, checksums, source and time).
4. Builds the image with those values and runs a short smoke test.
5. Only then does the image become the default for new sandboxes.

The image keeps the same tag. Sandboxes remember the digest anyway, and the build decision compares the `smith.component.*` labels with the lock. This also closes the gap where `install` does not build the image after a pin change.

```mermaid
flowchart LR
    P["policy from the lock"] --> R["resolve versions<br/>official sources"]
    R --> V{"signature and checksum<br/>valid?"}
    V -- no --> X["reject, the old image stays"]
    V -- yes --> B["build with the resolved lock"]
    B --> S{"smoke test<br/>CLI surface"}
    S -- fails --> X
    S -- passes --> N["new default image<br/>for new sandboxes"]
```

The smoke test runs the image without a network and checks what Smith depends on:
- the versions of all three components;
- the fields from `herdr status server --json`;
- the Claude flags from `claude --help`;
- that `codex mcp get` reads the `-c` overrides.

If it fails, the resolved lock is not adopted, and `doctor` says which component and why.

### D4. When the refresh runs

Automatically, once a day, on by default (operator, 20 October 2026: "for most people it will be better for this to be on by default"). A smithd timer does the same as `smith image refresh`. It is turned off with `image_refresh.enabled: false`, and the manual command works even then.

#### D4.1 How the operator sees it

The goal is for the refresh to run quietly and speak up only when the operator needs to do something.

- **When:** once a day, at a random moment between 02:00 and 05:00 local time. If the machine was asleep then, it runs after wake-up (systemd `Persistent=`), with `nice` and `ionice`. A build runs only when some resolved version changed; with today's release pace that is a few builds a week, about a minute or two and a few hundred MB of downloads.
- **Success:** no message and no notification. New sandboxes get the new image, and `smith up` and `smith create` behave the same.
- **Old sandboxes (D5):** `smith list` gets a mark in the column next to the name for a sandbox on an older image and one line below the table, for example `2 sandboxes run an older image (claude 2.1.296 -> 2.1.304): smith upgrade --all when they are idle`. The line appears only in `smith list`, not on every command. `attach`, `ssh` and `logs` work as before.
- **Failure:** the old image stays, and `doctor` has a `warn` with the reason (which component, signature check or smoke test). A line appears in `smith list` only after two failed days in a row, so that one temporary network outage does not make noise.
- **Overview:** `smith image status` shows the policy, the current and resolved lock, the last runs and the next one.
- **Disk:** the current image and the ones sandboxes still use are kept. A successful refresh itself deletes images made by earlier refreshes that no tag names any more and no sandbox uses. Only the previous one stays for one more round, so that `smith upgrade` has something to roll a sandbox back to. `smith gc` lists and deletes that one too (addendum 20 October 2026, see Amendments).

Open for implementation: in which Docker smithd builds the image. Today the build runs in the operator's rootless daemon (`smith-imagebuild`) and is transferred with `smith image import`, but the automatic refresh must work without the operator, so in the daemon of the `smith-runtime` account.

### D5. Existing sandboxes

They stay on their digest until the operator moves them with `smith upgrade NAME` or `smith upgrade --all` (ADR-0024). The Herdr server in the sandbox does not change while a session runs, because stopping the server would close the agent panes. That is why D1 matters: a newer client on the host must work with an older server in the sandbox.

## 3. Consequences

Positive:
- The image can be a day behind the `stable` channel instead of weeks.
- The operator does not wait for a Smith release to get a new agent version.
- Every build has an exact record and verified signatures.
- The local Herdr can update freely.

Negative:
- The repository no longer describes the exact content of the image on the host. The resolved lock on the host does, so `doctor` and the error report must show it.
- A new agent release can change the CLI surface between two Smith releases. The smoke test catches a change of shape, but not a change of behavior.
- Code: GPG verification (Go library, key pinned by fingerprint), sigstore verification (sigstore-go) and a resolver per component.

Risks:
- The Codex sigstore format is not documented and can change. Then the refresh for Codex stops at verification instead of passing silently.
- Herdr has no signature, so we depend on `latest.json` over TLS. `min_age` gives time to notice a pulled release.
- Herdr checks the generation with `== 1`. D1 judges by version, so it would not notice a Herdr that one day leaves generation 1; then the rule gets an upper bound. The server in the sandbox stays on generation 1, because D2 does not follow a release that changes it. A local client the operator updates themselves could move over, and Herdr then asks before stopping the server, with No as the default answer.
- A newer Herdr client on an older server silently loses the features the server does not have ("Missing server features disable only the affected action", CHANGELOG 0.9.0).

## 4. Alternatives considered

- **Only a version range, resolved on every build, without a record.** Rejected: reproducibility is lost and every release is downloaded as soon as it comes out, without signature verification and without a smoke test.
- **Let the agents update themselves in the sandbox.** Rejected: it needs egress to the download hosts and a writable `/usr/local/bin`, and the version would change in the middle of a session without verification.
- **An automatic PR with the new pin (Renovate/Dependabot) and a Smith release for each.** Stays as an addition for the repository (it refreshes the lower bound), but does not help an installation from the package between two releases.
- **Agents outside the image, in a separate read-only mount that smithd updates** (like the setup revisions in `/opt/smith/setup`). Existing sandboxes would get the new version on the next agent start, without `smith upgrade`. Stronger, but it is a new mechanism. Left for later, if the `upgrade` step turns out to be too slow.
- **Smith keeps its own Herdr client of the exact version for attach.** Not needed if D1 holds; it comes back only if Herdr leaves generation 1.

## 5. Out of scope

- aarch64 and macOS host for the refresh: still as ADR-0017 says.
- Moving the resolved lock between hosts.

## 6. Where we are and what comes next

- 20 October 2026: research of the official sources done (numbers in section 1). Herdr was raised by hand to 0.9.5 on the `feat/agent-setup` branch, so the operator can test with his 0.9.5 client.
- 20 October 2026: the operator adopted D1 to D5, and changed D4 to a daily refresh that is on by default.
- D1 implemented the same day (branch `feat/herdr-attach-compat`): `setup.HerdrRemoteCompatible` (same version, or both 0.9.0 and newer), used by `smith attach`, `doctor` and `smith install`. The endpoint generation is not stored in the terminal binding as the proposal first said: both sides are judged by version, because the server in the sandbox always comes from our lock, and the local client does not report the generation without a running server. For versions older than 0.9.0 the same-version rule still applies. ADR-0004 has an addendum with the same date.
- 20 October 2026: the operator accepted D2.1 and D4.1 and gave the green light for implementing D2 to D4.
- 20 October 2026: D2 to D5 implemented in five steps; runbook `docs/runbooks/image-refresh.md`.
- 20 and 21 October 2026: the check on the reference host passed (`docs/observations/image-refresh-host-check.md`): manual refresh to Claude 2.1.304 and Codex 0.163.0, a night with the daily refresh; along the way findings #93 and #94 in `smith upgrade` and the leak of intermediate layers were fixed (the layer is now made with a commit).
- Next: merge into `main`. Later: a smaller replacement for sigstore-go (smithd 41 MB instead of 21 MB).
- 21 October 2026: merged into `main`. The replacement for sigstore-go done under ticket T-0001 (smithd 30 MB), see Amendments.

## Amendments

- 20 October 2026, D4.1 (disk): the operator asked why cleanup is a separate command the user would not run. So a successful refresh, daily or manual, deletes its own unused images itself at the end: those made by the refresh, without a tag, and not pinned by any sandbox, except the newest of them. That previous image stays for one more round, because `smith upgrade` rolls a sandbox back to the image it was on when it fails. The general `smith gc` stays manual, because it also deletes runtimes and sandbox volumes; it still lists the refresh images.
- 21 October 2026, D3 (Codex verification, ticket T-0001): sigstore-go doubled smithd (21 -> 41 MB). The old cosign bundle is now verified by our own code on the standard library (`internal/imagerefresh/sigstore.go`), with the same checks as before: Rekor SET, the record matches the bundle, the Fulcio chain at the time of the entry, workflow and issuer, ECDSA signature. Sigstore's trusted root still arrives through the TUF repository, via go-tuf, with the same anchor (root v14 from sigstore-go v1.3.0) and the same cache. The operator chose go-tuf ("Keep go-tuf") over a trusted root shipped with Smith (about 23 MB, but a key rotation stops the Codex refresh until a new Smith) and over our own TUF client (about 23 MB, but more security-sensitive code). Result: smithd 30.4 MB, `smith` 29.4 MB. The work was ticket T-0001 (`docs/tickets/README.md`).
- 22 October 2026, D3 and D4 (ticket T-0003): `smith install` runs a refresh right after every import of a full build, when the daily refresh is on and the imported image is the one the refresh maintains. Without that, a new full build would put Claude Code and Codex back on the pin from the lock until the next night. A failed refresh does not fail the install. The same day install builds a new full build also when its inputs change, not only when the tag does not exist (ADR-0013, addendum 22 October 2026); that closes the gap from point 2 of the context.
- 22 October 2026, D4.1 (ticket T-0003, finding from the trial on the reference host): cleanup after a refresh and `smith gc` delete refreshed images without parents (`noprune=1`), and every deletion has a one-minute limit. Docker 29 with the containerd store can record a parent cycle after re-importing an image it already has, and deletion with `noprune=0` then walks it forever; that is why the refresh on the reference host held the lock for the whole 30 minutes. Importing such an image now only moves the tag (ADR-0013, addendum 22 October 2026, point 6). Smith therefore no longer deletes the intermediate layers of the Dockerfile build from the first refresh version; there are none on the reference host since T-0005.
- 23 October 2026, D4.1 (ticket T-0015): cleanup after a refresh runs after the response, in the background, at most one at a time, and logs every image that stayed. The refresh no longer waits on deletion, and the `pruned` field was dropped from its response.

- 16 November 2026, D2 and D3 (companions of a component, plan `2026-10-27-codex-completion.md`): a release can carry more than one executable the image needs. Codex spawns `/usr/local/bin/codex-code-mode-host` for its shell tool when a ChatGPT account has Code Mode turned on (spike S4, `docs/observations/codex-spike.md`): without it the agent cannot run a single command, and no launch override turns the mode off. The lock entry `components.codex-cli` therefore gets `companions.<name>` (URL, SHA-256, sigstore bundle, `binary_in_archive`), pinned and verified like the component itself: the same release tag, the same signing identity. The refresh picks the companion from the release it picked for codex, downloads and verifies it with the same check, caches it next to codex, copies it into the refreshed layer and into a VM tools generation under its own name, and the smoke test looks for it. A companion never has a version of its own; it moves with its component. The full build fetches it in the Dockerfile from the same build arguments. An image built before this change lacks the file, so the next `smith install` makes a new full build (the lock's inputs changed), and a refresh on the old full build fails its smoke test until then.
- 22 November 2026, D2 and D3 (herdr-core, ADR-0038 D6): herdr-core is the fourth component a refresh moves, with `refresh: {follow: latest, min_age: 24h}` in the lock and its protocol `generation` as the thing a release must keep. Its source differs from the other three in two ways, both recorded in ADR-0038 D6. There is one source only: `releases.herdr.dev/core/latest.json` names the newest release, and that release's own `manifest.json` on the same service has to name the same archive and SHA-256; nothing is signed and nothing outside the service carries the checksum, which the operator took as enough for now. And the service lists no earlier releases, so the refresh cannot walk back from a release that is too young: it waits. The release's age is the `Last-Modified` time of its own manifest; a release without that date is refused while a minimum age is set. `releases.herdr.dev` joins the hosts the refresh may reach. The executable goes to `/usr/local/bin/herdr-core`, where the image's `hc` link points, and the smoke test checks the version through both names and the help of the commands the terminal adapter calls. A full build made before the image carried herdr-core has no label for it: the refresh reports the component as failed with `smith install` as the way out, moves the others, and never adds herdr-core as a layer.
- 23 November 2026, D2 and D4.1 (the text against what was built): `follow` takes `latest` or `none`, in the lock's `refresh` block and in `image_refresh.components`; the channel is the separate key `channel` (D2.1), and the values `patch` and `minor` that D2 lists were not built (`Policies` in `internal/imagerefresh/policy.go`). The daily run is a loop in smithd that reads the wall clock every few minutes and runs after a window the machine slept through; it is not a systemd timer with `Persistent=`, and it sets no `nice` or `ionice` (`refreshLoop` in `internal/daemon/imagerefresh.go`).

## Addendum, 30 October 2026 (VM backend, ADR-0037)

For the VM backend the fast components (Claude Code, Codex, Herdr) do not go into the guest rootfs but into a tools generation on the host, `/var/lib/smith/tools/<gen>/`, which the guest gets as a read-only virtiofs share at `/opt/smith-tools` with links in PATH (ADR-0037 D7). Refresh for a VM is: the existing fetcher downloads and verifies the binaries into a new generation, atomically switches the `current` link, and the guest sees it on the next `start`. The `follow` and `min_age` policies, signature verification and generation cleanup (parent, one-minute limit, T-0003) are the same; only the shape of the artifact changes (a directory instead of a layer). The lock gets the components `ubuntu-cloud-image` (serial, SHA-256, GPG key fingerprint, `follow: none`) and `docker-ce` (package version from Docker's apt repo, the repo's GPG key fingerprint, no `refresh` block: an exact pin, because the refresh cannot resolve or verify it); a pin change builds a new guest image as a `base` change does today. The tools generation is a VM-only mechanism, the container image keeps the refresh layer (operator, 5 November 2026).
