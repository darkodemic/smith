# ADR-0016: File transfer into and out of the sandbox

- Status: ADOPTED and implemented (`smith put` and `smith get` over SFTP in 0.1.0, 11 September 2026). F2 in part since 30 November 2026: `blob.upload.*` and `blob.download.*`, with `export` and `import` on them (finding #86 closed); `put` and `get` for a stopped sandbox and the move of `image import` are not implemented (see the amendment at the end). Addendum 23 October 2026: put and get list the parents of all ancestors of the target path and refuse a symbolic link anywhere on it, not only on the last component (finding E11 of the code review); a link inside an already existing tree below the target that put fills is still not checked, that is a property of the SFTP transport. Proposed on 9 September 2026. Split out of ADR-0015 at the operator's request: file transfer is a separate feature that serves the git flow and everything else.
- Related: ADR-0001 (SSH ingress through the relay), ADR-0013 (chunked image import), ADR-0015 (git integration; candidate A uses the same SSH channel), spec 9.2 (S14, untrusted input), finding #86 (`export`/`import` and the control channel limit)

## Context

Three needs call for the same mechanism:

1. **Files that are not in git, but the agent needs.** `.env`, a local certificate, a fixture that is in `.gitignore`. ADR-0015 deliberately keeps "I gave it the code" and "I gave it the secrets" as two decisions, so the second needs its own command.
2. **Artifacts from the sandbox.** A log, build output, a report, a test screenshot. Today the operator reads them through `smith ssh` and copies them by hand.
3. **Finding #86.** `smith export` and `smith import` carry the whole archive in one line of the control protocol, which is limited to 1 MiB, so they fail for every real archive.

What exists, checked in the code on 9 September:

- The sandbox sshd (`images/interactive/sshd_config`) has `Subsystem sftp internal-sftp`, `AllowUsers dev`, publickey only. The keys in `authorized_keys` have no forced command, so exec and the SFTP channel work. The operator reaches the sandbox through the relay (ADR-0001) and a managed `ssh_config` with a pinned host key; `smith ssh`, `attach`, `code` and `forward` all call the system `ssh -F <managed config> -- <alias>`.
- The control channel is a JSON line of up to 1 MiB (`control.MaxLineBytes`), and it also goes through the SSH stdio relay for `--remote`. For large payloads there is `image.import.begin/chunk/commit/abort` with 512 KiB parts and a spool to disk (ADR-0013). A chunked download does not exist.
- `VolumeArchiver` (`ArchiveVolume`, `RestoreVolume`) works through a helper container over the volumes and needs a **stopped** runtime; it has no path filter, it archives the whole mount.
- `Executor.Exec` and `Stream` give exec in a live runtime, but not through SSH, through the Docker API; that is the daemon's channel, not the operator's.
- The headless profile has no sshd. For now the operator uses it only for tests (ADR-0015, 9 September).
- OpenSSH 9.0 and newer: `scp` uses the SFTP protocol by default; the old scp/rcp protocol exists only with `-O`. So the protocol is SFTP in both cases; `scp` and `sftp` are two clients over it.

```mermaid
flowchart LR
    O["operator, smith CLI"] -->|"put / get"| T{"sandbox state"}
    T -->|"runtime running, interactive profile"| S["SFTP through the existing SSH alias and relay"]
    T -->|"runtime stopped"| C["chunk protocol through the control channel, then a helper over the volume"]
    S --> W["/workspace or /home/dev, as dev"]
    C --> W
```

## Decision 1: two commands over a sandbox, the host always initiates

```
smith put NAME LOCAL... --dest PATH [--recursive] [--force]
smith get NAME PATH...  --out LOCALDIR [--recursive]
```

| Rule | What it means |
| --- | --- |
| commands are per sandbox | `put` and `get`, like `export` and `import`; never `smith workspace ...`, because the workspace is a company object (ADR-0015, Decision 0) |
| `--dest` relative to `/workspace` | an absolute path is allowed only under `/workspace` or `/home/dev`; everything else is refused before the transfer |
| written as `dev` | ownership is correct by construction, without a chown; nothing runs as root |
| the host initiates both directions | the sandbox never pushes to the host; `get` is the operator pulling, the same rule as for git (ADR-0015) |
| what comes out is untrusted input (S14) | `get` does not unpack archives, does not follow symlinks outside the target, refuses paths with `..`, limits the total size, writes files with `0600` into a directory the operator names explicitly; an existing file is not overwritten without `--force` |
| what goes in is not executed | `put` writes bytes; no hook, no unpacking, no `chmod +x` except an explicit `--mode` |
| record in the registry | after a successful transfer the CLI reports the metadata to the daemon (direction, path, size, SHA-256, time), never the content; `smith inspect` shows them, so it is visible what went in and out outside git |

The `.env` flow from ADR-0015 is then just `smith put task-42 .env --dest api/.env`, visible in `inspect` as a separate entry.

## Decision 2: one command, transport by sandbox state

The operator says what he wants, not how. The transport is chosen by the sandbox state, just as `smith list` shows `BACKEND` as a column and not as a separate command (ADR-0015). Two commands for the same goal would leak state into the user's vocabulary, and both would still have to exist.

| Sandbox state | Transport | Phase |
| --- | --- | --- |
| runtime running, interactive profile | SFTP through the existing SSH alias, relay and gateway; works with `--remote` too | F1 |
| runtime stopped, any profile | chunk protocol through the control channel to the daemon, then a helper container over the volume (`RestoreVolume`, `ArchiveVolume` with a path filter) | F2 |
| runtime running, headless profile | not supported; there is no sshd, and writing into a volume under a live process is a race | out of scope |

Visibility instead of magic: every transfer prints which transport it used, and `--via ssh|control` exists as an override for diagnostics. The override does not bypass any rule from Decision 1.

### Why SFTP through the existing SSH

- Zero new transport code: the channel, host key pinning, per-sandbox key authorization, the relay and the gateway already exist and are already tested (M5).
- `internal-sftp` runs as `dev`, so permissions and ownership are correct without a single `chown`.
- The same client as `smith ssh`: the CLI calls the system `sftp -F <managed config> -b - <alias>` with a batch script on stdin (`mkdir`, `put`, `get`, `chmod`), with no shell on the other side and no interpretation of file names. `scp` would give the same over the same protocol, but the `sftp` batch mode gives a deterministic order and mkdir; if a need for progress or parallelism shows up, a Go SFTP client over the same SSH configuration is a replacement without changing the command.
- It works while the agent runs. No stopping the sandbox to take a log.

### Why a chunk protocol for a stopped sandbox

A stopped sandbox has no sshd, but the volumes exist. The only way is the daemon: the CLI sends the file in chunks through the control channel, the daemon spools it under its state dir (not tmpfs, archives can be large), checks the SHA-256 and the length, then a helper container writes it into the volume as `dev`. For `get` the same in reverse: the helper archives only the requested paths, the daemon spools, the CLI pulls in chunks. That is a generalization of `image.import.*` into `blob.upload.*` and `blob.download.*`, with the same rules: `begin` gives an ID and the chunk size, chunks are sequential with an offset, `commit` checks the hash, `abort` and expiry delete the spool, an idempotency key per ID.

## Decision 3: the chunk transport is a shared block, git is not its consumer

| Consumer | Uses the chunk transport |
| --- | --- |
| `put` / `get` for a stopped sandbox | yes |
| `smith export` / `smith import` (finding #86) | yes; the archive stops travelling in one line |
| `smith image import` | already uses it; moves to the shared form without a behavior change |
| a git repository into and out of the sandbox | **no**; git goes with its own protocol over the same SSH channel (ADR-0015, candidate A); a bundle through the control channel is not done |

## What is deliberately not done

- A bind mount of anything from the host; `smith-runtime` does not even see the operator's files (ADR-0015).
- A transfer initiated by the sandbox. No push to the host, no "synchronization".
- Writing into a volume through a helper container while the runtime runs; for a live sandbox there is only SSH.
- Automatic unpacking, automatic `chmod +x`, automatic application of anything that arrived.
- Paths outside `/workspace` and `/home/dev`.

## Phases

**F1.** `put` and `get` over SFTP for a sandbox running in the interactive profile; path checks and the rules from Decision 1 on the CLI side; a metadata record in the registry and display in `inspect`; transport printout. Tests: unit for path validation and the batch script; integration through the relay like the M5 test, including `get` of a file that is a symlink outside the target (must be refused) and `put` into `/etc` (must be refused). Cheatsheet in the same commit (Rule 2).

Done when: `smith put task-42 .env --dest api/.env` while the agent runs, the file is `dev:dev` with `0600` in the sandbox, visible in `inspect`; `smith get task-42 build/report.html --out ./from-sandbox/` returns the file without a single change on the host outside that directory; none of that goes through the control channel.

**F2.** `blob.upload.*` and `blob.download.*` in the control protocol, with spool, hash and expiry; `export` and `import` move to them (closes #86, with a regression test over a 2 MiB archive); `put` and `get` for a stopped sandbox through the helper with a path filter; `image import` moves to the shared form.

**F3, if it is ever needed.** A running headless sandbox, through the daemon's `Exec`/`Stream`. Not planned; headless serves tests for now.

## Consequences

- The operator has one command for "put this there" and one for "give me this from there", without knowing about the transport; diagnostics see which one was used.
- The git integration (ADR-0015) depends only on SSH and does not wait for this feature.
- `.env` and similar go in only explicitly and visibly, so "I gave it the secrets" stays a separate decision with a trace in `inspect`.
- `export` and `import` become usable (#86) as a side effect of F2.
- Cost: two commands, a batch SFTP wrapper, a transfer table in the registry; in F2 two new method pairs in the protocol, a daemon spool directory and a path filter in the helper.

## Sources

- OpenSSH 9.0 release notes: [scp uses the SFTP protocol by default](https://www.openssh.org/txt/release-9.0)
- `images/interactive/sshd_config`: `Subsystem sftp internal-sftp`, `AllowUsers dev`
- `internal/access/manifest.go`, `SandboxAuthorizedKeys`: key options without a forced command
- `internal/control/protocol.go`: `MaxLineBytes`; `internal/controlapi/api.go`: `image.import.*`, `ImageChunkBytes`
- `docs/HANDOVER.md` 9.2: bundle and artifacts as untrusted input, S14

## Addendum, 30 October 2026 (VM backend, ADR-0037)

For the VM backend, `put`, `get`, `export` and `import` over a stopped sandbox work directly on the host directories of the virtiofs shares (`workspace`, `home`), without a helper container: `VolumeFileAccess` and `VolumeArchiver` get implementations over the file system, the interfaces do not change. Over a live sandbox SFTP through the relay stays the transport. Moving from a container to a VM is `export` then `import --profile vm-isolated`, cold and explicit (handover 26.3); `docker.qcow2` is not part of the export, it is a cache the guest rebuilds.

## Amendment, 30 November 2026: F2, the blob transfers and export and import on them

On the operator's word (30 November 2026, translated: "a new daemon method is fine, a separate pull request too"), the first part of F2 is built. What it is, against the phase as written:

- **Methods.** `blob.upload.begin` (size and SHA-256), `blob.upload.chunk` (sequential, by offset), `blob.upload.commit` (checks the size and the SHA-256; a corrupt upload is removed), `blob.upload.abort`; `blob.download.chunk` (up to `BlobChunkBytes`, 512 KiB, from an offset) and `blob.download.end`. A download is not begun by a method of its own: the call that produces an archive leaves it in one.
- **Export and import.** `sandbox.export` with `download` writes the archive into a download and returns its id, size and SHA-256 instead of the bytes; `sandbox.import` with `upload_id` reads a committed upload instead of `archive`. A dry run leaves the upload for the import that follows; an import uses it up, whether it succeeds or not. Without the new fields both behave as before, so older clients keep working for nearly empty sandboxes.
- **The spool** is `STATE_DIR/transfers`, a directory of its own that the daemon computes from its state directory and uses for nothing else; it is made without following a symbolic link at any component and kept at mode `0700` for the runtime account (`internal/transfers`). Its files are named `upload-*`, `download-*`, `export-*` (the spool of one volume while an export runs) and `import-*` (the entries of an archive while an import runs); a daemon that starts removes those (a killed one left them) and nothing else there. A transfer belongs to the caller that opened it (role and uid, as an image upload) and is dropped after an hour untouched; a download nobody started to read is dropped after ten minutes, since its client went away while the export ran. At most four uploads and four downloads are in flight, two of each per caller; one blob is at most 64 GiB, the uploads of one caller announce at most 64 GiB and all uploads in flight at most 96 GiB together. A transfer leaves 1 GiB free on the filesystem of the state directory for the registry: an upload needs three times its size (the import spools it once more and restores the volumes before the upload and the spool are gone) plus the same for the uploads in flight, less what of them has arrived; the spool of an import checks the room before its first write and every 64 MiB, and the restore checks room for what the spool holds before it starts; an export checks before its first write and every 64 MiB. The free space is the fragment count times the fragment size (`f_frsize` on Linux). A download of no bytes is refused (a repeated export the journal answered writes nothing).
- **The CLI.** `smith export` asks for a download, reads it in chunks into a partial file beside `--out`, checks the SHA-256 and gives it the name `--out` only when it is whole: with `--force` by a rename, without it by a hard link, which fails when the name was taken meanwhile. `smith import` checksums the file, uploads it in chunks, commits it and names it in the import, without reading it into memory, and drops the upload afterwards whatever happened. Against a daemon from before these methods (the CLI reports it with the code `DAEMON_OLDER` when the daemon does not know a blob method or the `download` or `upload_id` parameter) both send the archive in one call as before, which the CLI tries only for an archive that fits one line; the daemon bounds an archive in the result of an export the same way, so the old path never buffers a large one.
- **The import streams.** The daemon reads the archive once, into one spool file per entry (the manifest comes last in an export, so the entries wait until it says which are volumes); the manifest is bounded at 256 KiB (the import returns it in its result, one line of the protocol) and the archive at 16 entries, and an entry twice is refused. A sparse entry is refused in the archive and in a volume: the archive reader expands it into its declared size, so a few kilobytes of archive could write any number of zeros, and an export never writes one. A cancelled call stops the spool. Each volume is validated from its file (paths, types, links, a file at most `MaxExportFileBytes`, the digest) before the sandbox exists, and restored from it through a pipe that rewrites the entries for the backend as the backend reads; a backend that stops reading before the last entry fails the restore. Finding C9 of the code review of October 2026 had made the export spool to a file; this closes its import half, so neither direction holds an archive in memory. Within a volume, an entry at or below a link of the same archive is refused, and so is a name that is not clean (a directory may end in slashes; exports made before named one with two), the name `.`, and a second thing at one path or a file used as a directory, which would fail the restore after the sandbox exists; a name that merely contains `..`, such as `pages/[...slug].tsx`, imports (it was refused before): each link is checked on its own (it stays inside the volume), but the VM backend extracts on the host and followed a link it had written, so a chain (`d/up -> ..`, `d/up/esc -> ..`, then `d/up/esc/x`) wrote outside the volume, anywhere under the state directory. The VM extract also refuses an entry whose path runs through a link and an entry named like its own mark `.smith-initialized`, and opens files, the mark too, with `O_NOFOLLOW`. A link whose target runs through another link of the archive is not refused: a running sandbox can make such links in its volume anyway, and they are a workspace's own (pnpm links to links); the line held is that nothing on the host writes through one. the container backend extracts inside a helper container with only the sandbox's volumes and was contained. Found by the security review of this change on 30 November 2026, present since the export and import of the VM backend.
- **The names in a volume archive.** The VM backend named the entries relative to the volume, the container backend and the export and import under the base name of the mount; the VM backend now does as the container backend, and an export refuses a name outside the mount. Before, an import into a VM sandbox put its files one level too deep and an export of one cut the base name off the front of top-level names: a VM sandbox imported before holds its content one level too deep and needs it moved up by hand, and an archive exported from a VM sandbox before carries the cut names.
- **Not done here:** `put` and `get` for a stopped sandbox and the move of `image import` to the shared methods.
- **Tests:** a regression test exports a sandbox whose archive is about 6 MiB and imports it again, compares the file, finds nothing left in the transfers directory and its mode `0700`, and refuses an `--out` that exists or appears during the export (`cmd/smith`, `TestExportAndImportOfASandboxLargerThanALine`); a stand-in daemon from before the blob methods checks that only its refusals, as `cl.call` reports them, choose the one-call path (`TestAnOlderDaemonIsToldApart`); unit tests of the transfers cover the order, the checksum, the caller, the counts per caller, the room on the disk, the bounds, the expiry of an unread download, an empty download, a dry run, a failed export and the sweep at start (`internal/daemon/blobs_test.go`); the import tests cover the spool left behind after a success, a dry run and a failure, archives of another shape, sparse entries and chains of links, the reserve of the spool and the restore, a cancelled import, a backend that stops reading early and one that names entries outside the mount (`internal/sandbox/importspool_test.go`); the VM backend tests cover its names and its refusal of entries through links (`internal/backend/qemu`); an export to a filesystem without hard links is covered in `cmd/smith`.
