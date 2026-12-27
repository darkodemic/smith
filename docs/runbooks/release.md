# Runbook: cutting a release

A release is a tag on `main`. The workflow `.github/workflows/release.yml` turns it into a GitHub Release with two files, `smith-VERSION-linux-amd64.tar.gz` and `SHA256SUMS`, and takes the text of the Release from `CHANGELOG.md` (ADR-0042). Nothing is uploaded by hand.

This runbook is for whoever cuts the release. Installing Smith is in [`quickstart.md`](quickstart.md).

**While the repository is private, a tag publishes nothing** (ADR-0042 D4, 27 November 2026). The workflow runs the checks, the gates, the build and the smoke test, uploads no artifact and skips `publish`; the `build` job says so in a notice. Steps 1 to 4 are the same. A tarball for a tester is built on a development host: `task release RELEASE=1` on a clean checkout of the tag writes it and `SHA256SUMS` into `dist/release/`. In the public repository the upload and `publish` turn on by themselves.

```mermaid
flowchart TD
    A["1. release pull request:<br/>helper pins, changelog"] --> B["2. dry run on the pull request<br/>with the lock gates"]
    B --> C["3. merge on GitHub"]
    C --> D["4. tag the merge commit, push the tag"]
    D --> E{"5. workflow<br/>passes?"}
    E -- yes --> F["GitHub Release"]
    E -- no --> G["6. the tag stays;<br/>fix through a pull request,<br/>next version number"]
    G --> D
```

## Version names

- `vMAJOR.MINOR.PATCH` is a release. Its notes are the section `## [MAJOR.MINOR.PATCH]` of the changelog.
- `vMAJOR.MINOR.PATCH-rc.N` is a release candidate. Its notes are the section `## [Unreleased]`, and the Release is marked as a pre-release.

Any other tag that starts with `v` is refused by the workflow. That includes a number written with a leading zero (`v0.2.0-rc.03`, `v0.02.0`) and `-rc.0`: candidates count from 1. A refused tag stays in the repository like a failed one, so check the spelling before the push.

A version number is used once. A pushed tag stays where it is, whether or not its run produced a Release (step 6), so the gates are tried on the local tag before the push (step 4).

## 1. The release pull request

On a branch named `release/VERSION` (for example `release/0.2.0-rc.1`), in its own worktree, from the current `origin/main`. The prefix `release/` matters: it is what makes the dry run of step 2 apply the lock gates.

**Helper pins.** The four image helpers are built from this repository, and `components.smith-helpers` in `images/versions.lock.yaml` pins their SHA-256. Print the entry for the current tree:

```sh
task helper-pins
```

It builds the binaries and the helpers and prints the `smith-helpers:` block. Replace the existing entry in the lock with it and read the diff: only the helpers that changed since the last release get a new checksum. `task helper-pins` warns when the tree is dirty; commit or set aside other changes first, because pins from a tree that is not the committed one will not match at the tag.

The entry names the commit the pins were computed from, which is the commit before this one. That is expected: a commit cannot contain its own hash, and the checksums are what is verified.

**Changelog.** For a release, rename `## [Unreleased]` to `## [VERSION] - DATE` and open a new, empty `## [Unreleased]` above it. For a release candidate leave the changelog as it is.

**Check before pushing:**

```sh
task release PINS=1
task release-smoke PINS=1
```

The first refuses a lock with an unresolved pin or a helper that differs from its pin; the second extracts the tarball and asks the extracted `smith-imagebuild`, with Go off `PATH`, whether the shipped lock accepts the shipped helpers.

## 2. The dry run

The pull request runs the `build` job of the release workflow with the same two commands. It must be green, and its log shows the checksum of every helper as the runner built it. A difference between the runner and the host the pins came from fails here, before any tag exists.

In a public repository the job also uploads the tarball as the workflow artifact `release`, kept for seven days. That file is a development build named after `git describe`; it is not the release.

## 3. Merge

The pull request is merged on GitHub with a merge commit, like every change.

Tag soon after the merge. A change merged in between that touches a helper, a module a helper imports or the Go version changes the helper bytes, and the workflow then refuses the tag; the pins have to be recorded again in a new release pull request.

## 4. The tag

On the merge commit, which must be on `main`:

```sh
git fetch origin
git tag -a vVERSION -m "Smith VERSION" origin/main
```

`git tag -a` makes an annotated tag with the message given by `-m`; the last argument is the commit it names. The tag is local so far.

**Try the gates before the push.** With the tagged commit checked out and a clean tree:

```sh
task release RELEASE=1
task release-smoke RELEASE=1
```

These are the commands of the workflow's `build` job. They refuse a `git describe` that is not exactly the tag, an unresolved or wrong pin, a missing changelog section and a tarball that does not work without Go. The two gates only the workflow has are the form of the tag name and the commit being on `main`. When one of the commands refuses, `git tag -d vVERSION` deletes the local tag; nothing reached the remote, and the version number is still free.

Then push:

```sh
git push origin vVERSION
```

It pushes that one tag and nothing else. From here on the tag cannot be deleted or moved.

## 5. What the workflow checks

Three jobs run for the tag:

- `checks`: everything `ci.yml` runs on a pull request, on the tagged commit.
- `build`: the tag has one of the two forms above and `git describe` gives exactly it; the commit is on `main`; the lock has no `PIN_REQUIRED` and every helper has its pinned checksum; the changelog has the section; the extracted tarball reports the tag as its version and works without Go. Then it hands the tarball, `SHA256SUMS` and the notes to the next job.
- `publish`: creates the Release from those files. It is the only job with write access and runs after the other two.

When all three pass, the Release is on the repository's Releases page. For a second opinion, build the tag locally: `task release RELEASE=1` on a clean checkout of the tag, with the Go of `mise.toml`. The archive is made to be reproducible, so its checksum should be the one in the published `SHA256SUMS`. A difference is a finding to record in an issue, with the output of `go version` on both machines; it does not by itself mean the Release is wrong.

## 6. When the workflow fails

A tag whose run failed has no Release, and it stays (operator, 9 December 2026). The ruleset `release tags` of the repository refuses deleting or moving a tag that starts with `v`, for every account, so a version number that reached the remote names one commit for good. Do not retry by hand what the workflow refused.

1. Read which gate refused, in the log of the `build` or `checks` job.
2. Fix the cause through a pull request. When a helper pin is what failed, that is a new release pull request (step 1).
3. Tag the new merge commit with the next version number: the next `-rc.N` after a release candidate, the next patch version after a release. After a failed release the pull request of step 2 also renames the changelog section to the new version and says in one line under the heading that the skipped version was tagged and never published.
4. Leave the failed tag as it is. It has no Release, so the Releases page does not show it.

A tag with a mistyped name or on the wrong commit needs no fix in the tree: tag the right commit with the right name. When both tags are on one commit, `git describe` names the annotated tag that was made later, which is the new one.

A run that failed for a reason outside the repository (a runner or network fault) can be run again from the Actions page; the tag and the version stay the same.

## What a release does not have yet

- No signature and no attestation. `SHA256SUMS` tells a damaged download from a whole one; it does not prove who published the Release (ADR-0042 D5).
- No `.deb`, `.rpm` or `.pkg.tar.zst` (ADR-0017, paused), no macOS client, no `aarch64`.
