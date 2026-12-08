# Completing the Codex adapter: task, work without prompts, auth profile, native check

Status: IN PROGRESS: steps 1 to 4 are implemented (27 October to 16 November 2026) and CDX01 to CDX09 pass; step 5, the check on the reference host (CDX10 to CDX12), is open | Date: 27 October 2026, shortened in November 2026 | Related: ADR-0005 (adapters, amendment of 16 November 2026), ADR-0010 (launch wrapper, Codex addendum of 27 October 2026), ADR-0032 (auth profiles and routes for Codex), ADR-0027 (companions of a component), ADR-0025 D11 and M14f (setup for Codex), `docs/observations/codex-spike.md`, ticket T-0007 (SET19)

This document keeps the order of the work, the spike questions (section 5, which `docs/observations/codex-spike.md` answers), the acceptance series CDX (section 7, which `internal/acceptance/matrix.yaml` names as its source), the operator's answers (section 8) and what is left. The decisions themselves are in ADR-0032 and in the addenda to ADR-0005 and ADR-0010; the per-step design and the day-by-day record of the original plan were removed. Section numbers are those of the original plan.

## 1. The gaps this plan closes

Checked in the code on 27 October 2026. The adapter existed (`internal/agent/codex`), with start, `codex resume <uuid>`, state in `/home/dev/.codex`, the pinned binary in the image and the agent setup of M14f. Missing were:

| # | Gap | State |
| --- | --- | --- |
| 1 | Codex does not get the task text | closed by step 1 (CDX01) |
| 2 | Codex in the sandbox asks about trust in the folder and about approvals, and shows the full-access warning | closed by step 2 (CDX02, ADR-0010 addendum) |
| 3 | No auth profile for Codex; the login is done by hand in the sandbox | closed by step 4 (CDX04 to CDX09, ADR-0032) |
| 4 | Reading the conversation ID from the rollout file name is not confirmed on a real conversation | confirmed by the spike (CDX03, ADR-0005 amendment) |
| 5 | SET19, the Codex part of the operator's real setup, has not passed on the reference host | open (CDX12, T-0007) |

## 2. Steps

```mermaid
flowchart TD
    k1["1. Task to Codex"] --> k2["2. Codex without prompts in the sandbox<br/>(ADR-0010 addendum)"]
    k2 --> k3["3. Spike on the pinned binary<br/>with a real login"]
    k3 --> adr["ADR-0032: auth profile for Codex"]
    adr --> k4["4. Auth profile: route per protocol (4a),<br/>Codex types and delivery (4b), LiteLLM route (4c)"]
    k4 --> k5["5. Check on the reference host,<br/>SET19, documentation"]
```

| Step | What it delivers | State |
| --- | --- | --- |
| 1 | `smith up --task` and `sandbox start --task` work for Codex: the prompt goes after `--`, a resume takes a prompt; the task helpers moved to `internal/agent/common` | done 27 October 2026 |
| 2 | Codex goes into the task without dialogs; the boundary is the sandbox, as with Claude. Four keys go as `-c` overrides at the start of the argv of every start and resume (`approval_policy`, `sandbox_mode`, `notice.hide_full_access_warning`, `check_for_update_on_startup`); trust goes through a seed `$CODEX_HOME/config.toml`, written only when the file does not exist | done 27 October 2026 |
| 3 | Measured facts for ADR-0032 (section 5) | done: offline on 27 October, S9 online on 13 November, S2 to S7 with the operator's login on 16 November 2026 |
| 4a | A route per protocol on the profile: migration 0027 (`routes.profile_id`, unique per protocol), `smith auth route add\|set\|remove`, the resolver picks the route by the agent's protocol | done 27 October 2026 |
| 4b | Codex launches with a managed credential: the key of an `openai-responses` route as `SMITH_OPENAI_KEY` with the provider in argv; the ChatGPT login `codex-subscription` as the file `$CODEX_HOME/auth.json`; the code-mode host in the image as a companion of `codex-cli` | route part done 13 November, login part done 16 November 2026 |
| 4c | Codex through a LiteLLM route (`openai-responses`); a resume must carry the model, so the adapter adds `-c model="<model>"` before `resume` | done 13 November 2026 |
| 5 | The check on the reference host and SET19 (section 7) | open |

## 5. Step 3: spike on the pinned binary with a real login

The results are in `docs/observations/codex-spike.md`, every item with the question, the method, the result and the meaning for the decision.

| # | Question | Decides |
| --- | --- | --- |
| S1 | Whether the argv from step 2 starts the TUI straight into the task, without the trust dialog, the mode choice and the warning; whether `-c 'projects."/workspace".trust_level="trusted"'` parses, or a seed `config.toml` is needed | step 2, the shape of the seed |
| S2 | When the rollout file appears: at session start or after the first reply; whether `CollectSandboxRef` succeeds on the first try when a task exists; whether `codex resume <uuid from the file name>` continues exactly that conversation | ADR-0005 amendment |
| S3 | Which hosts Codex calls for the ChatGPT login, for the API key and for the token refresh; whether model requests go through `HTTPS_PROXY` like MCP; whether the hosts from the allowlist template cover everything | allowlist, smithd's egress identity for probes |
| S4 | The shape of `auth.json` for the ChatGPT login and for the API key; whether Codex takes `OPENAI_API_KEY` from the environment without `auth.json`; whether `cli_auth_credentials_store = "file"` should be fixed so that the keyring is not attempted in the container | the delivery method in step 4 |
| S5 | Refresh: access token lifetime, whether a refresh rotates the refresh token and kills the previous one, whether Codex writes `auth.json` atomically | Q2: who refreshes |
| S6 | Login on the client: `codex login` with `CODEX_HOME` on a temporary 0700 directory, the content of `auth.json`; whether `--device-auth` works; what `codex login status` prints | ADR-0032 D2 |
| S7 | File permissions in the sandbox: `$CODEX_HOME` 0700, `auth.json` 0600 with the `umask` problem of rootless docker (finding #91); what `/logout` in the sandbox does with the file | delivery, runbook |
| S8 | `--` before the prompt and `codex resume ID PROMPT` on 0.153.4 | step 1 |
| S9 | Codex through LiteLLM: `-c model_provider="smith"`, `-c model_providers.smith.base_url="https://<litellm>/v1"`, `env_key`, `wire_api="responses"`; one turn with a tool call over the LiteLLM bridge to a Bedrock Claude model; which model names work | step 4c, Q4 |

What the spike decided: `-c` without the seed does not skip the trust dialog and a quoted key in `-c` does not work, so trust goes through the seed (S1); the rollout appears at start and the UUID from its name is the one Codex prints for resume (S2); Codex reads a login only from `auth.json`, the environment alone is not a login (S4); Codex refreshes on a 401 or five minutes before the access token's expiry, rotates all three tokens, and a refresh token stays valid after its use, so copies refresh independently, while `codex logout` revokes the refresh token and kills every copy (S5). From S5 follows the proposal of ADR-0032 D4: the sandbox refreshes on its own, smithd keeps and delivers the original triple and revokes it on `auth remove`.

## 7. Step 5: the acceptance series, the check on the reference host, SET19

The opt-in native test of the original plan cannot run in the integration harness, whose sandboxes have no egress (the development Docker daemon keeps containers off the host loopback), so a real account would reach nothing. What it was meant to prove is split: the offline part is the integration test M14g (`tests/integration/m14g_codex_login_test.go`), and the online part is the check on the reference host with the real daemon.

The acceptance series `CDX` (`internal/acceptance/matrix.yaml`, scope v1), twelve checks with their evidence in `docs/observations/acceptance-results.yaml`:

| ID | Check | Evidence |
| --- | --- | --- |
| CDX01 | the task reaches Codex as the first prompt (`-- PROMPT`), a resume takes a prompt | M14f, spike S8 |
| CDX02 | Codex starts in the sandbox without a trust dialog, a mode choice or a warning (ADR-0010 addendum) | spike S1 |
| CDX03 | the rollout file appears at start and its UUID is the one `codex resume` continues | spike S2 (27 October, 13 and 16 November 2026) |
| CDX04 | an `openai-responses` route launches Codex with the key only as `SMITH_OPENAI_KEY` and the provider in argv | M14f |
| CDX05 | a turn with a tool call and a resume through a LiteLLM route to a Bedrock Claude model; the resume carries the model | spike S9 online |
| CDX06 | a `codex-subscription` profile's file lands in the sandbox, private, with nothing in the environment | M14g, `TestCodexLoginLaunchWritesTheAuthFile` |
| CDX07 | Codex refreshes the login in the sandbox on its own; copies refresh independently | spike S5 |
| CDX08 | `auth remove` and `auth import` revoke the login at its issuer | `TestCodexLoginIsStoredAsItIsAndNamesItsAccount` |
| CDX09 | the code-mode host is in the image and the shell tool works under a ChatGPT login | M14g; the run in the image built from the lock, 16 November 2026 |
| CDX10 | the reference host: a Codex sandbox with the operator's ChatGPT login runs a task with a tool call through smithd and smith-egress, and resumes | pending |
| CDX11 | the reference host: a Codex sandbox through a LiteLLM route does the same | pending |
| CDX12 | the reference host: the operator's real setup reaches Codex (SET19: the `AGENTS.md` link, the `-c` MCP translations) | pending |

How to continue:

- The check on the reference host runs after an install with a full image rebuild, which brings the code-mode host; CDX10 to CDX12 are to be recorded in `docs/observations/codex-host-check.md`, which does not exist yet.
- It needs the four login hosts on the egress allowlist (or `--egress public`), the operator's `codex-subscription` profile (`smith auth add ALIAS --type codex-subscription`, or `--from-host`) and an `openai-responses` route on the LiteLLM profile (`smith auth route add ALIAS openai-responses --base-url https://<litellm>/v1 --model primary=<model>`).
- T-0007 SET19 with the operator's real setup goes in the same session (CDX12); T-0007 is updated after the check.
- Which of ADR-0032 D2 to D6 the operator has adopted is in that ADR's status line.

## 8. Questions for the operator

| # | Question | Answer (27 October 2026) |
| --- | --- | --- |
| Q1 | Both credential forms (ChatGPT login and OpenAI API key), or at first only the API key? | Both forms. |
| Q2 | Who refreshes the ChatGPT token: Codex in the sandbox (option A) or smithd (option B)? | Spike first; ideally outside the sandbox, inside only if it has to be. Measured in S5; the proposal is option A (ADR-0032 D4). |
| Q3 | `approval_policy = never` and `sandbox_mode = danger-full-access` in every sandbox, like `bypassPermissions` for Claude? | Yes: the agent in the sandbox may do anything, that is what the sandbox is for. |
| Q4 | The gateway route for Codex (LiteLLM through `openai-responses`) in step 4 or a separate ADR later? | A standard use case, goes in right away, at the end of step 4 (4c). |

The same key for both harnesses: the operator considered two profiles for one LiteLLM key and chose **one profile = one key, with a route per protocol** (`anthropic-messages` serves Claude Code, `openai-responses` serves Codex). Two profiles were rejected: `auth list` would show two things that are one, `disable` of one leaves the other alive, and rotating twice gets forgotten. The decision is ADR-0032 D1.
