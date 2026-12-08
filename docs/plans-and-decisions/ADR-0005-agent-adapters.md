# ADR-0005: Claude Code and Codex adapters together in P3

Status: ADOPTED and implemented | Date: 5 September 2026 | Last amended: 22 November 2026 (the Codex conversation ID is collected after the first turn, see Amendments) | Applies to handover chapters 10, 13, 27.3

## Context

Handover v2.0 proposed Codex as the first real adapter and Claude Code as the second, with a note that this was not the operator's decision. The operator uses both tools and wants the MVP to cover both vendors right away.

## Decision

The fake adapter stays the basis of the P1 lifecycle tests. In P3 the Claude Code and Codex adapters are implemented together, through the same AgentAdapter contract (`probe`, `start`, `resume`, `requestStop`, `locatePersistentState`, `describeAuth`, `collectSessionRef`). Both binaries go into the usable MVP image pinned, with a checksum, from the official vendor distributions.

## Known facts per adapter

Verified on the host on 5 September 2026: Claude Code 2.1.261, Codex CLI 0.124.0. The versions for the image are pinned separately in the lock file.

- **Claude Code.** `--session-id <uuid>` at start and `--resume <uuid>` on continue; Smith chooses the native ID at create. Transcripts under `~/.claude/projects/<escaped-cwd>/`, stable because cwd is always `/workspace`. OAuth credentials in `~/.claude/.credentials.json`; excluded from the portable export. Probe test: the behavior of `--session-id` for an existing ID and `--resume` for a nonexistent ID.
- **Codex.** `codex resume <session-id>` takes a UUID or a thread name; `codex exec --json` emits JSONL events, which is a candidate for reliably reading the ID without parsing private files; `--ephemeral` must not be used because it does not write state. State under `CODEX_HOME` (`sessions/<year>/<month>/<day>/rollout-<time>-<uuid>.jsonl`, `session_index.jsonl`, `auth.json`). How to get the ID of a new conversation is chosen in the P3 spike among the Herdr `agent_session` integration, structured JSON output and another documented mechanism; never `--last`. The format of the rollout files is opaque and is not parsed as the primary mechanism.

## Consequences

- The P3 and P4 plans were changed: there is no longer a "second adapter later".
- Real-provider tests stay opt-in because of auth and cost; the fake adapter still proves the lifecycle.
- The demo uses `--agent claude` or `--agent codex` on equal terms.

## Amendments

- 16 November 2026 (plan `2026-10-27-codex-completion.md`, spike `docs/observations/codex-spike.md`): the way of reading the ID of a new Codex conversation is confirmed. The rollout file `$CODEX_HOME/sessions/<y>/<m>/<d>/rollout-<time>-<uuid>.jsonl` appears within a second of the start, before any reply, and the UUID in its name is the ID Codex itself prints for `codex resume` and the one `codex resume <uuid>` continues (measured on 0.153.4 offline on 27 October 2026, and with real turns on 0.164.0 through a LiteLLM route on 13 November and with a ChatGPT login on 16 November 2026). `CollectSandboxRef` reads the newest rollout created at or after the launch time, which is the primary mechanism; the file's content stays unparsed. The task text reaches Codex as `-- PROMPT` on a start and as the `[PROMPT]` argument of `resume` (step 1 of the plan). Codex 0.164.0 resumes with its configured default model rather than the one the rollout records, so a managed resume carries `-c model="<model>"`.
- 22 November 2026 (ticket T-0034, `docs/observations/herdr-core-host-check.md` section 4): Codex 0.171.0 writes the rollout file at the conversation's first turn, no longer at the start; the time in its name is still the start of the Codex process, in the sandbox's local time. A start therefore no longer needs the ID: when no rollout belongs to the launch, the agent is `RUNNING` with an empty conversation ID and the launch time stays on record (`conversation_pending_since` in the agent binding's launch config, read from the sandbox's clock with its zone). The ID is collected with that time at the agent's stop, at a sandbox stop, at a reconcile and before the next launch; an explicit `smith inspect` shows it without writing it. `CollectSandboxRef` reads the earliest rollout that is not older than the launch, where it read the newest one within two minutes before it. An agent that ended without a conversation has none: the launch is given up, and the next start opens a new conversation.
