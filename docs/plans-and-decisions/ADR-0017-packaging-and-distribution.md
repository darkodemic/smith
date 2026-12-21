# ADR-0017: Packaging and distribution of Smith for Linux distributions

Status: **ADOPTED, D1 to D10** (operator, 22 September 2026); M12.1 and M12.2 are implemented (both install modes, the nfpm recipes), packaging is paused since 23 September 2026 and M12.3 to M12.5 (CI linters, the manual passes P01 to P08, the release channel and its key) have not started; extended on 22 October 2026: the tarball install also sets up shell completion, and `install --client` offers it with consent; D5 extended on 22 October 2026 (from the source tree `smith-imagebuild` compiles the image helpers on every build, T-0004); D6 amended on 21 November 2026: `docs/RELEASE_NOTES.md` is removed, the place of the key ID is open until the release pipeline is decided (addendum at the end); 26 November 2026: the first step of D4 is the tarball alone, built and published by the release pipeline of ADR-0042 (addendum at the end); 19 December 2026: after GitHub Releases the channel grows by hosted build services, one at a time (D4), the provenance of a release is a build attestation and no project GPG key is made (D6), and the manual tier 1 passes run on virtual machines (D7, D8) (addendum at the end); 20 December 2026: a release candidate tag has a package version, `X.Y.Z~rc.N` for deb and rpm and `X.Y.Zrc.N` for Arch (addendum at the end) | Date: 22 September 2026 | Relates to ADR-0004 (delivery and provenance), ADR-0013 (setup installs the lock, `smith image import`), ADR-0014 (uninstall), the packaging review of 8 September 2026 (a working record that is not in this repository), handover chapters 6, 6.2 and 24, `packaging/README.md`

## Context

Today Smith is installed one way: the operator builds the binaries from the source tree and runs `sudo smith setup --apply`, which copies them to `/usr/local/bin` and `/usr/local/libexec`, writes whole unit files to `/etc/systemd/system` and installs distribution packages. That is the correct model for a manual install from a tarball and the wrong one for any native package: Debian Policy 9.1.2 and the Arch Package Guidelines forbid `/usr/local` to packages, openSUSE forbids a package from putting unit files into `/etc/systemd/system`, and `setup` must not overwrite or delete files the package owns through its own manifest.

The review of 8 September 2026 listed nine blockers in the code (B1 to B9) and posed ten decisions with trade-off tables. Two blockers were closed with v0.1.0 (B5 license: Apache-2.0; B7 versions: the annotated tag `v0.1.0` and `CHANGELOG.md`, while CI and the release process remain part of this ADR). This document records the decisions and consequences; the variant tables and the verified facts per distribution stay in the review and are not repeated here.

The review called the phases M10.1 to M10.5 and expected ADR-0015 to come out of it. Both numbers have since gone to the git integration, so the phases here are M12.1 to M12.5 and the ADR is this one.

## Decisions

### D1: the package carries the binaries and static units, `setup` writes a host drop-in (variant B)

The package installs what is a code artifact: binaries, static unit files in `/usr/lib/systemd/system`, image recipes, precompiled helpers for the image, documentation and completions. `smith setup --apply` still does everything that is host state: accounts, subid ranges, linger, rootless Docker, directories, configuration, allowlist, nftables, sshd drop-in, and **a host drop-in for every unit that has a host value** `/etc/systemd/system/<unit>.d/50-smith-host.conf` (`RuntimeUID`, proxy port, `After=user@<uid>.service`). Today these are `smithd.service` and `smith-egress.service`; `smith-nft.service` has no host value and no drop-in.

Consequences for the code:

- One renderer, two destinations. The unit template is split into a static part without a single host value and a drop-in. `setup` writes the base unit to `/etc/systemd/system` **only when it is missing** from `paths.Unitdir`, that is in tarball mode; in package mode the package has already put it there.
- No drop-in touches `ExecStart` (decision during implementation, 22 September): host values go in additively through `After=`, `Wants=`, `Environment=` and `ReadWritePaths=`, and the proxy port through `Environment=SMITH_EGRESS_LISTEN`, which the static `ExecStart` expands. If the argv of some unit ever has to change per host, the only correct form is an empty `ExecStart=` followed by a new one. Verified on systemd 261: `systemd-analyze verify` over the rendered units and drop-ins passes, and a deliberately inserted wrong key in a drop-in is reported, which proves that the drop-in is parsed.
- `@restart-if-replaced` watches both the base unit and the drop-in, because a package upgrade changes the first and a re-apply the second.
- The install manifest gets `mode` (empty means tarball, because every state written before that field was a tarball install) and records the drop-ins as its own files under the `systemd-units` step; `units` stays the list of unit names that setup enabled, because `disable --now` uses it. Uninstall in package mode deletes only the drop-ins and empty `<unit>.d` directories and never a file under `paths.Unitdir`; in tarball mode it works as today. ADR-0014 has that addendum (22 September).
- A package upgrade brings a fixed unit without `smith setup --apply`. Evidence that the split is right: `KillMode=process` and `ExecStartPre` with setgid were unit fixes, not configuration fixes, and today both need a re-apply.

Variant C (the package also creates the accounts) is rejected: by convention accounts created by a package are never deleted on removal, so `smith setup --uninstall` could not prove that the host was returned to its previous state, and that is the ADR-0014 acceptance check.

### D2: one build for all packages, paths through `internal/paths` (variant A)

A new package `internal/paths`, modeled on `internal/version`, carries the install paths, which are set at build time through `-ldflags -X`:

| Value | Tarball (default in the code) | Package |
| --- | --- | --- |
| `Bindir` | `/usr/local/bin` | `/usr/bin` |
| `Libexecdir` | `/usr/local/libexec` | `/usr/lib/smith` |
| `Datadir` | `/usr/local/share/smith` | `/usr/share/smith` |
| `Unitdir` | `/etc/systemd/system` | `/usr/lib/systemd/system` |
| `Sysconfdir` | `/etc` | `/etc` |
| `Mode` | `tarball` | `package` |

- `/usr/lib/smith` is the only path for internal binaries that is at the same time prescribed on Arch, allowed on Debian and allowed on Fedora and openSUSE. Fedora prefers `%{_libexecdir}/%{name}`; we accept that deviation knowingly because we maintain the packages ourselves and do not go through the Fedora review. The correct reasoning from section 5.5 of the review: `/usr/lib/smith` on Fedora is not a documented fallback, but it is not forbidden either. If a Fedora review is ever needed, moving to variant B is one `-ldflags` pair.
- `Mode` is built into the binary, not a flag: the operator should not be able to choose it wrongly. This solves B3: in `package` mode the plan leaves out the `binaries` and `packages` steps, does not record them in the manifest, refuses `--dist`, and `doctor` checks that the binaries in `Bindir`/`Libexecdir` are the same version as the `smith` that runs it. Exception on Arch: the `rootless-scripts` step stays in package mode too, because no distribution package provides the two Docker rootless scripts; they are downloaded to `/usr/local/libexec/docker-rootless` as the administrator's host state, in both modes, so P02 stays literally true.
- `setup` in `package` mode refuses to apply while `/usr/local/bin/smithd` from an earlier tarball install exists, with instructions for `setup --uninstall`, so the host does not get two daemons at two paths.
- Paths **inside the image** (`/usr/local/bin/claude`, `/usr/local/libexec/smith-session-init` and the others) are not the subject of this ADR and stay: the image is not a distribution package.

### D3: packages are built with nfpm, pinned in `mise.toml`

From one YAML input nfpm produces `.deb`, `.rpm` and `.pkg.tar.zst`, builds on an Arch machine without the target distribution, signs per format and supports `config|noreplace`, `dir`, `symlink` and maintainer scripts. It is pinned as `nfpm = "2.47.0"` (mise registry `aqua:goreleaser/nfpm`, the latest version at the time of the decision), the same as `golangci-lint` and `govulncheck`. Native recipes (`debian/rules`, `.spec`, `PKGBUILD`) are not written; they only make sense for getting into the official distribution repositories, which is a separate decision (D4). `packaging/README.md` is corrected so it no longer promises manual recipes.

### D4: the channel is GitHub Releases; an own repository is postponed until v1 (variant A, then B)

The operator does not want to host own apt/dnf/pacman repositories now and asked how hard it is to get into the official distribution repositories. The answer, from official sources checked on 22 September 2026:

- **Debian:** the path is an ITP bug, a package on `mentors.debian.net`, a sponsor who is a Debian Developer and uploads on your behalf, then a manual ftpmaster review in the NEW queue ("it needs manual approval by ftpmasters to clear the NEW queue"). Being a Debian Developer is not required, but "Sponsoring can take a while" and there is no promised deadline.
- **Fedora:** a review request for a new package in Bugzilla; a new contributor looks for a sponsor by having the request block `FE-NEEDSPONSOR`. Sponsors are experienced maintainers, so it is a relationship, not a form.
- **Arch:** `extra` is filled only by a Package Maintainer (Arch staff), as a rule by adopting a package from the AUR, with the agreement of three more Package Maintainers. A third party is left with the AUR, where the user builds from a PKGBUILD, and unofficial user repositories. Note: the provenance rule from ADR-0004 is about what Smith installs on the host, not about where we publish our own PKGBUILD; the AUR as a publishing channel is not forbidden by it, but it is not done now.
- **Hosted alternatives without own infrastructure**, for when D4 is reopened: Open Build Service builds and serves repositories for, by its own site, 21 base distributions on 6 architectures; Fedora Copr and Launchpad PPA are the same model for rpm and Ubuntu respectively, but their documentation was not reachable through our tool on 22 September, so they stay unconfirmed.

Decision: all v0.x versions go out as a GitHub Release with a tarball, `.deb`, `.rpm`, `.pkg.tar.zst`, `SHA256SUMS` and `SHA256SUMS.asc`. Automatic upgrade through an own repository (variant B) or a hosted service is decided around v1, when the main features are finished. The official distribution repositories (variant C) are not a goal of this plan.

### D5: the package carries the input for the image build, not a finished image (variant A)

The package installs the recipes from `images/` into `/usr/share/smith/images/` and the **precompiled** image helper binaries (`smith-session-init`, `smith-connect`, `smith-fake-agent`, `smith-git-credential`) into `/usr/lib/smith/image/`. `smith-imagebuild` gets `--context-dir` and `--helpers-dir` with those paths as defaults in package mode and does not call `go build` when the helpers already exist or Go is not present. An operator with the package can thus build the image without the source tree and without the Go toolchain, and we do not redistribute Claude Code or Codex (B9). Consequence: `components.smith-helpers` in the lock file stops being `PIN_REQUIRED`, because the release pipeline has exactly the binaries it pins; that also closes today's `doctor` warning. Additions from the implementation (22 September): the lock travels inside the package's `images/` tree, `/usr/share/smith/images/versions.lock.yaml`, the same place as in the repository; the lock gets a `binaries:` map with a SHA-256 per helper that `make helper-pins` prints, the pipeline refuses a helper whose sum differs from the pin, and `--allow-unpinned-helpers` turns that into a per-helper label only for a development build; when the helpers are missing and there is no Go, the build is refused instead of silently making an image without `smith-session-init`. A finished image in the Release or in a registry remains possible later, but only after a legal check of the terms of use of those tools.

### D6: one project GPG key and verifiable artifacts

One project GPG key, generated and kept by the operator outside the repository (key type and structure: addendum below); the public part goes with every Release and into the documentation. nfpm signs `.rpm` (`rpm.signature.key_file`) and `.deb` (`deb.signature`, method `debsign`); `.pkg.tar.zst` gets `gpg --detach-sign`; `SHA256SUMS` plus `SHA256SUMS.asc` cover all artifacts, the tarball included. The build is reproducible: `-trimpath` already exists, `SOURCE_DATE_EPOCH` and a fixed `mtime` in nfpm are added, so two builds of the same tag give the same file. The key ID is written into `docs/RELEASE_NOTES.md` when the key is created.

Addendum, 22 September 2026, verified in the scratchpad with temporary keys: nfpm 2.47.0 signs `.rpm` and `.deb` with both an Ed25519 and an RSA-4096 key, and `gpg --verify` confirms both deb signatures (`_gpgorigin`). nfpm does not sign `.pkg.tar.zst`, so the Arch package gets a separate `gpg --detach-sign` in M12.4. Verification of the rpm signature on the target distributions was not done (the host has no `rpm`) and goes into M12.3. The copyright holder in the Debian `copyright` file is the operator, Darko Demic (confirmed on 22 September).

### D7: supported distributions, three tiers (operator confirmed on 22 September 2026)

The criterion stays from the review: systemd 247 or newer, nftables, rootless Docker with `pasta` or `slirp4netns`, OpenSSH with `AuthorizedKeysCommand`. The proposal has three tiers, because a full manual pass per distribution is expensive and the operator does it:

| Tier | Distributions | What is done per release |
| --- | --- | --- |
| 1, full T2 pass | Arch (rolling, reference host), Ubuntu 24.04 LTS, Fedora 44 | package, `setup --apply`, `doctor`, sandbox with a task, `upgrade`, `uninstall`, `dpkg -V`/`rpm -V`/`pacman -Qkk` clean |
| 2, install and doctor | Debian 13 (the same `.deb`), Ubuntu 26.04 LTS, Fedora 43 (the same `.rpm`) | package install, `setup --plan`, `doctor`, removal; full flow only on a change that touches them |
| 3, built, no promise | openSUSE Tumbleweed and Leap 16.0 (after B6 and D10, with a check of the Docker API version), RHEL and CentOS Stream 9 and 10, Rocky and Alma 9 and 10 (Fedora `.rpm` with Docker's `rhel`/`centos` repository) | static linters in CI; `doctor` must say up front when the Docker engine is below the tested version |

Out of scope, confirmed by the operator: SLES (Docker's repo has only s390x), Alpine and everything without systemd, NixOS, Gentoo, Void, Slackware. Architecture `x86_64` for v1; `aarch64` host packages only when the image gets pinned aarch64 assets for Claude Code, Codex and mise (B8).

Why exactly these three in tier 1: Arch is the operator's host and the only one without a rootless-extras package; Ubuntu LTS is the deb family with the AppArmor restriction on user namespaces, so it also covers Debian; Fedora is the rpm family with `firewalld` on top of nftables, which is the only part of the plan not checked on any host (ADR-0002 coexistence). For Ubuntu and Fedora the operator needs a VM or a `systemd-nspawn --boot` container on the reference host; nspawn is tried first, because it is cheaper.

### D8: the static part in CI, the full flow manually (variants A and B together)

CI (`.github/workflows/`) builds all formats from the tag and runs `lintian` in the official `debian` image, `rpmlint` in the official `fedora` image and `namcap` on Arch; those linters need no privileges, so they work in an ordinary container. The full flow cannot be done in a container (rootless Docker needs nested user namespaces, nftables needs `CAP_NET_ADMIN`, `user@<uid>.service` needs a real systemd) and is done manually per tier 1 from D7, following the same script as `docs/runbooks/quickstart.md` extended with package install and removal. The result enters acceptance as a new series:

| ID | Check |
| --- | --- |
| P01 | the package install passes, `smith version` gives the tag version |
| P02 | `setup --plan` in package mode has no `binaries` and `packages` steps; `--apply` passes |
| P03 | `doctor` clean after applying |
| P04 | `dpkg -V` / `rpm -V` / `pacman -Qkk` clean after applying |
| P05 | a sandbox with a task works end to end |
| P06 | a package upgrade brings a new unit without a re-apply; the service restarts once |
| P07 | `setup --uninstall` removes the drop-ins and the host state, does not touch package files |
| P08 | package removal, then `doctor` reports that Smith is not there; `/etc/smith` is the job of uninstall, not of the package |

The P series is in the ID registry (`internal/acceptance/matrix.yaml`) with its own scope `packaging`, so it does not enter the v1 gate measured by the A, C and ACP series; the gate of milestone M12 is P01 to P08 with status `pass` for every tier 1 distribution, with evidence that names the distribution.

### D9: two packages, `smith` and `smith-host` (variant B)

Operator, 22 September 2026: two packages.

- `smith` is the client: the `smith` binary, completions, man page, documentation; no system dependency, so it is also installed on a laptop from which `smith --remote` is used.
- `smith-host` carries `smithd`, `smith-egress`, `smith-imagebuild`, the helpers in `/usr/lib/smith`, the static units, the image recipes and the precompiled image helpers (D5). It depends on `smith` of the same version (`Depends: smith (= <version>)`, or the equivalent per format), so `smith` and `smithd` on the same host cannot come from different builds. All dependencies on Docker, rootless tools, nftables and sshd go only on it, per D10.
- One nfpm input per package, `overrides` per format for the dependency names; rpm gets three outputs with the same content and different dependencies (Fedora, openSUSE, RHEL family), so the artifact names carry a distribution suffix so they do not get mixed up.

### D10: Docker from the distribution on Fedora and openSUSE, from Docker's official repository for the others (variant B)

Operator, 22 September 2026. Docker source per family:

| Family | Engine and rootless scripts | Source |
| --- | --- | --- |
| Fedora 43, 44 | `moby-engine`, `moby-engine-rootless-extras` | official Fedora `updates` |
| openSUSE Tumbleweed, Leap 16.0 | `docker`, `docker-rootless-extras` | official openSUSE OSS |
| Debian 13, Ubuntu 24.04 and 26.04 | `docker-ce`, `docker-ce-rootless-extras` | Docker's apt repository (Ubuntu's `docker.io` has no rootless scripts) |
| RHEL, CentOS Stream, Rocky, Alma 9 and 10 | `docker-ce`, `docker-ce-rootless-extras` | Docker's `rhel`/`centos` yum repository |
| Arch | `docker` from `extra` plus two scripts from Docker's static tarball | as today (ADR-0004) |

Consequences:

- `FamilySUSE` in `hostfacts` (`ID` `opensuse-tumbleweed`, `opensuse-leap`, `sles`, or `ID_LIKE` with `suse`); `deps.go` gets five sets, because the RHEL family differs from Fedora in the Docker source even though it shares the names of the other packages.
- Docker is a hard dependency of the `smith-host` package only where it comes from the distribution itself (Fedora, openSUSE, Arch). On the deb and RHEL families it is a weak dependency (`Recommends`, and rpm `Recommends` respectively) plus a `doctor` check, because `Depends` on a package outside the distribution makes the package uninstallable; that is also today's setup behavior.
- `.deb` does not depend on `rootlesskit`, because Docker's `docker-ce-rootless-extras` carries its own and declares `Conflicts`/`Breaks`/`Replaces` on that package (section 5.2 of the review).
- Before openSUSE is promised above tier 3: the backend is checked against the API version that 29.4.0_ce carries (29.7.2 was tested, API 1.51); if it does not pass, `doctor` says so up front and openSUSE stays tier 3.

## What changes in the code

| Area | Change | Depends on |
| --- | --- | --- |
| `internal/paths` | new package, values through `-ldflags`, `Mode` | nothing |
| `internal/setup` | `binaryDests` and `PathsFor` on top of `paths`; the `binaries` and `packages` steps only in tarball mode; `--dist` refused in package mode; refusal to apply with a leftover `/usr/local/bin/smithd` | D2 |
| `internal/setup/templates` | units split into a static part and a host drop-in; the base unit in `/etc` only in tarball mode; `@restart-if-replaced` watches both files | D1, D2 |
| `internal/setup` uninstall and manifest | `mode` in the manifest; drop-ins as setup files; package files are not touched | D1 |
| `internal/doctor` | binary version against `smith`; Docker engine below the tested version; Ubuntu AppArmor userns without a profile; `firewalld` present as information | D2, D7 |
| `cmd/smith-imagebuild`, `internal/images` | `--context-dir`, `--helpers-dir`, no `go build` when the helpers exist; default paths from `paths` | D5 |
| `Makefile` | `units` (static units in `dist/units/`), `image-helpers` (`dist/image-bin/`), `packages` (nfpm, all formats, `SOURCE_DATE_EPOCH`), `package-build` (`-ldflags` for package mode) | D1, D3, D5 |
| `packaging/nfpm/` | YAML per package (`smith`, `smith-host`), `overrides` per format, three rpm outputs, scripts only `systemctl daemon-reload`, no file in `/etc` | D3, D9, D10 |
| `.github/workflows/` | package build from the tag, `lintian`, `rpmlint`, `namcap`, Release with `SHA256SUMS.asc` | D4, D6, D8 |
| `internal/hostfacts`, `internal/setup/deps.go` | `FamilySUSE`, five dependency sets | D10 |
| documentation | `packaging/README.md`, quickstart with install from a package, ADR-0014 addendum, acceptance series P01 to P08, cheatsheet if the CLI surface changes | all |

## Rules for new code while packaging is paused (23 September 2026)

M12.1 and M12.2 are finished: the code knows both install modes and the packages are built. The operator paused packaging to add features; new code stays packageable if it follows these rules:

- **Host paths only through `internal/paths`.** No new host path to an installed file is written as a literal `/usr/local/...` or `/usr/lib/...`; use `paths.Bindir`, `Libexecdir`, `Datadir`, `Unitdir`, `Sysconfdir`. Paths inside the image (`/usr/local/bin/claude`, `/usr/local/libexec/smith-*`) are not host paths and stay.
- **A new binary under `cmd/`** must get a place in exactly one package (`smith` or `smith-host`) in `internal/packaging`, then `task nfpm-recipes`; tests fail until that is done. The same when a file is added to `images/` or a runbook.
- **A new or changed unit:** the static part carries only what the code decides; everything that depends on the host goes into the drop-in `50-smith-host.conf`; a new unit goes into `setup.SystemUnits`. The argv does not change per host, host values go through `Environment=`.
- **A package never carries a file under `/etc`.** The configuration and everything under `/etc` is written by `smith setup`, and every file setup writes goes into the manifest, so uninstall can remove it.
- **Setup works in both modes.** In package mode it does not write under `paths.Unitdir`, `Bindir` or `Libexecdir`; a new step that installs software is tarball-only or is declared as a package dependency.
- **A new host dependency** goes into all five sets in `internal/setup/deps.go` and into the dependency table in `internal/packaging`, with names per distribution; source per ADR-0004 (the distribution or the official upstream).
- **A new helper in the image** goes into `IMAGE_HELPERS` in `Taskfile.yml` and into `helperBinaries` in `smith-imagebuild`; its pin goes into the lock at release.
- **A CLI change:** cheatsheet in the same commit (Rule 2); completions are generated by themselves.

Waiting until work resumes: the operator's test of the unit split on the reference host (`systemctl show` before and after a re-apply), M12.3 (CI with linters, manual tier 1 pass, series P01 to P08), M12.4 (helper pins in the lock, GPG key, first release with packages), a runbook for install from a package.

## Phases

```mermaid
flowchart TD
    A["M12.1 Pre-packaging<br/>internal/paths, package mode,<br/>unit split and drop-in, imagebuild without the source tree,<br/>nfpm in mise, doctor checks"] --> B["M12.2 nfpm recipes<br/>deb, rpm, pkg.tar.zst, make packages"]
    B --> C["M12.3 Verification<br/>linters in CI, manual pass per tier 1"]
    C --> D["M12.4 Release channel<br/>tag, signatures, SHA256SUMS, GitHub Release"]
    D --> E["M12.5 Own repositories<br/>decision around v1"]
    D -.->|"needs the GPG key"| Z["operator"]
```

M12.1 is in progress. M12.2 starts after the M12.1 integration, because the nfpm recipes package the output of `make package-build`, `make units` and `make image-helpers`; `FamilySUSE` and the five dependency sets go with it. M12.4 waits for the key from D6. M12.5 is a separate decision around v1 (D4).

## Risks

The risk table is in section 7 of the review and applies. Two of them decide the order of work:

- Splitting the units into a static part and a drop-in can change behavior that works today (`KillMode=process`, `ExecStartPre` with setgid, `After=user@<uid>.service`). That is why M12.1 first gets a test that compares the `systemctl show` output before and after the split on the reference host, and only then packages.
- Package mode without a check leaves a gap: the package installs the binaries, `setup` does not know whether they are there and in the right version. That is why the `doctor` version check and refusing `--apply` on a mismatch go into M12.1, not later.

## Open

- How to do the manual pass for Ubuntu and Fedora (VM or `systemd-nspawn --boot`): the operator chooses in M12.3; nspawn is tried first.
- The project GPG key (D6) and the maintainer identity for package metadata: operator.
- B9, image redistribution: a legal question, outside this ADR.
- `aarch64`: after pinned assets in the lock file.
- Who builds the image on a host installed from a package (D5). Finding from M12.1: the daemon of the `smith-runtime` account cannot (the environment of its dockerd has no proxy token so the proxy returns 407, nftables lets it through only to the proxy port, `downloads.claude.ai` is not in the allowlist; ADR-0013 already rejected this); the operator's rootless daemon works today without a code change, with `smith image import --from-docker`; rootful Docker is refused as a builder, but is already accepted as an import source. **Operator decision, 22 September 2026:** on a host with the package the image is built in the operator's rootless daemon, then `smith image import --from-docker` moves it into the daemon of the `smith-runtime` account, the same as today on the reference host. The runtime daemon never builds an image; a rootful builder is not planned. The runbook for install from a package describes that path, and `doctor` gets an INFO row when the operator's rootless daemon is missing.
- Doctor check of `/usr/lib/smith/image/*` against `components.smith-helpers.binaries` and `doctor --lock` by default in package mode: M12.2.

## Addendum, 11 October 2026 (go-task instead of make, ADR-0023)

`Makefile` was replaced by `Taskfile.yml` (go-task, pinned in `mise.toml`). The tasks have the same names as the targets, so `make package-build`, `make units`, `make image-helpers`, `make packages` and the other mentions in this document mean `task <same name>`, and the `Makefile` row in the table "What changes in the code" applies to `Taskfile.yml`. The rules for new code above were updated in place. The packages built by both tools are byte-identical (ADR-0023, section 3).

## Addendum, 22 October 2026 (shell completion at install)

**Problem.** D9 puts the bash, zsh and fish scripts into the `smith` package (`/usr/share/...`), but packaging is paused and the only path actually used is the tarball install (`sudo bin/smith install --apply`), which did not set them up. `smith completion <shell>` existed, but the operator had to save the output himself where the shell looks for it, so TAB did not work on the reference host.

**Decision (operator, 22 October 2026):**

1. **Tarball mode writes the same scripts as the package, under `paths.Sharedir()`.** A new plan step `completions` (after `binaries`, root) writes `/usr/local/share/bash-completion/completions/smith`, `/usr/local/share/zsh/site-functions/_smith` and `/usr/local/share/fish/vendor_completions.d/smith.fish`. The paths come from `paths.CompletionFiles`, from which `internal/packaging` also derives the package destinations, so both modes have one source. The content is rendered by cobra in the `smith` process itself (the same text as `smith completion <shell>`, a test checks this) and goes into the plan as a `FileChange`: it shows in the plan and in `--diff`, goes into the hash and into the manifest under the `completions` step. In package mode the step does not exist, because the package owns the scripts.
2. **Uninstall removes them like any setup file.** The `completions` step of the uninstall plan deletes each script while its checksum is the one setup wrote, then `rmdir` of the directory and its parent if they are empty; never `/usr/local/share` itself. Whether the directory existed before the install is not recorded, the same as for the download directories in the `binaries` step: uninstall also removes an empty `/usr/local/share/zsh/site-functions` that someone else created (for example the postinst script of some distribution's zsh package). That is accepted knowingly, because zsh tolerates an `fpath` entry without a directory; exact recording would need new plan inputs and a manifest field. A manifest without those files (an install from before this addendum) has no such step either.
3. **`install --client` covers only the case without a system script**, for example a laptop with a copied binary, and only for the login shell (`$SHELL`). When a script for that shell already exists under `paths.Sharedir()`, the step only says so. Otherwise it asks, with **no** as the default answer; `--shell-completion yes|no` gives the answer without a question, and `--non-interactive` without the flag means no and only prints what has to be added.
   - **zsh** has no user directory for completion, so one line inside the fence `# BEGIN smith` / `# END smith` is appended to the end of `.zshrc` (`$ZDOTDIR/.zshrc` when set):
     `if (( $+commands[smith] && $+functions[compdef] )); then source <(smith completion zsh); fi`.
     It is at the end of the file because it must come after `compinit`. An `fpath` line and a `_smith` file would have to come before `compinit`, and finding that place would require interpreting someone else's `.zshrc`. The condition keeps a new shell from an error when `smith` is not on PATH or `compinit` was not called, and the `if` form leaves exit status 0, which the prompt shows after the last line. The script is rendered from the binary at every shell start, about 5 ms, so it never goes stale. A `.zshrc` that does not exist is not created, because without it there is no `compinit` either. A `.zshrc` that is a symbolic link is not written to, because that would change a file the operator manages elsewhere. Nor is a `.zshrc` of another account or a file with several hard links written to, because an atomic write (new file, then `rename`) would give it to the operator, or split it from the other name. In all those cases the step prints the line for manual addition. A file that already loads `smith completion zsh` with a line that is not a comment, inside the fence or without it, stays as it is.
   - **bash and fish** get the script in their user directory (`${BASH_COMPLETION_USER_DIR:-${XDG_DATA_HOME:-~/.local/share}/bash-completion}/completions/smith`, `${XDG_CONFIG_HOME:-~/.config}/fish/completions/smith.fish`), with a first marker line that says `smith install --client` wrote it. A file without the marker is the operator's and is not touched.
   - `uninstall --client` removes exactly the fenced block from `.zshrc` and deletes the scripts with the marker; a line the operator wrote himself is only mentioned. Interactively, the block is on the list the operator confirms together with the files.
   - This part never fails the client step: `--shell-completion` is checked before any step, and a file that cannot be read or written is reported with a note, so the key registration after it still works. When there is no `bash-completion` package for bash (`/usr/share/bash-completion/bash_completion`), the step says so instead of reporting success without effect.

**Verified on 22 October 2026 on the reference host (Arch, zsh 5.9.2):** `zsh -f` already has `/usr/local/share/zsh/site-functions` in `fpath`, and `XDG_DATA_DIRS` contains `/usr/local/share`, where bash-completion and fish look for scripts. The line above in a real zsh: without `compinit` it is skipped with status 0, with `compinit` it registers `_smith` for `smith`, without `smith` on PATH it does nothing. The `bash-completion` package is not installed on the reference host; it is not added as a dependency. The same day the operator checked the whole flow with the build of that day on the reference host and confirmed that it works.

**Open.** Whether zsh on Debian, Fedora and openSUSE has `/usr/local/share/zsh/site-functions` in the default `fpath` was not checked; that goes into the manual tier 1 pass (M12.3) before it is promised. TAB completion of sandbox names (a `ValidArgsFunction` that asks smithd) is not part of this addendum; that is ticket T-0014.

## Addendum, 22 October 2026 (the source tree always compiles the image helpers, T-0004)

D5 says that `smith-imagebuild` does not call `go build` when the helpers already exist. For the package that still applies. From the source tree (tarball mode), however, the default directory `bin/linux-amd64` stays from an earlier build, so on 11 October 2026 the image on the reference host got an old `smith-session-init`, without a warning. On 22 October 2026 the operator chose the first variant from the ticket:

- From the source tree, with the default directory, `smith-imagebuild` compiles all four helpers into `bin/linux-amd64` on every build and says from which state of the tree (`git describe --tags --always --dirty`). With the Go build cache this takes a few seconds. The build is reproducible, so the same tree and the same Go give the same bytes and the same image inputs (ADR-0013, addendum of the same day).
- An explicitly given `--helpers-dir` or `--skip-go-build` means ready-made helpers, as before: they are used as they are when all four are there.
- The package never compiles and takes the helpers from `/usr/lib/smith/image`.
- Without Go on PATH a build from the tree is refused. The message offers `--skip-go-build`, with a note that the helpers may then be older than the tree.

The step `rm -r bin/linux-amd64` before a build is no longer needed.

## Addendum, 30 October 2026 (VM backend, ADR-0037)

The VM backend packages (`qemu-system-x86` or `qemu-base`, `qemu-img`, `passt`, `virtiofsd`, `cloud-utils`) go into nfpm as `recommends`, not `depends`: the container backend stays the default, and `setup` installs the VM packages only when `backends.qemu` is enabled. The manual tier 1 pass (P01 to P08) gets a VM item once the backend is implemented. The rules for new code from the section "while packaging is paused" also apply to `internal/backend/qemu`.

## Addendum, 21 November 2026 (release notes are the changelog)

`docs/RELEASE_NOTES.md` was removed: `CHANGELOG.md` is the single record of what changed, and the release notes of a tag are that tag's section of the changelog, from which the release pipeline takes the text of the GitHub Release. D6 names the removed file as the place of the key ID. No key exists yet, so nothing moved; where the key ID is recorded, and whether the provenance of a release stays a GPG key at all, are questions of the release pipeline and are not decided here.

The tested Docker engine of D10 was also listed in that file. Its record is the pair of constants `TestedEngineVersion` and `TestedAPIVersion` in `internal/backend/docker/backend.go`, which `smith doctor` compares with; they are raised only after a test run on the newer daemon, and the changelog notes the change.

## Addendum, 23 November 2026 (state of the phases, command name)

The section "Phases" still says that M12.1 is in progress. The state is the one in "Rules for new code while packaging is paused": M12.1 and M12.2 are done, M12.3 to M12.5 have not started. CI (`.github/workflows/ci.yml`, ADR-0039) builds, lints, tests and scans for secrets; it does not build packages and does not run `lintian`, `rpmlint` or `namcap` (D8). `smith setup` and `setup --uninstall` in this document are `smith install` and `smith uninstall` since ADR-0025 D9. D3 replaces the hand-written native recipes of ADR-0004, decision 1.

## Addendum, 26 November 2026 (the release pipeline starts with the tarball, ADR-0042)

D4 names the content of a GitHub Release as a tarball, the three package formats, `SHA256SUMS` and `SHA256SUMS.asc`. The release pipeline is built in a smaller first form, decided in ADR-0042: a tag publishes the tarball and `SHA256SUMS`, and nothing else. What that changes here:

- **D4.** The channel stays GitHub Releases. The packages join the Release when packaging is taken up again (M12.3 and M12.4); the workflow of ADR-0042 is the place they are added to.
- **D5.** The tarball carries the precompiled image helpers too, under `bin/linux-amd64/`, and `smith-imagebuild` uses them as they are in a tree without `go.mod`. The sentence of D5 that a release has exactly the binaries it pins holds for the tarball: the helper pins are recorded in the pull request that prepares a release and verified when the tag is built (ADR-0042 D3). That was listed above as part of M12.4.
- **D6.** Still open. A Release of ADR-0042 has checksums and no signature; whether provenance becomes the project GPG key or a build attestation is decided with the packages.
- **D8.** The package linters in CI are not part of ADR-0042.

## Addendum, 19 December 2026 (channel order, build attestation instead of a GPG key, tier 1 passes on virtual machines)

Packaging is still paused: M12.3 to M12.5 have not started. Before it is taken up again the operator decided three questions this document left open (18 and 19 December 2026).

### D4: GitHub Releases now, hosted build services after it, one at a time

Operator, 18 December 2026: for now the channel is GitHub Releases alone, as D4 says. After that the hosted services are added in turn: Open Build Service, Fedora Copr, Launchpad PPA, the AUR and others. Which one comes first is decided when the first one is taken up. Own apt, dnf or pacman repositories are no longer the expected next step of M12.5.

What that asks later, from the official documentation as far as it could be read on 19 December 2026:

- **Open Build Service builds from a recipe and sources, not from our packages.** The OBS user guide (chapter "Supported Formats") names a spec file for rpm, `debian.control`, `debian.rules` and a `.dsc` for deb, and a `PKGBUILD` for Arch. Its chapter on source services says of the workers of `build.opensuse.org` that external network access "is not available if the build workers are running in secure mode (as is always the case at https://build.opensuse.org)". A build there therefore needs a native recipe and sources that build without the network, which for Smith means the Go modules travel with the sources. The guide has a chapter "Publishing Upstream Binaries" that was not read; whether it offers a way around a recipe is open.
- **D3 stands for the artifacts of a GitHub Release.** They stay the nfpm packages. A native recipe is written per service when that service is taken up, not before.
- **Fedora Copr and Launchpad PPA are still unconfirmed**, as on 22 September: the Copr documentation answered 404 and a bot check, and the Launchpad PPA pages now redirect to a host that asks for a login. What they build from, whether their builders reach the network and who signs is checked from their documentation before either is promised.
- **The AUR** needs a `PKGBUILD` and nothing else from this project (D4, the Arch paragraph).
- **Who signs in a hosted service** was not found. The OBS guide says only that after a build "the resulting files may get signed".

### D6: the provenance of a release is a build attestation; no project GPG key

Operator, 19 December 2026: build attestation. D6 as written (one project GPG key, nfpm signatures, `SHA256SUMS.asc`) is replaced. This closes the question the addenda of 21 and 26 November left open, and the one ADR-0042 D5 left open.

Why:

- **No secret to keep.** A GPG key has to be created, guarded, renewed, and either handed to the workflow as a repository secret, which ADR-0042 D4 rules out, or used by hand after the workflow, outside its gates. An attestation is signed with a short-lived certificate that GitHub issues to the workflow run.
- **It says more.** A GPG signature says that a holder of the key signed the file. An attestation binds the file to the repository, the workflow, the commit and the tag.
- **It closes the gap of ADR-0042 D5.** Whoever can replace the tarball of a Release can replace the `SHA256SUMS` next to it; the attestation is not a file of the Release.
- **Half of it exists.** Immutable releases are on in the public repository, and GitHub attests the content of every Release by itself: `gh release verify v0.2.0-rc.2` passed on 18 December 2026 and listed the tag's commit and the SHA-256 of both assets.

What is added, in the pull request that brings the packages into the release workflow (M12.4):

- A build provenance attestation for every file of a Release: the tarball, the packages and `SHA256SUMS`. GitHub's documentation (read on 19 December 2026) gives the action `actions/attest`, the job permissions `id-token: write`, `attestations: write` and `contents: read`, and the input `subject-path`. The action is one of GitHub's own, which the repository's Actions settings allow; it is pinned by commit SHA like the others (ADR-0039).
- Proposed place: the `publish` job, which checks nothing out and runs no code of the repository, so the two new permissions do not reach the build. That is an amendment of ADR-0042 D4 and is settled in that pull request.
- The check an operator runs on a downloaded file is `gh attestation verify FILE -R darkodemic/smith`. Without the network it needs the bundle and the trusted root fetched beforehand (`gh attestation download`, `gh attestation trusted-root`, then `verify --bundle ... --custom-trusted-root ...`). README, the quickstart and the runbook for the install from a package describe it.

Consequences:

- `SHA256SUMS.asc` is not produced. `.deb` and `.rpm` are not signed by nfpm and `.pkg.tar.zst` gets no detached signature. The `SMITH_GPG_KEY_FILE` input of the recipes stays, empty; whether it is removed is decided with M12.4.
- No package manager reads an attestation. Whether `apt`, `dnf`, `zypper` and `pacman -U` install an unsigned local package without an extra flag or a question was not checked; it is part of P01 on every tier 1 distribution, and the runbook says what was found.
- The check needs `gh` and trust in GitHub and in the Sigstore instance it signs with.
- A GPG key becomes a question again only if this project ever serves a repository of its own, whose metadata has to be signed.
- M12.4 no longer waits for the operator's key.

### D7, D8: the manual tier 1 passes run on virtual machines

Operator, 19 December 2026: virtual machines. This answers the first entry of "Open" and replaces "nspawn is tried first" of D7. The passes for Ubuntu and Fedora run in QEMU/KVM guests on the reference host, each from the distribution's own image.

Why not `systemd-nspawn --boot`: it boots the distribution's systemd on the kernel of the reference host, and D7 chose the two distributions for what their own kernel and defaults do.

- The reference host has no AppArmor and no SELinux (checked on 19 December 2026: the active LSMs are `capability,landlock,lockdown,yama,bpf`, and `kernel.apparmor_restrict_unprivileged_userns` does not exist). The AppArmor restriction on user namespaces is the reason Ubuntu is in tier 1, and a container on this kernel cannot show it.
- `firewalld` next to Smith's nftables table is the reason Fedora is in tier 1. In a container without a network namespace of its own it would act on the reference host's ruleset, where Smith is installed.
- Rootless Docker in a container is a user namespace inside a user namespace, so a failure there could be the container's and not the distribution's.

A pass in such a container would prove little, and a failure would have to be repeated on a real machine anyway. Issue #1 asks for clean VMs for the install from the tarball, and the reference host has QEMU since ADR-0037, so one set of guests serves both. Nested virtualization is on there (`kvm_intel` `nested=1`, checked the same day), which the VM backend item of the pass needs (addendum of 30 October). Neither way was tried yet. Evidence for P01 to P08 names the guest image it ran on.

### State found on 18 December 2026

`task packages` was run on `main` at `e952c6d`, in a worktree of its own:

- It refuses the only tag there is: "git describe gave "v0.2.0-rc.2-27-ge952c6d", which is not vX.Y.Z or vX.Y.Z-N-gHASH (optionally -dirty); pre-release tags have no package version mapping yet" (`internal/packaging/version.go`). Either release candidates get a mapping per format, or no packages are built for them.
- With a stand-in version without the `-rc` part all eight artifacts and `SHA256SUMS` are built, and the file lists and dependencies are the ones of D9 and D10.
- The Arch recipe lists four `recommends` for the VM backend (addendum of 30 October); the `.PKGINFO` of the built `smith-host` package carries none of them.
- D9 names a man page in the `smith` package. Nothing generates one.

Not checked: the install of any package, the package linters (none is on the reference host), a second build for byte equality, the `smith-desktop` package.

## Addendum, 20 December 2026 (the package version of a release candidate)

The addendum of 19 December found that `task packages` refuses a release candidate tag, and left two ways open: a mapping per format, or no packages for candidates. The mapping is built (issue #46, point 1). A candidate is where a release is tried before it is published, and the packages are part of what has to be tried: without a version for `vX.Y.Z-rc.N` the first packages anyone installs would be the ones of the release itself. The repository also has no other tag yet, so until `v0.2.0` every build from `main` descends from a candidate.

| `git describe` | deb | rpm | Arch |
| --- | --- | --- | --- |
| `v0.2.0-rc.2` | `0.2.0~rc.2-1` | `0.2.0~rc.2-1` | `0.2.0rc.2-1` |
| `v0.2.0-rc.2-27-ge952c6d` | `0.2.0~rc.2+dev.27.ge952c6d-1` | `0.2.0~rc.2^dev.27.ge952c6d-1` | `0.2.0rc.2.dev.27.ge952c6d-1` |

- **The order.** A candidate sorts before its release and after every earlier version, candidates sort by their number as a number, and a development build after a candidate sorts after it and before the next candidate and the release. `~` gives that in dpkg and rpm. pacman has no `~`: there letters that follow the patch number directly sort before the end of the string (`vercmp 0.2.0rc.2 0.2.0` is -1), while a dot before them would sort after it. `internal/packaging/version.go` states the rules, and `version_test.go` proves the order with reference implementations of the three comparison algorithms (dpkg, rpm, pacman), which also run on the CI runner. Where pacman's own `vercmp` is installed, as on the reference host, the test asks it as well and requires the reference implementation to agree with it.
- **One tag form.** Only `vX.Y.Z` and `vX.Y.Z-rc.N` are accepted, the two forms that name a release (ADR-0042 D1); the package version and the tarball read the same pattern. Any other tag is refused as before, and so is a number with a leading zero (`v0.2.0-rc.01`, `v0.02.0`): the package managers compare numbers, so such a tag would give a second commit the package version of another tag. The tag gate of the release workflow refuses it as well, before anything is built.
- **`RELEASE=1`.** A clean tree at a candidate tag counts as an exact tag, as it does for the tarball.

Checked on 20 December 2026 on the reference host: `task packages` at 29 commits after `v0.2.0-rc.2` and `task packages VERSION=v0.2.0-rc.2` both build the eight artifacts; the version in `.PKGINFO`, in the deb control file and in the rpm header is the one of the table, and so is the dependency of `smith-host` on `smith`; `pacman -Qip` reads the Arch package. Not checked: an install, and an upgrade from a candidate to a later one, on any distribution (P01 to P08).

Open for the release workflow: the deb and rpm file names carry `~`. GitHub's REST documentation says it "renames asset filenames that have special characters" without naming the characters or the replacement (read on 20 December 2026), so the names of the files as Release assets, and the names `SHA256SUMS` lists, have to be checked before the packages are attached to a Release.
