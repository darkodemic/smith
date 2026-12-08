# Spike for ADR-0026 (Claude subscription with a full profile)

Record of the results of spike S1 to S8 from ADR-0026 section 3. Newer entries are at the top. Each entry says what was checked, how, and what it means for the decision.

## 2026-10-22 Check of the credential shape without a network, the revoke endpoint

Both checks were done without a login and without a single request to Anthropic, with Claude Code 2.1.308 from the reference host (the image pins 2.1.296 as the lower bound, and the refresh follows the stable channel, ADR-0027). The pinned version 2.1.296 was not on the host.

### Credential shape without a network (for the refresh smoke test)

- **How:** a temporary `CLAUDE_CONFIG_DIR` (0700) in the session scratchpad with a made-up `.credentials.json` (`claudeAiOauth` with a fake `accessToken`, `expiresAt` two hours ahead, `scopes`, `subscriptionType: team`, `rateLimitTier`, without `refreshToken`) and a `.claude.json` with a made-up `oauthAccount`. Running `claude auth status` under `unshare -rn` (no network), with `env -i` and `HOME` in the scratchpad, so that nothing reads the operator's `~/.claude`.
- **Result:** `loggedIn: true`, `authMethod: claude.ai`, `subscriptionType: team`, and `email`, `orgId` and `orgName` from the made-up `oauthAccount`; in 0.12 s, exit 0, the credential file stays byte-identical. `--text` gives "Login method: Claude Team account".
- **Negative cases:** without `.credentials.json` and with the `claudeAiOauth` key renamed it gives `loggedIn: false`, `authMethod: none`; without `oauthAccount` it gives `loggedIn: true`, but `email`, `orgId` and `orgName` are `null`.
- **Meaning:** the smoke test of the nightly refresh can check, without a real secret and without a network, that a new Claude Code still reads the shape smithd delivers (ADR-0026 D4 and D9, amendment of 22 October).

### Endpoint for revoking the chain

- **How:** a string search in the Claude Code 2.1.308 binary (`revokeOAuthToken` and the surrounding code of the OAuth module).
- **Result:** `claude auth logout` with a full credential sends `POST ${TOKEN_URL}/revoke`, where `TOKEN_URL` is `https://platform.claude.com/v1/oauth/token`, with the JSON body `{"token": <refresh token>, "token_type_hint": "refresh_token", "client_id": <client_id>}`, `Content-Type: application/json` and a 5 s timeout. A failed revoke does not stop the local logout ("OAuth token revoke failed ...; continuing with local logout.").
- **Not checked:** the server's response and whether revoking the refresh token immediately revokes the access token too. Spike S7 showed that a logout with a full credential kills both; this is checked again on a real chain in the `smith auth remove` test.
- **Meaning:** smithd revokes the chain itself, with the same call (ADR-0026 D3, amendment of 22 October); the refresh token does not go into the sandbox.

### The rest of the protocol from 2.1.308 (for step 1 of the plan)

Read from the same binary, so that smithd does the same as Claude Code:

- **Refresh:** `POST https://platform.claude.com/v1/oauth/token` with the JSON body `grant_type: refresh_token`, `refresh_token`, `client_id` and `scope` (space-separated scopes), `Content-Type: application/json`, 30 s timeout. `client_id` is `9d1c250a-e61b-44d9-88ed-5944d1962f5e`. From the response Claude Code computes `expiresAt` as now plus `expires_in` seconds, and `refreshTokenExpiresAt` as now plus `refresh_token_expires_in`; both in milliseconds.
- **Profile:** `GET https://api.anthropic.com/api/oauth/profile` with `Authorization: Bearer <access token>`, `Content-Type: application/json` and `Cache-Control: no-cache`, without an `anthropic-beta` header.
- **Where `.claude.json` is:** in `$CLAUDE_CONFIG_DIR` when it is set, otherwise in the home directory (`~/.claude.json`), while `.credentials.json` is in `$CLAUDE_CONFIG_DIR` or `~/.claude`. `--from-host` therefore reads the account from `~/.claude.json` for the default directory.
- **Locks:** the same directories as in S8 (`<config>/.oauth_refresh.lock` and `<config>.lock`). New compared with 2.1.296: next to the lock Claude Code writes an owner record `<config>/.oauth_refresh.lock.owner` (pid, process start, lock creation time) and takes over the lock only when it proves that the owner from the record no longer exists. It does not take over a lock without an owner record that way, so the usual proper-lockfile rule by modification time applies. Smith therefore holds the locks briefly and refreshes their modification time while it holds them.
- **`claude auth login`:** options `--claudeai` (default), `--console`, `--email <email>` and `--sso`.

## 2026-10-11 S1 and S2 in a container, the OTel path through the proxy

### Setup

- **Sandbox:** `spike-login` (project `smith-test`, agent `claude`, image with Claude Code 2.1.296), made only for this test.
- **Login:** a new spike login on the host, the same account, a new chain. `refreshTokenExpiresAt` is about 28 days after the login. At the end the chain was revoked with `claude auth logout`, all generations return 401, and the files were deleted.
- **"smithd":** a script on the host refreshes the token and delivers it through `smith ssh spike-login --`, with the content on stdin. In the container a small script receives it and, as `dev`, with `umask 077`, writes a temporary file into the same directory and does a rename. This stands in for `backend.Executor`: the same user, the same volume.
- **Claude in the container:** `CLAUDE_CONFIG_DIR=/home/dev/.smith/spike-claude`, one `claude -p --input-format stream-json` process through `smith ssh`.

### Results

- **Delivery:** the file is `dev:dev` 0600 in the home volume (ext4); one delivery through `smith ssh`, including the SSH connection, takes about 0.18 s.
- **S1:** `claude auth status` in the container gives `loggedIn: true`, `authMethod: claude.ai`, `apiProvider: firstParty` and `subscriptionType: team`; the calls go through the sandbox's egress proxy.
- **S2:** the same as on the host.
  - Rotation followed right away by delivery: the next turn works.
  - Without delivery: two `api_retry` with 401, then "Failed to authenticate: OAuth token revoked. Please log in again or contact your administrator."
  - After delivery the next turn in the same process works.
- **The OTel path through the proxy (on the host):** `HTTP_PROXY` was set to a local proxy that only records requests, without `HTTPS_PROXY`.
  - Claude Code also sends HTTPS traffic through `HTTP_PROXY` (`CONNECT api.anthropic.com:443`).
  - The OTel exporter for the endpoint `http://otel.smith.internal:4318` opens `CONNECT otel.smith.internal:4318` through the same proxy. So the exporter respects the proxy and tunnels even an `http://` endpoint.
  - The API calls deliberately did not go through, because this proxy does not tunnel.
  - Claude Code also sends its own telemetry to `http-intake.logs.us5.datadoghq.com`.

### Noticed along the way

- `smith ssh NAME -- ARG...` joins the arguments into one string for the remote shell, like `ssh`. So `sh -c '...'` given as several arguments runs only the first word under `sh -c`; the command must be given as one argument.
- `/home/dev/.smith` and `/home/dev/.smith/claude` in the sandbox have the permissions `drwxrwxrwx`.

### Meaning for the decision

- **D4:** delivery as `dev` through stdin and a rename in the same directory works in a real container, and Claude Code picks up the new token without a restart.
- **D6:** the path to smithd is `CONNECT` through `smith-egress` to a name under `smith.internal`, the same as the MCP gateway on the `feat/agent-setup` branch (`http://mcp.smith.internal/...`). `smith-egress` needs to redirect such a CONNECT to a receiver in smithd, and the name must not be in `NO_PROXY`.

## 2026-10-11 S1 to S8 on the reference host, Claude Code 2.1.296

### Setup

- **Account:** a Team account of the operator (`subscriptionType: team`).
- **Login:** the operator ran `claude auth login --claudeai --email <address>` with `CLAUDE_CONFIG_DIR` set to an empty 0700 directory in the session scratchpad (tmpfs). That created a separate token chain only for the spike. The operator's `~/.claude` was not changed; only `refreshTokenExpiresAt` was read from it.
- **Tools:** scripts in the session scratchpad, not in the repository. Secrets were not printed; only a shortened sha256 and the shape of the response were recorded. Request User-Agent `smith-spike/0 (ADR-0026)`. For Claude calls `claude-haiku-5-5`.
- **End:** the chain was revoked with `claude auth logout` over the full credential; all nine saved generations return 401 after that, and the files were deleted.

### Login (before S1)

- `.credentials.json` has only `claudeAiOauth`: `accessToken`, `refreshToken`, `expiresAt`, `refreshTokenExpiresAt`, `scopes`, `subscriptionType`, `rateLimitTier`.
- Scopes: `user:file_upload`, `user:inference`, `user:mcp_servers`, `user:plugins`, `user:profile`, `user:sessions:claude_code`. A setup-token has only `user:inference`.
- `.claude.json` gets `oauthAccount` with `accountUuid`, `organizationUuid`, `emailAddress`, `organizationName`, `organizationType` (`claude_team`), `organizationRole`, `seatTier`, `billingType`, `organizationRateLimitTier`, `userRateLimitTier`, `hasExtraUsageEnabled` and a few more fields, plus `modelAccessCache`, `orgModelDefaultCache` and `additionalModelOptionsCache`.

### S3, token endpoint

- **How:** `POST https://platform.claude.com/v1/oauth/token` with `grant_type=refresh_token` and Claude Code's `client_id`, six times in a row through the spike.
- **Response:** `access_token`, `token_type: Bearer`, `expires_in: 28800` (8 h), `refresh_token`, `refresh_token_expires_in`, `scope`, `token_uuid`, `account` (`uuid`, `email_address`) and `organization` (`uuid`, `name`).
- **The refresh token rotates on every refresh.**
- **The previous access token is revoked immediately.** After a refresh the old token returns 401 `authentication_error` on `/api/oauth/profile` and on `/v1/models`, "OAuth access token has been revoked."
- **The login has a fixed end.** `refresh_token_expires_in` counts down to the same moment after every rotation (for this login about 27.4 days after the login); a refresh does not move it. The operator's host login also has a fixed date.
- **Reusing a spent refresh token does not kill the chain** (checked in S8 C and D): whoever uses it gets an error, and newer generations keep working.

### S4, usage and profile endpoint

- **`GET /api/oauth/usage`** (with `anthropic-beta: oauth-2025-04-20`) returns 200 with a `login` token:
  - `five_hour` and `seven_day` with `utilization`, `resets_at` and the fields `limit_dollars`, `used_dollars`, `remaining_dollars`, `locked_reason`;
  - about twenty keys with code names, all `null`;
  - `extra_usage` (here turned off at the organization level, `disabled_reason: org_level_disabled_until`);
  - `limits[]` with `kind` (`session`, `weekly_all`, `weekly_scoped`), `group`, `percent`, `severity`, `resets_at`, `scope.model.display_name` (`Fable`) and `is_active`;
  - `spend` and `weekly_scoped_shares` (Fable: `allowance_percent_of_weekly: 50`).
- The response has no rate-limit headers. A 429 was deliberately not provoked.
- **`GET /api/oauth/profile`** returns `account` (`uuid`, `email`, `full_name`, `display_name`, `has_claude_max`, `has_claude_pro`, `created_at`), `organization` (`uuid`, `name`, `organization_type`, `billing_type`, `rate_limit_tier`, `seat_tier`, `subscription_status` and more), `application` and `enabled_plugins`.

### S1, Claude Code with a credential without a refresh token

- **How:** a new `CLAUDE_CONFIG_DIR` with a `.credentials.json` without `refreshToken` and `refreshTokenExpiresAt`, and a `.claude.json` with only `oauthAccount` and `hasCompletedOnboarding`.
- `claude auth status`: `loggedIn: true`, `authMethod: claude.ai`, `apiProvider: firstParty`, `orgName`, `subscriptionType: team`.
- A `-p` call works. Claude Code fills in `modelAccessCache`, `orgModelDefaultCache`, `additionalModelOptionsCache` (Fable 5.1) and `claudeAiMcpEverConnected` itself. The credential file stays byte-identical.
- With `expiresAt` 60 s ahead or in the past, without a refresh token, Claude Code sends the token as it is and the call succeeds; it does not touch the file.
- Interactive: header "Haiku 5.5 · Claude Team"; `/model` offers 13 models (Opus 5.5, Fable 5.1, Sonnet 5.5, Haiku 5.5, Opus 5, Fable 5 and older); `/usage` shows "Current session", "Current week (all models)" and "Current week (Fable)". The "Session" block in `/usage` still shows "Total cost $0.0054", an estimate of the session cost.

### S2, rotation under a running process (host only)

- **How:** one `claude -p --input-format stream-json` process, several turns; delivery as smithd would do it: a copy without the refresh token into the same directory, then `rename`.
- Rotation followed right away by delivery: the next turn in the same process works.
- Rotation without delivery: 401, two `api_retry` events (about 1.6 s, `error: authentication_failed`), then the turn fails: "Failed to authenticate: OAuth token revoked. Please log in again or contact your administrator."
- After delivery the next turn in the same process works and also answers the prompt that failed.
- Interactive TUI: the same. It shows "OAuth token revoked · Please run /login", then the next prompt after delivery works without a restart.
- **Not checked:** delivery into a container (`Executor` as `dev`, rootless Docker uid mapping, rename in a volume).

### S5, statusline and hooks

- **How:** interactive Claude in a separate tmux server (`tmux -L smith-spike`), `statusLine` and the hooks `Stop` and `StopFailure` in the user `settings.json` that write their input into a file.
- The statusline gets `rate_limits.five_hour` and `rate_limits.seven_day` (`used_percentage`, `resets_at` in epoch seconds) also with a Team account, although the documentation mentions only Pro and Max. There are no per-model windows there. The value can differ by one point from `/api/oauth/usage` at the same moment.
- Input to `StopFailure`: `hook_event_name`, `error` (here `authentication_failed`), `last_assistant_message`, `session_id`, `cwd`, `prompt_id`, `effort`, `scratchpad_dir`. The limit reset time is not in the input.
- Input to `Stop`: `last_assistant_message`, `stop_hook_active`, `background_tasks`, `session_crons`, `permission_mode` and the common fields.
- **Not checked:** the statusline with a setup-token.

### S6, OpenTelemetry

- **How:** a local OTLP/HTTP JSON receiver on 127.0.0.1; `CLAUDE_CODE_ENABLE_TELEMETRY=1`, `OTEL_METRICS_EXPORTER=otlp`, `OTEL_EXPORTER_OTLP_PROTOCOL=http/json`, `OTEL_METRIC_EXPORT_INTERVAL=5000`, `OTEL_RESOURCE_ATTRIBUTES=smith.sandbox=...,smith.profile=...`; one `-p` call.
- `POST /v1/metrics` arrives. The resource carries our attributes, `service.name: claude-code` and `service.version: 2.1.296`.
- Metrics: `claude_code.session.count`, `claude_code.cost.usage` (USD), `claude_code.token.usage` (`type`: input, output, cacheRead, cacheCreation; `model`, `query_source`, `effort`), `claude_code.active_time.total`.
- All are monotonic sums with `aggregationTemporality: 1` (delta), so they add up directly.
- The point attributes include `user.email`, `user.account_uuid`, `user.account_id`, `organization.id`, `session.id` and our resource attributes.
- In `-p` mode the export happens on exit.
- **Not checked:** the path from the sandbox to smithd, and `cost.usage` with a Console API key.

### S7, `/logout`

- With a file without a refresh token (as the sandbox gets it): `claude auth logout` deletes the local credential and reports success, but the access token still returns 200, and refresh works. The chain was not touched.
- With a full credential: the access token immediately returns 401 ("revoked"), and the refresh token `invalid_grant`. A logout with a refresh token revokes the chain on the server.

### S8, taking over the host login

- Claude Code 2.1.296 on its own refresh creates `<config>/.oauth_refresh.lock` and `<config>.lock` (a sibling of the directory), the same as claude-swap describes. `.claude.json.lock` does not appear during the refresh.
- Taking over under those two locks (mkdir, copy, rmdir) and refreshing right away in "smithd": succeeds.
- The "host" Claude Code after that reports "OAuth session expired and could not be refreshed" on its next refresh, deletes its credential and reports itself as logged out (`loggedIn: false`, `authMethod: none`). It needs `/login`.
- The tokens "smithd" holds work after that (200), and the next refresh succeeds.

### Meaning for the decision

- **Option A (D3, D4) works:** Claude Code with only the access token knows the plan, offers the full list of models, shows the usage windows, does not touch the file and does not try to refresh.
- **D4 changes: rotation must be coordinated.** A refresh immediately revokes the previous access token, so after every refresh smithd must deliver the new token right away to all sandboxes on that profile. A turn that coincides with the refresh fails with `authentication_failed` and recovers on the next prompt. Therefore:
  - smithd refreshes when the agents on the profile are idle (after `Stop`), in a window before expiry;
  - on `StopFailure` with `authentication_failed` smithd immediately delivers the current generation again.
- **D3 is extended: a login lasts about four weeks** and a refresh does not extend that. A new login (`smith auth import`) is a monthly job per account, so a warning before `refreshTokenExpiresAt` is mandatory, not optional. A setup-token lasts a year.
- **D3, cost of a mistake:** reusing a spent refresh token does not kill the chain. A mistake costs only whoever holds the stale copy.
- **D2 confirmed:** the lock names hold for 2.1.296, and after the takeover the host cleanly asks for a new login.
- **D5:** the canonical source is `limits[]` (`kind`, `group`, `scope`) from `/api/oauth/usage`; `five_hour` and `seven_day` are the older shape. The statusline is a passive source for Team too, but without per-model windows.
- **D6:** OTel `http/json` works and gives delta sums; `user.email` and similar personal fields must be dropped before writing.
- **D7:** `StopFailure` gives only the error kind and the last message; the reset time comes from D5.
- **New:** `smith auth remove` for `login` can revoke the chain on the server, the same as `claude auth logout` with a full credential; the method (endpoint or `claude` in the container) stays open.
- **New:** `/logout` in the sandbox does not harm the chain, it only deletes the local file. smithd should restore it, so `/logout` does not need to be blocked.
