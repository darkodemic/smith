# Runbook: image refresh (Claude Code, Codex, Herdr and herdr-core follow releases)

Date: 20 October 2026, herdr-core added on 22 November 2026 | Applies to ADR-0027 (D2 to D5, D2.1, D4.1), ADR-0038 D6 (herdr-core) and the ADR-0013 addendum of 20 October 2026

Once a day smithd checks the official sources for Claude Code, Codex, Herdr and herdr-core. When it finds a newer release that the policy allows, it downloads and checks it, builds a refreshed image and moves the image tag that new sandboxes get onto it. Existing sandboxes stay on their image until you move them with `smith upgrade`. Refresh is enabled by default.

## What happens in one refresh

1. For each component smithd computes the policy. The default values are in the `refresh` block of the lock (`runtime.image_lock`), and `image_refresh.components` in `/etc/smith/config.yaml` can narrow them.
2. Through smith-egress, under its own identity `00000000-0000-4000-8000-000000000002`, it queries the official sources. Smith itself checks that requests go only to: `downloads.claude.ai`, `api.github.com`, `github.com`, `release-assets.githubusercontent.com`, `objects.githubusercontent.com`, `herdr.dev`, `releases.herdr.dev` and `tuf-repo-cdn.sigstore.dev`.
3. A newer release is downloaded into `/var/lib/smith/images/cache/` and checked:
   - Claude Code: `manifest.json` must be signed with Anthropic's key `31DD DE24 DDFA B679 F42D 7BD2 BAA9 29FF 1A7E CACE`; the binary's sum comes from the signed manifest.
   - Codex: the tarball's sum is GitHub's digest; the executable must pass the sigstore check for the workflow `rust-release.yml` on that release's tag. The same goes for its companion `codex-code-mode-host` from the same release (the lock's `companions`), which Codex needs for its shell tool under a ChatGPT login; it lands next to `codex` under `/usr/local/bin`.
   - Herdr: the sum from `herdr.dev/latest.json` must match GitHub's digest of the same file; the release must keep the endpoint generation from the lock.
   - herdr-core: the release `releases.herdr.dev/core/latest.json` names must keep the protocol generation from the lock, and the release's own `manifest.json` on the same service must name the same archive and the same sum. There is no signature and no second source for this component (ADR-0038 D6), and the service lists no earlier releases: a newest release younger than the wait means the component waits. The release's age is the date of its own manifest. The image's `hc` is a link to `herdr-core`, so it follows.
4. In the daemon of the `smith-runtime` account it builds one layer over the last full image, without a build and without network: a container of the full image that is not started, a copy of the executables and a commit. The full image gets the tag `<image>-base` so that it stays.
5. A smoke test in a container without network checks the versions and all flags and commands that Smith's adapters use.
6. Only when the test passes does the image tag (`sandbox_defaults.image`, by default `smith-runtime:ubuntu-26.04-v1`) move to the new image. What was taken is written to `/var/lib/smith/images/resolved.lock.yaml`.
7. At the end of every successful refresh, the images built by earlier refreshes that no tag names anymore and no sandbox uses are removed. The previous one stays for one more round, for moving sandboxes back through `smith upgrade`.

If anything breaks, the old image stays and nothing changes. If one source does not respond, that component stays where it is and the others are refreshed (result `partial`). The same holds for herdr-core on a full image built before Smith's image carried it: the refresh reports it as `failed` with the way out (`smith install` builds the full image again), never adds it as a layer, and refreshes the others.

Rules that always hold:

- Never below the pin from the lock and never into another major version (Claude stays 2.x, Codex, Herdr and herdr-core 0.x).
- A component does not go backwards, unless you freeze it: then it returns to the pin from the lock.
- Prerelease and draft releases are not taken.

## Default policy

| Component | Follows | Waits |
| --- | --- | --- |
| Claude Code | Anthropic's `stable` channel (about a week behind `latest`, without releases with serious regressions) | 0 |
| Codex | the newest stable release | 48 h |
| Herdr | the newest from `latest.json`, while the endpoint generation is the same | 24 h |
| herdr-core | the release its `latest.json` names, while the protocol generation is the same | 24 h |
| mise, gh, base image | do not follow, stay on the pin | - |

## Commands

```sh
smith image status            # the image and the full build under it, versions, policy, last and next refresh
smith image refresh --check   # what a refresh would take; downloads and checks, builds nothing
smith image refresh           # refresh now, the same as the daily one does
smith list                    # " *" after the name: the sandbox runs on an older image
smith upgrade --all           # moves sandboxes to the current image (ADR-0024)
smith gc --apply              # also removes the previous refresh image, if nobody uses it anymore
smith doctor                  # "Image refresh" row: warn when the refresh fails
```

`smith image refresh` takes from a few seconds, when there is nothing new, to a couple of minutes. In that case it downloads a few hundred MB, and the layer itself builds in about 15 s.

## Configuration (`/etc/smith/config.yaml`)

```yaml
image_refresh:
  enabled: true            # false turns off the daily refresh; the manual one still works
  window: "02:00-05:00"    # local start time; a window across midnight is allowed too
  components:
    claude-code: {channel: latest}    # Anthropic's latest instead of stable
    codex-cli: {follow: none}         # freeze Codex on the pin from the lock
    herdr: {min_age: 72h}             # wait longer for a new release
```

The config can choose a channel, change `min_age` or freeze a component. It cannot force following of a component that the lock holds on a pin, nor turn off the signature check. smithd reads the config only at start, so after a change you need `sudo systemctl restart smithd`.

## When the refresh runs

Once a day, at a random moment within `window`. If the machine was asleep then, the refresh starts within a few minutes after waking, but no earlier than 10 minutes after smithd starts. After every daily run, successful or not, the next one is scheduled for the next day's window. A failure is not retried during the same day; that is what `smith image refresh` is for.

## When something does not work

| Symptom | Where to look |
| --- | --- |
| `doctor`: `Image refresh` is `warn` | `smith image status` (last error), `smith image refresh --check` (state per source) |
| a component is `failed` | `--check` says which source or which check; `journalctl -u smithd --since today \| grep "image refresh"` |
| `smith list` says the refresh has been failing since ... | same as above; the row appears only after two days of failure |
| the smoke test fails | the release changed a command or flag that Smith uses; freeze that component (`follow: none`) until Smith gets a change |
| egress audit | `sudo grep 00000000-0000-4000-8000-000000000002 /var/log/smith/egress-audit.jsonl \| tail` |

A full build (a new base image, new helpers) still goes through `smith install`. The refresh changes only the three components from ADR-0027.

## Moving the apt snapshot (T-0023)

The packages the Dockerfile installs through apt come from a snapshot of the Ubuntu archive that the lock names:

```yaml
image:
  apt_snapshot: "20261024T000000Z"   # snapshot.ubuntu.com/ubuntu/<id>
```

The snapshot is moved deliberately, like any other pin: change the id (form `YYYYMMDDTHHMMSSZ`, the state of the archive at that moment), then `smith install --only image` or `smith install` notice the changed inputs and do a full build (T-0003). The component refresh does not touch the apt layers. Only `ca-certificates` (with `openssl`) comes from the live archive, because the snapshot host speaks only https, and the bare image has no CA. `smith image status` says which snapshot the full build was installed from; an image built before this addendum reports "apt from the live archive (no snapshot)".
