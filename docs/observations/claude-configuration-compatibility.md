# Claude configuration compatibility: Claude Code 2.1.261 (ACP C0 spike)

Date: 6 September 2026 | Image: `smith-runtime-interactive:m5test` (Claude Code 2.1.261, native binary, `/usr/local/bin/claude`, base digest `ubuntu:26.04@sha256:2260313b...`) | Scripts: `tests/spikes/10-claude-config-discovery/run.sh` (spike.sh) and `SPIKE_SCRIPT=spike2.sh` | The fake gateway records which marker strings the request body contains; fake tokens, synthetic instructions, no private host data. Complements `pre-v1-auth-compatibility.md` (spike 9).

## 1. What was measured

`CLAUDE_CONFIG_DIR=/home/dev/.smith/claude` with a synthetic `CLAUDE.md` (which imports `@deps/extra.md`), `rules/style.md`, `rules/smith/environment.md` and `settings.json`; repo `/workspace/proj` with `CLAUDE.md`, `CLAUDE.local.md` and `.claude/rules/proj.md`. Every `claude -p` call goes to the fake gateway, which reports which markers are in the request.

## 2. Capability matrix

| Capability | Status | Evidence (spike step) |
| --- | --- | --- |
| `CLAUDE_CONFIG_DIR` as a complete config root (instructions, rules, settings, projects, sessions, backups) | verified | S1: user `CLAUDE.md`, `@` dependency, `rules/**` and `rules/smith/` loaded; `projects/-workspace-proj/<uuid>.jsonl`, `sessions/`, `backups/`, `.claude.json` are created under the root (spike 9) |
| Default instruction sources | verified | S1: user `CLAUDE.md` + `@deps/extra.md`, user rules, project `CLAUDE.md`, `CLAUDE.local.md`, `.claude/rules/*.md` all in the request |
| `--setting-sources ""` | verified, but **excludes all instructions and rules** (user and project) | S2: no marker in the request; S6b: `model` from the user `settings.json` was still applied, so the empty list is not a clean "no sources" and the semantics stay partly unclear |
| `--setting-sources user` | verified | S3: only user `CLAUDE.md`, dependency, user rules and `rules/smith`; nothing from the repo |
| `--setting-sources project` | verified | S4: only project `CLAUDE.md` and `.claude/rules`; no user instructions and no `CLAUDE.local.md` |
| `--setting-sources user,project,local` | verified | S12 (spike2): user instructions loaded together with repo sources; this is the ACP launch form |
| `--settings <file>` for `model`/`effortLevel` | verified for `model` | S5: `{"model":"opus","effortLevel":"low"}` gives `claude-opus-5` in the request; `effortLevel` is not visible in the request body (the effect cannot be checked through the gateway) |
| User `settings.json` `model` | verified | S6: `{"model":"opus"}` gives opus |
| `--settings` snapshot above project/local settings | verified per key | S9: snapshot `env.ANTHROPIC_BASE_URL` wins over the project `env.ANTHROPIC_BASE_URL`; the project `env.ANTHROPIC_AUTH_TOKEN` still wins over the process env (token not pinned) |
| Snapshot `apiKeyHelper: ""` neutralizes the project helper | verified | S10: no `x-api-key`, only Bearer from the env; S11 without a pinned helper: the helper runs and adds `x-api-key` |
| Retention (`cleanupPeriodDays`, default 30) | not deleted in probe | S7: a 60-day-old transcript (`touch -d`) survives a new run and can be continued with `--resume`; the cleanup criterion was not characterized (maybe mtime is not the key, or cleanup runs on another schedule), so retention stays a release risk until it is tested with real dates |
| Resume after recreating the root from the same bytes | verified | S8: `cp -a` of the root, delete and restore, `--resume <uuid>` continues the conversation (the request body contains the history) |
| Native resume with `--session-id`/`--resume` | verified | spike 9 S6/S6b and here S7a/S7c |
| Auto-memory on/off | not-tested | no documented key checked by this spike; `projects/<cwd>/memory/` is created on the first run (spike 9 listing) |
| Managed settings (`/etc/claude-code/managed-settings.json`) | not-tested | the image does not have them; not measured |
| `instruction_excludes` | not-tested | not measured on this version |

## 3. Consequences for the design (C1-C3)

- Managed launch **must not** use `--setting-sources ""` as the default form: it loses repo and user instructions (S2), which violates ACP R13 and chapter 11 (the base profile keeps the native repo/local sources). The AP2 form changes to `--setting-sources user[,project][,local]` according to the profile's `repository.settings_sources` (user is always included), with a snapshot that pins `apiKeyHelper: ""`, `awsAuthRefresh: ""`, `awsCredentialExport: ""` and `env.ANTHROPIC_BASE_URL` (gateway URL or the official endpoint for subscription) above the project files (S9, S10). The preflight that rejects project/user files with auth keys stays (spike 9 S2/S5), because token variables cannot be pinned without writing the secret into a file (S9: the project `ANTHROPIC_AUTH_TOKEN` wins over env). A live change of the file after start (C16/ACP-T025) stays not-tested.
- The snapshot is the only carrier of `user_settings`/`launch_overrides` (`model`, `effortLevel`, `outputStyle`) and of memory/exclusion options; the user scope (`$CLAUDE_CONFIG_DIR/settings.json`) carries the projected host preferences from the profile.
- Instructions and rules from the profile are materialized as `CLAUDE.md`, `rules/**` and explicit `@` dependency files in `$CLAUDE_CONFIG_DIR`; `rules/smith/environment.md` is a reserved namespace and Claude loads it as a user rule (S1).
- Retention is not confirmed as safe; until a real test with dates, the release note lists `cleanupPeriodDays` as a risk and does not set sentinel values.
