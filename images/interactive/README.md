# smith-runtime interactive image

Built only through the image pipeline (`smith-imagebuild interactive`), which reads the version lock
(`images/versions.lock.yaml`; `--lock`), refuses `PIN_REQUIRED` entries, places the Smith helper
binaries (`smith-session-init`, `smith-connect`, `smith-fake-agent`, `smith-git-credential`) under
`context/bin/` of the build context and passes every version and SHA-256 as a build argument. The
helpers come prebuilt from `--helpers-dir` (`bin/linux-amd64` in a source tree, `/usr/lib/smith/image`
from a distribution package, `task image-helpers` for a release); the pipeline compiles them only
when that directory is incomplete and a Go toolchain is present. Once the lock pins them under
`components.smith-helpers.binaries`, each helper must hash to its pin or the build is refused
(ADR-0017 D5). Contract:

- `dev` is the single UID 1000 account with shadow field `*`; no sudo. The only setuid binaries are the ten from the base image's allowlist in the Dockerfile (`passwd`, `chsh`, `chfn`, `gpasswd`, `newgrp`, `su`, `mount`, `umount`, `newuidmap`, `newgidmap`); the build fails if any other remains, and `ssh-keysign` loses its bit.
- `sshd` reads `/etc/smith/sshd_config`; host key and authorized keys are read-only mounts under `/run`.
- `/opt/smith/seed/home-dev/` is copied into an empty persistent home once by the volume init helper; the seed directory name is the mount path with slashes replaced by dashes, which is how the helper finds it.
- Herdr, Claude Code, Codex and mise live on root-owned paths under `/usr/local/bin`.
- `/usr/bin/python3` is Ubuntu's package, there for the agent hooks an operator's setup brings along (ADR-0025 D7). A project's own Python comes from mise, whose shims stand first on `PATH` and run the system's `python3` when no version is set.
- Entry point is `tini` running `smith-session-init` with the per-run configuration mounted at `/run/smith-init/config.json`.
