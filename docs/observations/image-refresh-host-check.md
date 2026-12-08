# Image refresh check on the reference host (ADR-0027)

Date: 20 October 2026 | Applies to ADR-0027 and the runbook `docs/runbooks/image-refresh.md`

The check that was run before the image refresh was merged into `main`: real sources through the real smith-egress, a real build on the runtime daemon, a new and an old sandbox, gc and one night with the daily refresh. The steps say what to run and what to expect; the result of each step is in the "Record" at the end.

Starting state on the reference host (20 October 2026): the image `smith-runtime:ubuntu-26.04-v1` has Claude Code 2.1.296, Codex 0.153.4 and Herdr 0.9.5. Newest in the sources: Claude `stable` 2.1.304, Codex 0.163.0, Herdr 0.9.5.

```mermaid
flowchart LR
    I["1. install"] --> S["2. status and doctor"]
    S --> C["3. --check through smith-egress"]
    C --> O["4. old sandbox"]
    O --> R["5. refresh"]
    R --> N["6. new sandbox"]
    N --> U["7. upgrade of the old one, gc"]
    U --> D["8. night with the daily refresh"]
    D --> X["9. cleanup"]
```

## 1. Install (operator, `sudo`)

```sh
git status --short          # empty
mise exec -- task build
./bin/smith version         # v0.1.0-...-g<branch hash>
./bin/smith install
```

In the plan, check that the `binaries` step copies from the `bin/` of the checkout and that `directories` writes the lock to `/etc/smith/images/versions.lock.yaml` (the lock now has `refresh` blocks). `config.yaml` exists and stays untouched, so the default `image_refresh.enabled: true` applies. The image is not built because the tag exists; that is exactly the image the refresh should refresh.

## 2. Status and doctor

```sh
smith version
smith image status
smith doctor | grep -i "image refresh"
```

Expected: `daily refresh` is `on, window 02:00-05:00, next <tomorrow between 02 and 05>`; `last refresh` is `never`; components have pin = full build = image; doctor `PASS` with "no refresh yet".

## 3. `--check` through the real smith-egress

```sh
smith image refresh --check
sudo grep '00000000-0000-4000-8000-000000000002' /var/log/smith/egress-audit.jsonl | tail -8
```

Expected: `claude-code 2.1.296 -> 2.1.304`, `codex-cli 0.153.4 -> 0.163.0`, both `newer`; `herdr` `current`; "2 to refresh, verified and kept in smithd's cache; nothing was built". The audit has requests to `downloads.claude.ai`, `api.github.com`, `github.com`, `release-assets.githubusercontent.com` and `tuf-repo-cdn.sigstore.dev`, all `allow`, `public`.

## 4. Old sandbox (before the refresh)

```sh
smith create refresh-stari --project smith-test --agent claude --start
```

## 5. Refresh

```sh
smith image refresh
smith image status
smith list --all
```

Expected: "smith-runtime:ubuntu-26.04-v1 is now <id>"; status shows the image "refreshed ... on the full build <id>", image column 2.1.304 and 0.163.0; in the list `refresh-stari *` and a row with `smith upgrade --all`.

## 6. New sandbox on the refreshed image

```sh
smith create refresh-novi --project smith-test --agent claude --start
smith ssh refresh-novi -- 'claude --version; codex --version; herdr --version'
smith attach refresh-novi
```

Expected: 2.1.304, `codex-cli 0.163.0`, `herdr 0.9.5`; attach natively, Claude works.

## 7. Upgrade of the old one and gc

```sh
smith upgrade refresh-stari --apply
smith list --all
smith gc
```

Expected: the upgrade passes (same conversation), the mark disappears; `gc` has no refresh images to remove (there is only one, and it has a tag).

## 8. Night with the daily refresh

The next day:

```sh
smith image status
journalctl -u smithd --since yesterday --no-pager | grep -i "image refresh"
```

Expected: `last refresh` is `daily` within the window (or after waking), result `unchanged`, or `built` if something new came out; `next` is the following night.

## 9. Cleanup

```sh
smith stop refresh-stari
smith stop refresh-novi
smith destroy refresh-stari --purge --yes
smith destroy refresh-novi --purge --yes
```

## Record

| Step | Outcome | Note |
| --- | --- | --- |
| 1 install | pass | binaries from the `bin/` of the checkout, lock with `refresh` blocks written, `config.yaml` untouched, image skipped (tag exists); doctor 28 pass, 2 warn, 0 fail |
| 2 status and doctor | pass | `daily refresh: on, window 02:00-05:00, next 2026-10-21 04:21`, `last refresh: never`; doctor `PASS Image refresh  no refresh yet; the first daily one runs at 2026-10-21 04:21`. `min_age` was printed as `48h0m0s`, fixed to `48h` |
| 3 `--check` and audit | pass | 7 s through the real smith-egress: `claude-code 2.1.296 -> 2.1.304`, `codex-cli 0.153.4 -> 0.163.0` (`newer`, checked and in the cache), `herdr` `current`. Egress audit under `00000000-0000-4000-8000-000000000002` (operator): `downloads.claude.ai` (289 MB), `api.github.com`, `github.com`, `release-assets.githubusercontent.com` (113 MB), `tuf-repo-cdn.sigstore.dev`, `herdr.dev`, all `allow`, no other host |
| 5 refresh | pass | 18 s: `smith-runtime:ubuntu-26.04-v1 is now <id>`; status "refreshed ... on the full build <id>", last `manual: built`; `smith list --all` marks `refresh-stari *` with a row below the table. "1 sandboxes run" and "moves them" for a single sandbox fixed |
| 6 new sandbox | pass | `refresh-novi`: `2.1.304 (Claude Code)`, `codex-cli 0.163.0`, `herdr 0.9.5`, executables `755 root`; Claude Code v2.1.304 answers a message in the pane |
| 7 upgrade and gc | pass for the refresh, two findings in the upgrade | the first upgrade of `refresh-stari` fails because the agent had not received a single message (finding #93, awaits a decision), the rollback leaves the agent `FAILED`; after `agent resume --new-conversation` and one message, the upgrade moves the sandbox to the refreshed image (the mark disappears), but the smoke check falsely reports a lost conversation (finding #94, fixed). `smith gc`: nothing to remove (one refresh image, it has a tag) |
| 7a #93 after the fix | pass | a build with the fix (migration 19, commit instead of build): `t93` without a message passes stop and resume and `smith upgrade` to the `-base` image; after one message, stop and resume continue the same conversation; `t93` removed |
| 8 night | pass | 21 October 2026: `image refresh starting trigger=daily` four minutes after the scheduled time (smithd's first check after it), `image refresh finished built=false` two seconds later; status `last refresh: ... daily: unchanged`, `next` on the following night; doctor `PASS` |
| 9 cleanup | pass | `refresh-novi` and `refresh-stari` stopped and removed on 20 October; `t93` removed after the #93 check |
