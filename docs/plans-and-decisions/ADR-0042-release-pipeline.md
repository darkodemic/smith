# ADR-0042: Release pipeline, minimal form: a tag publishes a tarball with checksums, the image helpers are pinned

Status: PROPOSED (26 November 2026); the operator answered the three questions of section 7 the same day; slices 1 and 2 are implemented (the tarball and its tasks, the release workflow); slice 3 has the helper pins in the lock and the release install in the README and the quickstart, and the first tag `v0.2.0-rc.1` follows its merge; since 9 December 2026 a failed tag stays and the next attempt takes the next version number (D4); 19 December 2026: the question D5 left open is decided in ADR-0017, provenance is a build attestation (note under D5); 20 December 2026: a tag with a leading zero in a number is refused (D1) | Date: 26 November 2026 | Related: ADR-0017 (packaging and distribution: D4 release channel, D5 image helpers, D6 signing), ADR-0039 (CI, actions by commit SHA), ADR-0013 (image inputs), ADR-0027 (component pins), `images/versions.lock.yaml`, `Taskfile.yml`, `cmd/smith-imagebuild`, `.github/workflows/ci.yml`

## 1. Context

Smith has one tag (`v0.1.0`), no GitHub Release and no published binary. Whoever wants to try it needs the repository, Go and go-task to run `task build`, and then `--allow-unpinned-helpers` on every image build, because `components.smith-helpers` in the lock is `PIN_REQUIRED`.

The issue behind this ADR asked for the whole release pipeline. The operator's scope for now (26 November 2026): a tag makes a Release with a tarball and checksums, and the helpers are pinned. Native packages and attestation come later.

Facts from the code (checked on `main` on 26 November 2026):

- **A tarball install already takes everything from the directory of the running `smith`.** `smith install` copies the host binaries from the directory of its own executable (`cmd/smith/setup.go`), reads the lock from `<root>/images/versions.lock.yaml` and runs `smith-imagebuild` from the same `bin/`, in `<root>`, with the recipes under `<root>/images` (`sourceTree` and `imageBuilderBinary` in `cmd/smith/setup_image.go`). `<root>` is the directory above `bin/`. Nothing there asks for a git checkout or for Go.
- **One step does need Go.** In tarball mode `smith-imagebuild` compiles the four image helpers into `bin/linux-amd64` on every build and refuses when Go is not on PATH (`resolveHelpers`, ADR-0017 addendum of 22 October 2026, T-0004). Only a package build uses prebuilt helpers.
- **The helper build does not depend on the commit or the directory.** The helpers are built with `CGO_ENABLED=0`, `-trimpath`, `-buildvcs=false`, `-ldflags "-s -w"` and no version stamp, with the toolchain of `go.mod`. None of them imports `internal/version` or embeds the lock. Built from two different directories of the same commit on the reference host, by `task image-helpers` and by the command line of `goBuild`, the four binaries had the same SHA-256. A GitHub runner builds the same bytes: in the dry run of the release workflow on its own pull request (26 November 2026) the four checksums were the ones of the reference host for the same commit, and so was the inputs digest of the interactive image that the extracted tarball reported.
- **The pin machinery exists.** `task helper-pins` prints the lock entry with a SHA-256 per helper, `verifyHelpers` refuses a helper whose hash differs from a resolved pin, `smith lock verify` fails while any entry is `PIN_REQUIRED`, and `--allow-unpinned-helpers` turns a mismatch into a label on the image.
- **The package tooling has the pieces a tarball needs.** `internal/packaging` lists the host binaries, the image helpers and the files of `images/` that are shipped (`ImageFiles`, without `spikes/` and the context drop zones), `ParseDescribe` and `IsRelease` tell a clean exact tag from a development build, `task licenses` writes `THIRD_PARTY_LICENSES`, and `nfpmgen` already writes a `SHA256SUMS`.
- **CI** (`ci.yml`, ADR-0039) runs the checks on pull requests and on `main`, with read-only permissions and every action pinned by commit SHA. Nothing runs on a tag.
- The repository is private until the move to the public one.

## 2. Decision

### D1. A release is a tag on `main` and two files

A tag `vMAJOR.MINOR.PATCH`, or `vMAJOR.MINOR.PATCH-rc.N` for a release candidate, on a commit that is on `main`, produces a GitHub Release with (since 20 December 2026 no number of the tag may have a leading zero and N counts from 1, because the package version is derived from the tag and package managers compare numbers; ADR-0017, addendum of that day):

- `smith-<version>-linux-amd64.tar.gz`
- `SHA256SUMS`

The text of the Release is the version's section of `CHANGELOG.md` (ADR-0017 addendum of 21 November 2026); a release candidate takes the `[Unreleased]` section and is marked as a pre-release.

Not part of this form: `.deb`, `.rpm` and `.pkg.tar.zst` (ADR-0017 D4, D8 and D9 stay paused), a signature or an attestation (D5 below), a macOS client binary (issue #7: the client was never run on a Mac), `aarch64`.

### D2. The tarball is a build tree without the sources

```text
smith-<version>/
  bin/smith  smithd  smith-egress  smith-imagebuild
  bin/smith-ingress  smith-authorized-keys  smith-control-stdio
  bin/linux-amd64/smith-session-init  smith-connect  smith-fake-agent  smith-git-credential
  images/versions.lock.yaml
  images/interactive/  headless/  vm/
  LICENSE  THIRD_PARTY_LICENSES  README.md
```

The layout is the one `task build` leaves in a clone, so the install command is the same as from source, `bin/smith install`, and no install mode is added: `internal/paths` keeps `tarball` and `package`.

- `bin/` holds the host binaries of `task build` (static, version from the tag). The version-stamped host builds of the four helper commands, which `task build` also writes into `bin/`, are left out; nothing on the host runs them.
- `bin/linux-amd64/` holds the image helpers of `task image-helpers`, the files the lock pins.
- `images/` is exactly `packaging.ImageFiles`, the tree a package would ship.
- The archive is reproducible: entries sorted, owner 0, every timestamp `SOURCE_DATE_EPOCH` (the commit date), gzip without a name or time. Two builds of one tag give the same file, so the published `SHA256SUMS` can be checked against a local `task release`.

One change in the code makes this tree usable without Go: in tarball mode, in a working directory **without `go.mod`**, `smith-imagebuild` takes the helpers in `bin/linux-amd64` as they are and never compiles. A missing helper is refused with a message that names the release tarball. In a source tree nothing changes: `go.mod` is there, and the helpers are compiled on every build (T-0004). The risk T-0004 closed, an image with helpers older than the tree, does not come back through this door: a release tree has resolved pins, and `verifyHelpers` refuses any helper whose hash is not the pinned one.

The messages of `smith install` that say "the source tree" when `smith-imagebuild` or the recipes are missing are reworded to cover an extracted release.

### D3. The helper pins are recorded in the pull request that prepares a release, and verified at the tag

- **Where the pins come from.** The pull request that prepares a release replaces the `components.smith-helpers` entry in `images/versions.lock.yaml` with the output of `task helper-pins` and reviews the diff, like every other pin. This works because of the third fact of section 1: the commit that adds the pins changes only the lock, so the helpers built from it, and from the merge commit that gets the tag, are the bytes that were pinned.
- **What the entry names.** Its `version` and `source` name the tree the pins were computed from, which is the parent of the pin commit. A commit cannot contain its own hash, and the move to the public repository rewrites the hashes anyway. The SHA-256 values are the pin; they do not change in a history rewrite.
- **The gate.** The release build compiles the helpers from the tagged commit and refuses to produce a tarball when one differs from the lock, or when the lock has any `PIN_REQUIRED`. A release therefore cannot ship helpers its own lock rejects.
- **Between releases** the entry on `main` describes the helpers of the last release. A build from a tree whose helpers changed since is refused without `--allow-unpinned-helpers` and labelled with it: the development flow of today. The one difference is that a tree whose helpers still match the pins builds without the flag.
- **No check on pull requests that the pins are current.** It would force a new pin into every change of a helper, of a module a helper imports or of the Go version, and two such pull requests open at once would conflict on the lock.

### D4. A release workflow with a read-only build and a separate publish job

`.github/workflows/release.yml`, with the rules of ADR-0039: every action by full commit SHA, tools from `mise.toml`, no repository secret.

```mermaid
flowchart TD
    prep["Release pull request:<br/>helper pins in the lock,<br/>changelog section"] --> merge["Merged on GitHub"]
    merge --> tag["Operator pushes the tag vX.Y.Z"]
    tag --> checks["checks: the ci.yml jobs<br/>on the tagged commit"]
    tag --> build["build (contents: read):<br/>gates, task release, smoke test"]
    build --> gate{"Gates and<br/>smoke test pass?"}
    gate -- no --> stop["No Release; the tag stays,<br/>the fix goes through a pull request<br/>and gets the next version number"]
    gate -- yes --> art["Workflow artifact:<br/>tarball, SHA256SUMS, notes"]
    checks --> pub["publish (contents: write):<br/>gh release create"]
    art --> pub
    pub --> rel["GitHub Release"]
```

- **Triggers.** A pushed tag `v*` runs all three jobs. A pull request that touches the release files (`release.yml`, `Taskfile.yml`, `internal/packaging/**`, `cmd/smith-imagebuild/**`, `images/versions.lock.yaml`) and a manual `workflow_dispatch` run `build` only, as a dry run: the tarball is a workflow artifact and nothing is published. A change of the pipeline is thereby tried before a tag depends on it.
- **Off while the repository is private** (operator, 27 November 2026). The artifact storage quota of the account was used up that day and refused the upload, which failed the dry runs of two pull requests whose gates had passed. Until the move to the public repository nothing is uploaded: the upload step of `build` and the whole `publish` job have the condition `!github.event.repository.private`. A tag in the private repository therefore gets `checks`, the gates, the build and the smoke test, and no Release; `build` says so in a notice. Both steps stay in the workflow and turn on by themselves in a public repository, where artifact storage is not metered. Until then a tarball for a tester is built on a development host: `task release RELEASE=1` on a clean checkout of the tag.
- **The release pull request is checked before the tag.** On a pull request from a branch `release/...` the dry run applies the two gates about the lock (`task release PINS=1`: no unresolved pin, every helper as pinned). A wrong pin, or a runner that builds other bytes than the host the pins came from, fails on that pull request and not after the tag was pushed.
- **`checks`** calls `ci.yml` as a reusable workflow (`workflow_call` is added to it), so a tag gets the same build, lint, tests, secret scan and `govulncheck` as a pull request, from one definition.
- **`build`** has `contents: read`. Its gates, in order: the tag has the form of D1; the tagged commit is reachable from `origin/main` (Rule 4 of the project instructions: `main` changes only through pull requests); `git describe` is a clean exact tag (`packaging.IsRelease`); `smith lock verify` passes; the helpers match their pins (D3); the changelog has a non-empty section for the version. Then `task release` writes the tarball, `SHA256SUMS` and the notes file.
- **Smoke test of the artifact**, in the same job: the tarball is extracted into an empty directory, `bin/smith version` must print the tag, and `bin/smith-imagebuild --print-inputs interactive`, run there with Go removed from `PATH`, must report inputs without a refusal. That proves D2 and D3 on the file a tester downloads. It needs no Docker daemon.
- **`publish`** runs only for a tag, after `checks` and `build`. It is the only job with `contents: write`; it checks nothing out and runs no build tool, only `gh release create --verify-tag` with the downloaded artifact.
- **The same entry point locally.** `task release` and `task release-smoke` are what the workflow runs. With `RELEASE=1` they apply the gates (as `task packages RELEASE=1` does today); without it, `task release` builds a development tarball from any commit and reports what a release would refuse, which is what the dry run uses. The gates that read the tree are in `nfpmgen tarball -release` and are refused before anything is written; the two that read git (the form of the pushed tag, the commit on `origin/main`) are steps of the workflow.
- **A failed release.** A tag whose workflow fails has no Release, and the tag stays (operator, 9 December 2026; until then the tag was removed and the new commit got the same version). The ruleset `release tags` of the public repository refuses deleting or moving a `v*` tag, for every account, so a pushed version number names one commit for good. The fix goes through a pull request, and its merge commit gets the next version number: the next `-rc.N` after a release candidate, the next patch version after a release. To keep a number from being spent on a refusal, the gates that read the tree are run on the local tag before it is pushed (`docs/runbooks/release.md`, step 4). A tag is pushed by the operator or on the operator's word, like a merge.

### D5. Checksums only; signing and attestation stay open

`SHA256SUMS` lies next to the tarball on the same Release. It tells a damaged or cut-off download from a whole one. It does not protect against a replaced Release, because whoever can replace the tarball can replace the sums. The README says so in the install section. Whether provenance becomes the GPG key of ADR-0017 D6 or a build attestation is decided when packages are taken up again; this ADR does not close D6.

Decided on 19 December 2026 (operator; ADR-0017, addendum of that day): provenance is a build attestation, and no project GPG key is made. The workflow does not generate one yet; the step is added with the packages, and where it runs is an amendment of D4 in that pull request. Until then a Release has the attestation GitHub makes for an immutable release (`gh release verify TAG`), and `SHA256SUMS`.

### D6. Documentation

- `README.md` and `docs/runbooks/quickstart.md`: install from a release (download, `sha256sum -c`, extract, `bin/smith install`) before the build from source; `--allow-unpinned-helpers` described as the flag of a source build whose helpers differ from the pins. These two change in the release pull request of slice 3, together with the pins: until then the lock is `PIN_REQUIRED` and no Release exists, and they would describe neither.
- A new `docs/runbooks/release.md`: how a release is cut (the pull request with the pins and the changelog, the tag, what the workflow checks, what to do when it fails).
- ADR-0017 gets an addendum: the first step of D4 is the tarball alone, the helper pins of M12.4 are done here, D6 stays open.
- `CHANGELOG.md`: the release install and the pinned helpers.
- `docs/CLI_CHEATSHEET.md` (Rule 2): the surface of `smith` does not change. If a `Short` or `Long` text of `smith install` is reworded, the cheatsheet follows in the same commit.

## 3. Slices

Each slice is one pull request against `main` from its own worktree.

| # | Branch | Content | Checked by |
| --- | --- | --- | --- |
| 1 | `feat/release-pipeline` | This ADR. `smith-imagebuild`: prebuilt helpers in a tree without `go.mod`, with tests through the injected `deps`. `nfpmgen tarball` (the archive of D2, `SHA256SUMS` and `RELEASE_NOTES.md`, from the lists in `internal/packaging`), `task release` with the gates of D4 and `task release-smoke`. `task image-helpers` takes the toolchain of `go.mod` and clears `GOFLAGS`, `GOAMD64` and `GOEXPERIMENT`, the way `goBuild` does. Reworded messages. | Unit tests. On the reference host, 26 November 2026: two runs of `task release` gave the same file; `task release-smoke` passed (the extracted `smith-imagebuild --print-inputs interactive` used the shipped helpers with Go off `PATH`); `bin/smith install --plan` in the extracted directory planned the binaries from its `bin/` and the lock from its `images/`. Not done: an applied install from the tarball. |
| 2 | `ci/release-workflow` | `release.yml`, `workflow_call` in `ci.yml`, the lock gates alone as `PINS=1` (`nfpmgen tarball -pins`), `docs/runbooks/release.md`, the addendum of ADR-0017. | `actionlint` with `shellcheck` over both workflows. The dry run on the pull request itself passed, and the helper checksums of the runner are the reference host's (section 1). The tag path of the workflow (`checks`, the gates, `publish`) runs for the first time with the tag of slice 3. |
| 3 | `release/<version>` | The first release pull request: helper pins in the lock, the release install in `README.md` and `docs/runbooks/quickstart.md`. After the merge the operator pushes the tag `v0.2.0-rc.1`. | On the reference host, 26 November 2026, with the pins of `task helper-pins` in the lock: `smith lock verify` reports no pending pin, `task release PINS=1` accepts the four helpers, and `task release-smoke PINS=1` gets the inputs of the interactive image from the extracted tarball without a refusal. The dry run with the lock gates on the pull request; then the workflow publishes the Release. The operator installs from the downloaded tarball on a host without Go; the clean-VM install test is issue #1 and takes this tarball as its input. |

Slice 1 leaves the lock at `PIN_REQUIRED`, so nothing changes for a source build until slice 3. With the pins of slice 3 the inputs digest of the image changes once, so the next `smith install` on a host that has an image does one full rebuild.

## 4. Consequences

Positive:

- A tester needs the tarball and nothing else: no clone, no Go, no go-task, no `--allow-unpinned-helpers`.
- The `Image lock` warning of `smith doctor` (unresolved pins) goes away with the first pin.
- No new install mode and no new command of `smith`; the release install is the tarball mode that the reference host has run since September.
- The pins hold across the history rewrite of the move to the public repository, because they are checksums of content.

Negative:

- The image inputs record the unpinned helpers (`UNPINNED`, ADR-0013). Once the pins exist and match, that value becomes empty, so the first `smith install` after slice 3 on a host with an existing image does one full image build.
- A tarball install does not copy `smith-imagebuild` or the recipes to the host, as today. The extracted directory is what builds the image, so the tester keeps it until the install is finished, and needs it again to rebuild the image.
- The pins on `main` go stale with the first change of a helper after a release (D3). That is visible only as the flag a source build needs, which it needs today on every build.
- Until the move to the public repository the Release is in a private repository: a tester needs read access to it.

Risks:

- **A runner that does not produce the bytes the reference host does.** Measured for slice 2 and not the case (section 1). It can come back with a change of the runner image or of the build flags; the dry run with the lock gates on the release pull request (D4) is where it would show, before a tag. The pins would then be taken from that dry run instead of from `task helper-pins` on a development host. A release stays correct either way, because the tarball carries the helpers of the same build that passed the gate; only a source build on another machine would then need the flag even at the tag.
- **A Dependabot update of Go or of a module a helper imports, merged between the release pull request and the tag,** changes the helper bytes. The gate of D4 refuses that tag; the pins are recorded again.
- **Behaviour of an installed `smith` once the extracted directory is gone** (the saved plan keeps its path as the dist directory) was not tried. It is part of the install check of slice 3.

## 5. Alternatives considered

| Alternative | Why not |
| --- | --- |
| A third install mode (`release`) baked in through `internal/paths`, with `smith-imagebuild` and the recipes installed under `/usr/local` | More correct in the long run, since the host would not depend on the extracted directory. It touches setup, uninstall, the manifest and doctor, which is not a minimal form. Can follow without changing the tarball's name or the workflow. |
| `smith install` passes `--skip-go-build` when the tree has no `go.mod` | The manual `bin/smith-imagebuild interactive` of the runbook would still fail in a release tree. One rule in `smith-imagebuild` covers both paths. |
| Pins checked on every pull request | See D3: churn in the lock and conflicts between parallel pull requests, for a value that only a release reads. |
| The workflow computes the pins and commits them at the tag | A workflow that writes to `main` breaks Rule 4 and needs a write token in the build job; and the tagged commit would no longer be the one that was reviewed. |
| Helpers not pinned at all in a release tree, trusted because they came in the tarball | The lock would keep `PIN_REQUIRED` and every image of a release would carry the "unpinned" label, which is the state the release pipeline exists to end. |
| goreleaser | It would replace `task build` and the version and path injection that `Taskfile.yml` and `internal/packaging` already own, for two files. |
| A third-party release action | `gh` is on the runner; one more action is one more pinned SHA and one more party with the write token. |
| One job with `contents: write` | The build would run the whole toolchain and the repository's code with a token that can publish. Two more pinned actions (artifact upload and download) buy the separation. |

## 6. Out of scope

Native packages and their linters (ADR-0017 D3, D8, D9), an apt, dnf or pacman repository, signatures and attestations (ADR-0017 D6), a published image (ADR-0017 D5, the legal question B9), macOS and `aarch64` artifacts, GitHub repository settings such as immutable releases and tag protection (they are set on the public repository).

## 7. Questions to the operator

1. **The first tag.** Decided (operator, 26 November 2026): `v0.2.0-rc.1`, in the present private repository. It proves the pipeline and is the input of issue #1; the first public version is tagged in the new repository.
2. **Keeping the extracted directory** (section 4, second negative). Decided (operator, 26 November 2026): accepted for the minimal form, and the README says so. What happens when the directory is gone is GitHub issue #22: the installed `smith` fetches the release tree again and uses it. The directory holds prebuilt files only: neither the install nor a later image build compiles anything, and no step of either needs Go.
3. **The dry run on pull requests** (D4). Decided (operator, 26 November 2026): kept.
4. **Artifacts and the Release in the private repository** (D4). Decided (operator, 27 November 2026): nothing is uploaded and nothing is published until the repository is public; the build and its gates run, the upload and `publish` stay in the workflow, switched off. `publish` has therefore never run.
