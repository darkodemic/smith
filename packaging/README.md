# Packaging

Review copies of what `smith install` renders and installs, and of what a
native package ships. The authoritative versions are the templates embedded
in `internal/setup/templates/`; the test `TestPackagingCopiesMatchEmbeddedTemplates`
keeps the copies here equal to what those templates render (run it with
`SMITH_UPDATE_PACKAGING=1` to refresh them).

## Units: static part and host drop-in (ADR-0017 D1)

Every system unit is split in two. The **static unit** carries only what the
code decides (the binary path baked in at build time, hardening, `KillMode`,
the privileged `ExecStartPre`); the **host drop-in**
`/etc/systemd/system/<unit>.d/50-smith-host.conf` carries what depends on the
host (the runtime uid behind `user@<uid>.service`, the egress listen port) and
is written by `smith install --apply` in both install modes. The drop-in only
adds list settings (`After=`, `Wants=`, `Environment=`, `ReadWritePaths=`);
no drop-in resets an `ExecStart=`. The egress listen address is the
`SMITH_EGRESS_LISTEN` variable, defaulted in the static unit and set to the
host's value in the drop-in.

The copies under `systemd/` are rendered for a **package** build
(`ExecStart=/usr/bin/...`); the example drop-ins are rendered for runtime uid
990 and the default proxy port and stand for the file setup writes.

| File | Installed as | Notes |
| --- | --- | --- |
| `systemd/smithd.service` | package: `/usr/lib/systemd/system/smithd.service` (shipped by the package); tarball: `/etc/systemd/system/smithd.service` (written by setup, with `/usr/local/bin`) | System service running as `smith-runtime` outside the workload slice (ADR-0003). Static part. |
| `systemd/smithd.service.d/50-smith-host.conf` | `/etc/systemd/system/smithd.service.d/50-smith-host.conf` (setup, both modes) | `After=`/`Wants=user@<uid>.service`, `XDG_RUNTIME_DIR`, `DOCKER_HOST`, writable `/run/user/<uid>`. |
| `systemd/smith-egress.service` | package: `/usr/lib/systemd/system/smith-egress.service`; tarball: `/etc/systemd/system/smith-egress.service` | CONNECT-only egress proxy under its own account (ADR-0006). Static part; `-listen ${SMITH_EGRESS_LISTEN}` with the code's default port. |
| `systemd/smith-egress.service.d/50-smith-host.conf` | `/etc/systemd/system/smith-egress.service.d/50-smith-host.conf` (setup, both modes) | `Environment=SMITH_EGRESS_LISTEN=127.0.0.1:<egress.proxy_port>`. |
| `systemd/smith-nft.service` | package: `/usr/lib/systemd/system/smith-nft.service`; tarball: `/etc/systemd/system/smith-nft.service` | Loads `/etc/smith/nft/smith.nft` without touching the distribution ruleset (ADR-0002). No host value, so no drop-in. |
| `systemd/dockerd-proxy.conf` | `/var/lib/smith-runtime/.config/systemd/user/docker.service.d/10-smith-proxy.conf` | Rootless daemon environment of the runtime account: pasta network driver, host loopback left reachable for the egress proxy, proxy variables as a fail-closed default (ADR-0009). Installed into the account's own user manager, not the system one. Verbatim template. |
| `systemd/user-slice-limits.conf.tmpl` | `/etc/systemd/system/user-<uid>.slice.d/50-smith-limits.conf` | Aggregate limits for the runtime account's slice (handover 21.3). Verbatim template. |
| `sshd/10-smith.conf.tmpl` | `/etc/ssh/sshd_config.d/10-smith.conf` | Gateway and operator `Match` blocks (handover 16.1, 18.1). `AllowUsers` is emitted only when sshd was inactive and carried no operator customization. `{{.Libexec}}` is the build's libexec directory. Verbatim template. |

Per-sandbox ingress relays have no file here: smithd creates one transient
unit per sandbox in the runtime account's own systemd user manager
(`smith-ingress-<sandbox>.service`, ADR-0008), so there is nothing to install
or package for them.

## Install modes (ADR-0017 D2)

Which layout a binary expects is baked in at build time through
`internal/paths` and never chosen by the operator:

| | tarball (`task build`) | package (`task package-build`) |
| --- | --- | --- |
| binaries | `/usr/local/bin`, `/usr/local/libexec`, copied by `smith install --apply` | `/usr/bin`, `/usr/lib/smith`, installed by the package; setup refuses `--dist` |
| static units | `/etc/systemd/system`, written by setup | `/usr/lib/systemd/system`, shipped by the package (`task units` renders them into `dist/units/`) |
| host drop-ins | `/etc/systemd/system/<unit>.d/50-smith-host.conf`, written by setup | same |
| distribution packages | installed by setup | the package's dependencies; setup lists them and installs nothing |
| rootless helper scripts (Arch) | `/usr/local/libexec/docker-rootless`, downloaded by setup | same: administrator's host state, not package content |
| uninstall | removes what the manifest lists, binaries and units included | removes drop-ins and host state only, never a file the package owns |

Rendering happens in `internal/setup`; `smith install --plan` shows the exact
content for the current host and `smith install --diff` the change against what
is installed. Nothing here is applied without `smith install --apply --approved
<hash>` as root.

## Native packages (ADR-0017 D3, D9, D10)

Two packages, built by nfpm (pinned in `mise.toml`) from the recipes under
`nfpm/`. The recipes are **generated**: `internal/packaging` is the source of
truth for what each package contains, where every file lands, which
distribution packages each target depends on and how a `git describe` string
becomes the version of each format; `task nfpm-recipes`
(`go run ./internal/packaging/nfpmgen render`) writes the files below, and
`TestCommittedRecipesMatchRender` fails when a committed file differs from the
render (`SMITH_UPDATE_NFPM=1 go test ./internal/packaging` rewrites them).

| File | `task packages` builds | Notes |
| --- | --- | --- |
| `nfpm/smith.yaml` | `.deb`, `.pkg.tar.zst`, `.rpm` | Client: `/usr/bin/smith`, completions, `README.md`, `CHANGELOG.md`, license, `THIRD_PARTY_LICENSES`. No dependencies on any target. |
| `nfpm/smith-host.yaml` | `.deb`, `.pkg.tar.zst`, `.rpm` (Fedora) | `smithd`, `smith-egress`, `smith-imagebuild` in `/usr/bin`; `smith-ingress`, `smith-authorized-keys`, `smith-control-stdio` in `/usr/lib/smith`; static units in `/usr/lib/systemd/system`; the `images/` tree with `versions.lock.yaml` in `/usr/share/smith/images` (no `spikes/`, no `.gitignore`, no drop-zone contents); prebuilt image helpers in `/usr/lib/smith/image`; runbooks and `ARCHITECTURE.md` in `/usr/share/doc/smith-host`. Depends on `smith` of the same version. |
| `nfpm/smith-host.suse.yaml`, `nfpm/smith-host.el.yaml` | `.rpm` only | Same contents, the openSUSE and RHEL-family dependency tables; the variant is in the rpm `Release` (`1.fedora`, `1.suse`, `1.el`) and therefore in the file name. |
| `nfpm/debian/*.copyright` | shipped by the `.deb` files | Machine-readable Debian copyright files (`/usr/share/doc/<pkg>/copyright`). |
| `nfpm/scripts/*.sh` | maintainer scripts of `smith-host` | `postinstall`, `postremove` and (Arch) `postupgrade`: `systemctl daemon-reload` when systemd is running, nothing else. Enabling and starting units is `smith install --apply`. |

Rules the recipes follow and the tests in `internal/packaging` enforce: nothing
under `/etc` or `/usr/local` (host state belongs to `smith install`, and
`dpkg --purge` or `rpm -e` must leave `/etc/smith` alone); every file
root-owned, 0755 for programs and directories, 0644 otherwise; every parent
directory the distribution does not own declared as the package's own;
dependency names per target exactly as in ADR-0017 D9/D10 (in particular no
`rootlesskit` on deb: `docker-ce-rootless-extras` ships its own and conflicts
with the distribution package); Docker a hard dependency only where it comes
from the distribution itself (Arch, Fedora, openSUSE).

Build and verify, from the repository root, without installing anything:

```sh
task packages                              # dist/packages/: 8 artifacts + SHA256SUMS
task packages PACKAGES=dist/packages-2     # second build
diff dist/packages/SHA256SUMS dist/packages-2/SHA256SUMS   # byte-identical
bsdtar -tf dist/packages/smith-host_*.deb  # or any .rpm / .pkg.tar.zst
```

`task packages` depends on `package-build`, `units`, `image-helpers`,
`completions` and `licenses`. Every timestamp inside the packages and the build
date in the binaries come from `SOURCE_DATE_EPOCH`, the date of the last commit,
and the rpm build host is a fixed name, so one commit gives the same bytes on
every machine. The version comes from `git describe --tags --always --dirty`:
an exact tag `vX.Y.Z` is release `X.Y.Z-1`; a later commit is a development
version that sorts after the release in every format and before the next patch
release (`X.Y.Z+dev.N.gHASH` deb, `X.Y.Z^dev.N.gHASH` rpm, `X.Y.Z.dev.N.gHASH`
Arch, plus `.dirty` for a dirty tree); a release candidate tag `vX.Y.Z-rc.N`
sorts before `X.Y.Z` (`X.Y.Z~rc.N` deb and rpm, `X.Y.Zrc.N` Arch), and a later
commit takes the same development suffix after it; a dirty tree at a tag is
refused, and `task packages RELEASE=1` refuses anything but a clean exact tag.
Signing (D6) is wired but off: `SMITH_GPG_KEY_FILE` empty means unsigned. It stays off:
the provenance of a release is a build attestation, not a GPG signature (ADR-0017,
addendum of 19 December 2026).

## The smith-desktop package (ADR-0041)

`smith-desktop`, the graphical client, is a third package: optional, and apart from the other two. It depends on neither `smith` nor `smith-host`, only on the two libraries its binary links, so it installs next to them or alone on a device that only reaches a remote.

| | |
| --- | --- |
| Recipe | `packaging/nfpm/smith-desktop.yaml`, generated from `internal/packaging` like the others |
| Contents | `/usr/bin/smith-desktop`; the desktop entry `/usr/share/applications/io.github.darkodemic.SmithDesktop.desktop` and the icon under `/usr/share/icons/hicolor/scalable/apps/` (sources in `packaging/desktop/`); README, changelog, license and `THIRD_PARTY_LICENSES` under `/usr/share/doc/smith-desktop/` |
| Dependencies | Arch: `gtk4`, `webkitgtk-6.0`. Debian and Ubuntu: `libgtk-4-1`, `libwebkitgtk-6.0-4`. Fedora: `gtk4`, `webkitgtk6.0` |
| Not built | an rpm for openSUSE or the RHEL family: the names of the two libraries there were not verified (`docs/observations/desktop-spike.md`, section 6) |
| Build | `task desktop-packages`: the binary into `dist/desktop/`, the license document into `dist/THIRD_PARTY_LICENSES.desktop`, then nfpm for the three formats into `dist/packages-desktop/`, with its own `SHA256SUMS`. `task packages` does not build it |
| Needs on the build host | Node.js (pinned in `mise.toml`) and the GTK 4 and WebKitGTK 6.0 development packages |

Three things differ from the other packages, and are meant to:

- **The binary is linked with cgo** against the build host's GTK and WebKitGTK. The reproducibility promise of ADR-0017 D6 is about the static binaries; two builds of `smith-desktop` on different hosts are not promised to be byte-identical.
- **The license document has two parts:** the Go modules linked into the binary, collected as for the other packages, and the npm packages and fonts the frontend is built from, collected by `desktop/frontend/scripts/licenses.mjs`. The system libraries are a dependency, not shipped, and are not reproduced.
- **It has no maintainer script** and puts nothing under `/etc`. Installing it changes nothing a `smith install` manages; removing it removes the files above and leaves the configuration, the registry of remotes and the daemon alone.

The application id `io.github.darkodemic.SmithDesktop` names the application in three places that have to agree: `applicationID` in `desktop/main.go`, the desktop entry and the icon. `TestDesktopEntryMatchesTheApplication` holds them together.
