# ADR-0011: Shape of the auth domain and the SecretStore backend for v1

Status: ADOPTED (operator, 6 September 2026) and implemented; profile types added by ADR-0015 (`git-forge`), ADR-0026 (claude.ai login) and ADR-0032 (route per protocol, `codex-subscription`) | Date: 6 September 2026 | Applies to `docs/specs/pre-v1-auth/HANDOVER.md` chapters 5, 6 and 8, `docs/specs/post-mvp-byo-ai/SPEC.md` chapters 5 and 6

## Context

Pre-v1 auth introduces `AuthProfile` with the types `claude-subscription` and `anthropic-gateway`, where the gateway profile carries both the credential and the route (base URL, protocol, model map). Post-MVP BYO requires the route to be a separate `AIProfile` with one canonical record and `anthropic-gateway` to become its projection, with a warning not to end up with two copies of the URL and the secret. If the auth domain starts with a merged record, BY1 requires a migration and a backward-compatible projection.

For secrets the handover requires a backend available to `smithd` under `smith-runtime`, independent of the desktop keyring, with secure import, resolve for an approved launch, atomic replacement and removal; a 0700 file backend is minimally acceptable and is explicitly not encryption at rest.

## Decision

1. From the start the auth domain separates three things: `AuthProfile` (identity and access kind, `SecretRef`, secret generation, enabled, identity status), `Route` (protocol, approved base URL, transport, model definitions and roles, trust domain) and the grant as a whole tuple (agent + profile + route + models). The `anthropic-gateway` type from the specification is represented in code as an `AuthProfile` of type `api-key` bound to a `Route` with protocol `anthropic-messages`; the CLI and YAML keep the name `anthropic-gateway` as a projection. `claude-subscription` is an `AuthProfile` without a route. With this, BYO adds the protocols `openai-chat` and `openai-responses` as new values, without a migration.
2. `SecretStore` is an interface (`Import`, `Resolve` for an authorized launch, `Replace`, `Remove`, `Health`) with two backends: memory for tests and a file backend for v1. File backend: a 0700 directory in the state dir, owner `smith-runtime`, files 0600, `umask 077`, atomic write and rename, no symlink following, limited size, excluded from export and backup. That is access control, not encryption; `smith setup` shows it as a choice. An encrypted backend is not a requirement for v1; if one is needed, the natural candidate on a systemd host is `systemd-creds` bound to TPM2, not SOPS/age with the key under the same account.
3. Secret bytes do not enter SQLite, the operation journal, control responses, logs, Docker labels or the serialized launch plan. Import goes through a separate control method marked as sensitive (the parameters are not logged and not journaled), not through `Service.run`.

## Consequences

- Tables in M8a: `auth_profiles`, `routes`, `route_models`, `projects`, `project_grants`, `session_auth_bindings`, `agent_executions`; all additive.
- Preparation P4 (sensitive control methods) and P5 (reserved names) from the review go into M7.5.
- Export/import in M9 excludes from the start the SecretStore and the vendor auth paths from `DescribeAuth`.

## Addendum, 23 November 2026 (profile types and names today)

The shape from point 1 holds; later decisions added to it. A gateway profile is one `api-key` profile with one route per protocol, `anthropic-messages` and `openai-responses`, shown as `anthropic-gateway`, `openai-gateway` or `gateway` (ADR-0032 D1). `claude-subscription` has the credential forms `login` and `setup-token` (ADR-0026). `codex-subscription` (ADR-0032) and `git-forge` (ADR-0015, Decision 2) are further profile types. The table `session_auth_bindings` is `sandbox_auth_bindings` (ADR-0015, Decision 0), and `smith setup` in point 2 is today's `smith install` (ADR-0025 D9).
