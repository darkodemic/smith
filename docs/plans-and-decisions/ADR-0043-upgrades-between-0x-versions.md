# ADR-0043: Upgrades between 0.x versions: what an upgrade keeps, and where a break is announced

Status: ADOPTED (26 November 2026). The operator the same day: the public release need not be 1.0, it can be 0.x.0, with a few versions that others test, and 1.0 is locked after a couple of months; the rule below was proposed to him and accepted as proposed. Nothing is implemented by this ADR: it is a rule for the releases from 0.2.0 on, and section 5 lists what it asks of later work | Date: 26 November 2026 | Related: ADR-0040 (D4, no migration from the earlier directory names), ADR-0042 (release pipeline, the first tag), ADR-0034 (documented configuration, obsolete keys), ADR-0027 (image refresh and `smith upgrade`), ADR-0033 (remote use), ADR-0010 (launch wrapper, addendum of 26 November 2026), GitHub issues #16 and #24, `CHANGELOG.md`

## 1. Context

Until now Smith had one installation, the reference host. ADR-0040 D4 could therefore say "no migration": the operator removed the old installation with the build that made it and installed again.

That ends with the first public version. It is 0.2.0 (ADR-0042 section 7, question 1: `v0.2.0-rc.1` in the present repository, the public tag in the new one after issue #24). From then on other people have installations with sandboxes in them, and the 0.x period exists so that they test several versions in a row. The same period is also the last chance to change paths, configuration keys and the CLI surface before 1.0 fixes them. The two pull against each other, and without a rule each release would decide again how much an upgrade may cost its testers.

What the code does today (checked on `main` on 26 November 2026):

- **Registry.** `smithd` applies the pending migrations when it opens the registry (`internal/store`, 27 migrations, numbered consecutively). A registry whose schema is newer than the build is refused with a precondition error, so there is no way back through the daemon.
- **Configuration.** `smith install` leaves an existing `/etc/smith/config.yaml` untouched and rewrites `config.reference.yaml` next to it. A key that was renamed is still read under its old spelling, and a key that was dropped is accepted and ignored; `smith doctor` reports both (`internal/config`: `LegacyKeysUsed`, `ObsoleteKeysUsed`). Refusing them would leave `smithd` in a restart loop after an upgrade.
- **Host setup.** `smith install` applies its plan over an existing installation; `--reapply` repeats a reviewed plan that did not change.
- **Sandboxes and images.** A sandbox keeps the image it was created with until `smith upgrade` moves it. Until then the new `smithd` talks to the helpers of an image an earlier version built. That boundary is real: the launch wrapper refuses a launch document with a field it does not know, so a new field would stop every agent in a sandbox that was not upgraded yet (met while fixing issue #55, ADR-0010 addendum of 26 November 2026).
- **Client and workstation.** A client device and a workstation can run different builds (ADR-0033). The control protocol carries a version number, 1 since the start, and a mismatch is refused.
- **Uninstall.** An installation is removed by the build that is installed.

## 2. Decision

### D1. The supported upgrade is from the release before

An upgrade from the previous 0.x release to the next one is supported: install the new release over the old one with `smith install`, then `smith upgrade --all`. It is checked before each release (D6).

An upgrade that skips releases is not checked. It usually works, because the registry migrations accumulate, but the upgrade notes of the releases in between apply one after the other, and a break in any of them (D3) is a break of the whole jump.

### D2. What an upgrade keeps

Without a manual step, an upgrade inside the supported path keeps:

- the registry: projects, sandboxes, auth profiles and their grants, agent setups. A migration that was part of a release is never edited afterwards; a correction is a new migration;
- the secrets of the auth profiles;
- the sandboxes with their workspaces, homes and volumes. A sandbox runs on its old image until `smith upgrade` moves it;
- `config.yaml`. A renamed key keeps its old spelling as an alias for at least the next minor release, and `smith doctor` names it. A dropped key is ignored and named the same way.

### D3. A break is allowed in 0.x, and it is announced in one place

A 0.x release may break the upgrade when keeping it would cost more than it is worth before 1.0: host paths, the layout of the state directory, the protocol between `smithd` and the image helpers, anything where the alternative is migration code that lives for one release.

Every such break is written under a heading **Upgrade notes**, the first one in the section of that version in `CHANGELOG.md`. The release workflow publishes that section unchanged as the text of the GitHub Release (ADR-0042, `docs/runbooks/release.md`), so the notes are also the top of the release notes. The entry says:

- what breaks and for whom (every installation, only VM sandboxes, only remote clients);
- the exact steps, in order, with the commands;
- what is lost. A break that costs the sandboxes says so in those words, and says what to push or `smith export` first.

A release without that heading promises D2.

### D4. Commands and flags

A command or flag may be renamed or removed in 0.x without a deprecation period. The change is in the `Changed` section of the changelog and, when a script that used the old form would now fail, also in the upgrade notes.

### D5. `smithd` and the images of the release before

A release runs the agents of sandboxes whose image the previous release built, until those sandboxes are upgraded. Where that cannot hold, the upgrade notes say that `smith upgrade --all` comes before any agent is started.

The launch document is the known place: it gets no new field while images of the previous release may still read it.

### D6. The upgrade is checked before a release

From the release after 0.2.0 on, the checks before a tag include one upgrade on a clean machine: install the previous release, create a sandbox with an agent, install the new release over it, `smith upgrade --all`, and the agent resumes its conversation. The result is recorded with the release's install check (issue #16 and its successors).

For 1.0 that check is an automated test, and the upgrade from the last 0.x release to 1.0 is supported without a break.

### D7. Client and workstation run the same release

In 0.x a client device and its workstation are expected to run the same release. A mismatch that the control protocol or the version check can see is reported with what to install; nothing more is promised across versions.

### D8. No downgrade

Going back to an older release is not supported. The registry refuses a build older than its schema. The way back is what the operator saved before the upgrade; Smith does not make that copy (section 6).

### D9. Nothing before 0.2.0 is an upgrade source

No installation older than 0.2.0 exists outside the reference host. ADR-0040 D4 stands for everything before it: such an installation is removed with the build that made it.

## 3. Consequences

- A tester can follow the 0.x releases with the same sandboxes, and knows before installing when that is not the case.
- Breaking changes stay possible until 1.0, at the price of one written entry each. The entry is the cost that keeps a break a decision and not an accident.
- The rule adds one check per release (D6) and one constraint on everyday work (D5): a change that touches what `smithd` and the image helpers say to each other has to ask what an image of the previous release does with it.
- D1 names the release before, not "any earlier release", so there is no growing matrix of upgrade paths to keep working.

## 4. Alternatives

| Alternative | Why not |
| --- | --- |
| Promise full compatibility from 0.2.0 on | It fixes paths, keys and the CLI at the moment the 0.x period starts, and that period exists to change them on the word of the people who test |
| Promise nothing: every release may ask for a reinstall, as ADR-0040 D4 did | A tester loses the sandboxes with every version and stops after the second one |
| Deprecation periods for commands and flags | Code and documentation for two spellings at once, in the months when the surface is still being decided; an alias for a renamed configuration key is cheap and already exists, so only that is kept (D2) |
| Support every skipped upgrade path | A matrix that grows with each release, for a period that is meant to be short |

## 5. What this asks of later work

- The changelog section of 0.2.0 and of every later version gets the heading of D3 when it has a break.
- The release workflow (ADR-0042) needs no change for this, since it publishes the changelog section as it is. The changelog step of `docs/runbooks/release.md` gets one line: when the section has upgrade notes, they are its first heading.
- The install check of the release after 0.2.0 includes the upgrade of D6.
- The conditions for 1.0 include the automated upgrade test of D6.

## 6. Open

- Whether `smith install` should refuse to install over a release older than the one before. It would need the installed version at the place where the plan is made.
- Whether `smithd` should copy the registry before it applies a migration, so that D8 has a way back that does not depend on the operator.
