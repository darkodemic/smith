# ADR-0026: Claude subscription with the full profile, usage overview and automatic account rotation

Status: ADOPTED (22 October 2026, operator: adopted with comments on the open questions; option A for refreshing, one type `claude-subscription` with the credential forms `login` and `setup-token`, `anthropic-api` and `bedrock` as a separate ADR right after this one, and auto-rotation with a conscious risk were agreed on 11 October). Amended 13 November 2026: auto-rotation is off unless a project or a sandbox turns it on, and turning it on prints a risk warning (see Amendments). Spikes S1 to S8 done on 11 October 2026 on the host and in a container (`docs/observations/subscription-login-spike.md`): option A works, with changes in D3 (a login lasts about four weeks) and D4 (a refresh immediately revokes the previous access token, so delivery must be coordinated). At adoption on 22 October: three open questions closed, smithd itself revokes the chain through the endpoint, the refresh smoke test checks the credential shape without network, automatic "continue" goes into D8, OTel to smithd goes through a `CONNECT` branch in `smith-egress` (see Amendments). Step 1 of the plan (D1, D2) implemented and verified on the reference host on 22 October (`docs/observations/subscription-login-host-check.md`); step 2 (D3, D4 and the smoke test from D9) implemented, ACC03 and ACC06 verified on the reference host; step 3 (D5, D7) implemented in code, with the D5 and D7 amendment on where the hooks live; step 4 (D6) implemented in code, with the D6 amendment on keeping buckets and on how the receiver learns the sandbox; steps 2 to 4 verified on the reference host on 23 October; step 5 (D8) implemented with the D8 amendments and verified on the reference host on 23 October. The implementation plan is `2026-10-22-subscription-login-implementation.md` (ticket T-0006) | Date: 11 October 2026 | Related: ADR-0006 (the egress proxy, which D6 and D7 give two reserved names that end at smithd), ADR-0010 (`CLAUDE_CONFIG_DIR` and the launch wrapper), ADR-0011 (auth domain and SecretStore), ADR-0024 (`agent stop` and `agent resume`), ADR-0025 (setup synchronized from the host; this decision changes one of the alternatives from section 6), `docs/observations/pre-v1-auth-compatibility.md` (setup-token measurements), `docs/specs/post-mvp-byo-ai/` (future `anthropic-api` and `bedrock`)

## 1. Context

Today Smith accepts only the token from `claude setup-token` for a Claude subscription. That token uses the subscription, but has no access to the account profile, model entitlements or connectors (`docs/observations/pre-v1-auth-compatibility.md`, confirmed with Anthropic on 9 September 2026). People the operator showed Smith to complained about two consequences: Claude Code in the sandbox shows usage in dollars, and it does not have the full model list, so they have to look up the exact model name in the documentation. The operator also wants a usage overview per window (5h, 7d, weekly per model) for all accounts, and automatic switching of a sandbox to another account before it hits the limit.

The trigger is the tool claude-swap (github.com/realiti4/claude-swap), which does this for one host without a sandbox.

### Today's code (checked 11 October 2026)

- Profile types: `claude-subscription` is a setup-token delivered as `CLAUDE_CODE_OAUTH_TOKEN`; `api-key` is the storage type, and the user sees it as `anthropic-gateway` (`ANTHROPIC_BASE_URL`, `ANTHROPIC_AUTH_TOKEN` and a mandatory model mapping per role) (`internal/auth/service.go:20-33`, `internal/agent/claude/auth.go:82-97`).
- The credential goes to the agent through a staged launch document that the sandbox user cannot read back (0640 root, removed after exec); the headless launcher is refused because the secret would end up in the exec `Config.Env` (`internal/sandbox/auth_launch.go:65-90`).
- SecretStore is a file backend under `smith-runtime`, directory 0700, files `<ref>.g<gen>` 0600 (ADR-0011).
- Smith never refreshes a Claude token and has no awareness of usage at all; `CodeQuotaOrRateLimit` is declared and not used anywhere (`internal/auth/codes.go:23`).
- `smith auth import ALIAS` already exists and means replacing the profile credential (`cmd/smith/auth.go:185`).
- On the branch `feat/agent-setup` (ADR-0025 D10) the MCP gateway already refreshes rotating refresh tokens with a mutex per grant; the same pattern applies here.

### What claude-swap does (source code at commit 3a4e5c1, read 11 October 2026)

- It stores the whole `.credentials.json` per account (`claudeAiOauth`: `accessToken`, `refreshToken`, `expiresAt`, `refreshTokenExpiresAt`, `scopes`) and `oauthAccount` from `.claude.json`. It recognizes an account by the sha256 of the refresh token, and checks the owner through `GET api.anthropic.com/api/oauth/profile`.
- It refreshes by itself: `POST platform.claude.com/v1/oauth/token` with `grant_type=refresh_token` and Claude Code's `client_id`. A refresh token is single-use: reusing it gives `invalid_grant`, and the other tokens of the same chain stay valid (their measurement). Hence the consume gate (lock per account, re-read, POST, CAS by fingerprint), keeping every consumed generation and quarantining an account with a dead chain. It treats an error as permanent only when the JSON body carries `error` per RFC 6749: `invalid_grant` is a dead chain, `invalid_client` is a system problem.
- It switches the account by rewriting `~/.claude/.credentials.json` while holding Claude Code's locks (`proper-lockfile` directories `<config>/.oauth_refresh.lock` and `<config>.lock`, abandoned after 60 s; `.claude.json.lock` after 10 s). It claims that Claude Code on Linux rereads the file when it changes, and that its refresh under the lock gives up when it sees a fresh token.
- It reads usage from `GET api.anthropic.com/api/oauth/usage` (header `anthropic-beta: oauth-2025-04-20`): `five_hour`, `seven_day`, `extra_usage` and `limits[]` with weekly windows per model. The endpoint is not documented. They measured a budget of about 28-30 requests in a sliding hour per identity, which comes back only when the old requests fill the hour; in one mode the identity is the account, not the token.
- Auto-switch: threshold 90%, hysteresis, cooldown 5 min, strategies `best`, `consume-first` and `next-available`, refreshing the target token before activation, working on the last known numbers, events as JSONL. They measured a ping-pong of 47 rewrites in 3.9 h and therefore have separate protections per decision axis.

### Claude Code (documentation at code.claude.com, read 11 October 2026; the image pins 2.1.296)

- The statusline gets `rate_limits.five_hour` and `rate_limits.seven_day` with `used_percentage` and `resets_at`, "only for claude.ai Pro and Max subscribers ... and only after the first API response". (`/docs/en/statusline`)
- The `StopFailure` hook fires when a turn ends with an API error; the matchers include `rate_limit`, `authentication_failed`, `billing_error`. It has no decision control. (`/docs/en/hooks`)
- OpenTelemetry: `CLAUDE_CODE_ENABLE_TELEMETRY=1`, `OTEL_EXPORTER_OTLP_PROTOCOL` accepts `http/json`; metrics `claude_code.token.usage` (`type`: input, output, cacheRead, cacheCreation; `model`) and `claude_code.cost.usage` (USD, `model`), with `session.id` and `organization.id`; `OTEL_RESOURCE_ATTRIBUTES` for own attributes; export every 60 s. (`/docs/en/monitoring-usage`)
- `claude auth login` has `--claudeai`, `--console`, `--email` and `--sso` (checked on the reference host, Claude Code 2.1.296).

### Terms of use (read 11 October 2026)

- `code.claude.com/docs/en/legal-and-compliance`: OAuth is meant for subscribers for "ordinary use of Claude Code"; "developers may not collect, store, or intermediate Claude.ai credentials or session tokens"; a user may log in an unmodified Claude Code binary with their own subscription even when a platform hosts it.
- Consumer Terms (in force since 8 October 2025), section 3: a ban on "bypassing any of our systems or protective measures" and on access "through automated or non-human means" except through an API key. There is no clause about multiple accounts.
- The operator accepted the risk consciously: "there are already loads of tools that do this, and Anthropic seems not to mind because they do not ban anyone". Smith sends its requests with the User-Agent `smith/<version>`, not falsely as Claude Code.

## 2. Decision

### D1. One type `claude-subscription`, two credential forms

```
smith auth add work --type claude-subscription                           # login form, the default
smith auth add work --type claude-subscription --from-host               # take over the host login (D2)
smith auth add ci   --type claude-subscription --credential setup-token  # today's token
```

- The subscription is a billing relationship; `login` and `setup-token` are only credential forms. A new field `credential` stores the form.
- Existing profiles stay `claude-subscription` and get `setup-token` through an additive migration.
- `smith auth import ALIAS` keeps its meaning of replacement: for `login` it is a new login (a new chain, for example after quarantine), for `setup-token` pasting a new token as today.
- `smith auth list` gets a `CREDENTIAL` column. The window overview (D5) exists only with `login`.
- Behavior change: `add --type claude-subscription` without a flag opens the browser flow. A call with `--secret-stdin` without `--credential setup-token` returns an error that says what to add.

### D2. Login only through Anthropic's flow, on the client

- The smith CLI, run as the operator, creates a temporary directory 0700 and runs `claude auth login --claudeai` with `CLAUDE_CONFIG_DIR` pointing to it (`--email` and `--sso` are passed through). The login completes in the browser at Anthropic.
- The CLI picks up `.credentials.json` and `oauthAccount`, sends them to smithd over the control socket and deletes the directory. A new chain is created that only Smith has; the host login stays untouched.
- `--from-host`: the CLI lists the local logins (`~/.claude` and other config directories it finds) with email, organization and plan, and takes the chosen one. Host Claude Code and smithd must not share a chain, so smithd refreshes the token right away and the chain thereby moves to Smith. While reading, the CLI holds Claude Code's locks on the host, per the protocol from section 1. Before confirmation it says that the host `claude` will ask for `/login`.
- smithd does not read the operator's home; the client does that, as in ADR-0025.
- When adding, smithd calls `/api/oauth/profile` and stores the verified identity (account uuid, email, organization, plan) with the status `verified`. Secrets go into the SecretStore, metadata into SQLite (ADR-0011).
- The identity key is the pair account uuid and organization uuid, not the email: the same email can be a member of several organizations, and several accounts can be in the same organization. The operator has three different accounts (three email addresses) in the same Team organization Acme (11 October 2026); the limits are per account (`/api/oauth/usage` is read with the account's token).

### D3. smithd is the only one that refreshes (option A)

- The SecretStore holds the whole credential. Every refresh creates a new generation; the new generation is written before anything else, and the previous one is kept until the new one passes its first use.
- One refresh per profile at a time (mutex per profile, the same pattern as the MCP gateway from ADR-0025 D10). Never a network call under a lock others wait on.
- The access token lasts 8 h (`expires_in: 28800`, spike S3). smithd refreshes within the last hour before expiry, at a moment when the agents on that profile are idle (after `Stop`, D7); if such a moment does not come, it refreshes at the latest 15 minutes before expiry. Claude Code without a refresh token does not try to refresh by itself (spike S1).
- Errors: `invalid_grant` puts the profile into quarantine after one hit and asks for `smith auth import`; `invalid_client` is a system error and does not penalize the profile; everything else is transient, with a retry. Reusing a consumed refresh token does not kill the chain (spike S8), so the error costs only whoever holds a stale copy.
- A login has a fixed end, about four weeks after the login, and refreshing does not move it (`refresh_token_expires_in`, spike S3). smithd therefore warns seven days ahead (in `smith auth list`, `smith usage` and with an event), and a new login through `smith auth import` is a monthly job per account. A setup-token lasts one year.
- `smith auth remove` for `login` revokes the chain on the server, like `claude auth logout` with the full credential (spike S7). smithd makes the call: `POST https://platform.claude.com/v1/oauth/token/revoke` with a JSON body `token` (the refresh token), `token_type_hint: refresh_token` and `client_id`, the same as Claude Code 2.1.308 (read from the binary on 22 October 2026). The refresh token does not enter the sandbox for that either. A failed revocation does not prevent removing the profile, but `remove` reports it.

### D4. The sandbox gets only the access token

- Into `$CLAUDE_CONFIG_DIR/.credentials.json` (ADR-0010) smithd writes `accessToken`, `expiresAt`, `scopes`, `subscriptionType` and `rateLimitTier`, without `refreshToken`. Into `$CLAUDE_CONFIG_DIR/.claude.json` it writes the `oauthAccount` block. That block gives Claude Code the plan and the full model list.
- `CLAUDE_CODE_OAUTH_TOKEN` is not set for the `login` form.
- After each refresh smithd writes a new file into every sandbox running on that profile: through `backend.Executor`, as the user `dev`, content through stdin (never env or argv), into the same directory and then an atomic rename. Claude Code picks up the new token on the next request, without a restart (spike S2, on the host and in a container; delivery through `smith ssh` takes about 0.18 s).
- A refresh immediately revokes the previous access token (spike S3), so delivery goes right after the refresh, in parallel to all sandboxes on the profile. A request that arrives in between gets 401; Claude Code retries twice over about 1.6 s, then the turn fails with `authentication_failed`, and the next prompt after delivery works (spike S2). On `StopFailure` with `authentication_failed` smithd delivers the current generation again right away.
- `/logout` in the sandbox deletes only the local file and does not touch the chain (spike S7); smithd puts the file back at the next delivery or check, so `/logout` does not need to be blocked.
- Permissions: `$CLAUDE_CONFIG_DIR` is 0700, and `.credentials.json` and `.claude.json` are 0600, like the files Claude creates itself. The helper script for the write sets the umask itself, because the rootless docker of the `smith-runtime` account gives exec processes `umask 0000` (finding #91 in `2026-09-06-t2-pass-findings.md`); without that the directory would be 0777, so any uid in the container could replace or delete the credential.
- Unlike today's staged document, the sandbox user can read the access token. That is accepted: the setup-token is readable to the same user today too through the process environment, and an access token is valid on the order of hours instead of a year. The cost is the wider token scope.
- If smithd is not running, the sandbox works until the access token expires; after that it gets 401 until smithd comes back and writes a new token.

### D5. Usage overview per window, only for the `login` form

- smithd is the only collector, per profile and not per sandbox.
- Active source: `/api/oauth/usage`. The canonical part of the response is `limits[]` (`kind`: `session`, `weekly_all`, `weekly_scoped` with `scope.model.display_name`); `five_hour` and `seven_day` are the older form (spike S4).
- Passive source without a single request: the statusline `rate_limits` from that profile's sandboxes; it works with a Team account too, but has no per-model windows (spike S5). Smith adds a statusline command through the sandbox user `settings.json`; if the setup from ADR-0025 already carries `statusLine`, Smith wraps it and passes it the same input. While passive data arrives fresh, the active query for 5h and 7d is skipped; a slow query for the per-model windows remains.
- States such as "token expired" or "quarantine" are computed on read and are not stored.
- CLI: `smith usage` (`--watch`, `--json`), and a column in `smith auth list` and `inspect`. The weekly window gets a mark when usage runs ahead of an even pace.
- For `setup-token`, `api-key` and the gateway the window overview says `n/a`.

### D6. Usage statistics over time, for all types

- The source is Claude Code OpenTelemetry: smithd sets `CLAUDE_CODE_ENABLE_TELEMETRY=1`, `OTEL_METRICS_EXPORTER=otlp`, `OTEL_EXPORTER_OTLP_PROTOCOL=http/json`, the receiver endpoint and `OTEL_RESOURCE_ATTRIBUTES` with the sandbox and the profile.
- The endpoint is a name under `smith.internal` (for example `http://otel.smith.internal:4318`). The OTel exporter respects the proxy and tunnels even an `http://` endpoint through `CONNECT` (spike S6), so the metrics go through `smith-egress`, but not the same way as the MCP gateway from ADR-0025 D10: the gateway gets a plain HTTP request for `mcp.smith.internal` (`internal/network/egress/forward.go`). `smith-egress` therefore gets a branch that hands a `CONNECT` to `otel.smith.internal:4318` to the receiver in smithd, with the sandbox that the proxy token names. The sandbox is never read from `OTEL_RESOURCE_ATTRIBUTES`, because the sandbox can change those attributes. The name does not go into `NO_PROXY`.
- smithd stores samples in SQLite per sandbox, profile and model, in one-minute buckets; on `agent stop` and `destroy` it writes a session summary. Metrics arrive as delta sums (`aggregationTemporality: 1`), so they are added directly; personal fields from the attributes (`user.email` and similar) are dropped before the write (spike S6).
- CLI: `smith usage --history --since <period> --by profile|project|model|sandbox`.
- Dollars are shown only for types billed per token (`anthropic-api`, `bedrock`), and for the gateway with a mark that it is an estimate. For a subscription tokens and window percentages are shown, without dollars.
- If the operator's setup already has its own OTel export, the first version reports a conflict; forwarding further comes later.

### D7. Limit signal from hooks

- Smith adds a `Stop` and a `StopFailure` hook to the sandbox user `settings.json` (ADR-0025 spike: hooks are loaded there during the session too and merged with the others).
- `StopFailure` with `rate_limit` sets the session state "limited until X", sends an event and uses `CodeQuotaOrRateLimit`. The hook input carries only `error` and `last_assistant_message` (spike S5), so the reset time comes from D5.
- `Stop` reports that the turn ended; that is a safe point for switching (D8).

### D8. Auto-rotation, enabled per project

- The pool consists of the `login` form profiles the project may use and that are included in the rotation. Excluded profiles and profiles in quarantine are not in it, so accounts with different purposes (Team and personal) do not get mixed by accident.
- A policy modeled on claude-swap: threshold 90%, hysteresis in percentage points, cooldown 5 min per sandbox (skipped when the account is really at the limit), strategies `best` and `consume-first`; below 3% remaining the account whose window resets earliest is chosen (horizon 4 h, headroom ratio 2.0, recovery hysteresis 300 s); on stale data the last known numbers apply; when all accounts are exhausted, it waits for the earliest reset. Their measured pitfalls become test cases.
- Several sandboxes share an account: at most one move to the same target per query cycle, then a new assessment.
- Action, phase 1: `agent switch` with `--resume` (ADR-0024), only at the safe point from D7. `StopFailure` with `rate_limit` means switching right away.
- Action, phase 2: switching without a restart. smithd rewrites the credential and `oauthAccount` under Claude Code's config lock (`.claude.json.lock`). Only if a spike shows it is safe.
- The first message after a switch rebuilds the prompt cache, so it costs more.
- Automatic "continue" (operator, 22 October 2026): without it a long task that uses up one account's limit stands still even after the switch.
  - It is enabled together with the project rotation and is on by default; the project can turn it off.
  - It is sent only when the turn was interrupted: after a switch because of `StopFailure` with `rate_limit`, and after waiting for a reset when all accounts are exhausted.
  - It is not sent after a preventive switch at a safe point (`Stop`): the turn has ended and the agent waits for a human.
  - In phase 1 the message goes as the initial prompt when restarting with `--resume`, not by typing into the Herdr pane. The text is fixed: the previous turn was interrupted by a limit, continue where you left off.
  - When three consecutive automatic continuations hit the limit again before any turn succeeds, smithd stops, marks the session and sends an event. The number is an initial constant from D9.

### D9. Limits toward Anthropic, all in one package

The constants are measurements from claude-swap, not documented limits; that is why they sit in one place and are changed there.

- Usage endpoint budget: target at most 20 requests per hour per account (measured about 28-30). Other tools and machines on the same account can share the budget.
- Data younger than 180 s is not requested again; normal interval 180-300 s for active, up to 600 s for inactive; 60 s only near the threshold and while the number is moving; an exhausted account at 600 s; never a query after the window reset plus 60 s; jitter ±10%; a gap of 250 ms between accounts.
- After a 429: Retry-After plus a margin (the block often comes back within 15 minutes), then the interval grows ×1.5 up to 1800 s.
- smithd goes out to `platform.claude.com` and `api.anthropic.com` through `smith-egress` with its own proxy token, like the MCP gateway and image refresh (`PrepareGateway` and `PrepareImageRefresh` in `internal/sandbox/egress.go`): `public` mode on port 443, and its client fixes the hosts. The operator's allowlist stays for the sandboxes only (checked 22 October 2026).
- Smith pins Claude Code in the image; the format of `.credentials.json`, `oauthAccount` and the lock protocol are checked at every pin bump. Since ADR-0027 the pin is bumped by the daily refresh without a human, so the refresh smoke test checks the shape without network and without a real secret: `claude auth status` with an invented `.credentials.json` and `oauthAccount` must give `loggedIn: true`, `authMethod: claude.ai`, the plan and the account from the file (checked 22 October 2026 on 2.1.308, with negative cases). An image that does not pass this is not published. The lock protocol is not checked this way; it is needed only for `--from-host` and for phase 2 of D8.

### D10. `anthropic-api` and `bedrock` go into a separate ADR

- `anthropic-api`: a Console API key as `ANTHROPIC_API_KEY`, without model mapping.
- `bedrock`: `CLAUDE_CODE_USE_BEDROCK=1`, `AWS_REGION`, a Bedrock API key as `AWS_BEARER_TOKEN_BEDROCK`, pins `ANTHROPIC_DEFAULT_*_MODEL`. AWS SSO and STS credentials later.
- LiteLLM, OpenRouter and other gateways stay `anthropic-gateway`.
- They are written right after this decision; the statistics from D6 apply to them too.

## 3. Spike

Rules: Claude Code 2.1.296; a separate login chain only for the spike, in a temporary `CLAUDE_CONFIG_DIR` (0700) in the session scratchpad; the operator's `~/.claude` is not touched; secrets are never printed, only the fingerprint and the response shape are recorded; at the end `claude auth logout` for the spike chain. The results go into `docs/observations/subscription-login-spike.md`.

| ID | Question | Decides |
| --- | --- | --- |
| S1 | Claude Code with `.credentials.json` without `refreshToken` and with `oauthAccount`: `auth status`, plan, model list, cost display; what it does near expiry without a refresh token | D4 |
| S2 | Reloading the credential after a rename in a running process (host, then container); recovery after a 401; write through `Executor` as `dev` | D4 |
| S3 | Token endpoint: `expires_in`, refresh token rotation, reuse of the old one, whether the old access token is valid after a refresh, `refreshTokenExpiresAt` | D3 |
| S4 | `/api/oauth/usage` and `/api/oauth/profile` with `login` and with a setup-token: response shape, `limits[]`, 429 and Retry-After with our User-Agent (without deliberately spending the budget) | D5, D2 |
| S5 | Statusline `rate_limits` with `login` and with a setup-token on a Team account; the fields `StopFailure` sends | D5, D7 |
| S6 | OTel `http/json` from `claude -p` to a local receiver (payload shape, attributes), then from the sandbox to smithd; with a Console API key for `cost.usage` | D6 |
| S7 | `/logout` in the sandbox with a file without a refresh token: does it revoke the chain on the server | D4 |
| S8 | Taking over the host login: reading under Claude Code's locks and the behavior of the "host" `claude` after the takeover (on the spike chain, not on the operator's) | D2 |

## 4. Consequences

Positive:

- The sandbox knows the plan and the full model list, and shows subscription usage as windows instead of dollars. The "Session" block in `/usage` still shows an estimate of the session cost in dollars; that is Claude Code's display and Smith does not change it (spike S1).
- The refresh token never enters the sandbox; a compromised sandbox leaks a token that is valid for hours, not a year.
- Several sandboxes share an account without a race around refreshing.
- The operator sees the usage of all accounts in one place and the history over time for all types.
- `CodeQuotaOrRateLimit` gets a real meaning.

Negative:

- smithd becomes a critical point for `login` profiles: if it is down longer than the access token lifetime (8 h), the sandboxes lose access.
- A login lasts about four weeks, so every `login` profile needs a new login once a month.
- A turn that coincides with a refresh fails and is retried by hand (D4).
- Reliance on undocumented things: the token endpoint and `client_id`, `/api/oauth/usage`, the format of `.credentials.json` and `oauthAccount`, the lock protocol. Every Claude Code pin bump needs a check.
- The login flow needs `claude` on the client and a browser.
- `add --type claude-subscription` changes behavior without a flag.

Risks:

- Anthropic can block the use of `client_id` outside Claude Code (`invalid_client`); then `login` profiles stop refreshing and the setup-token remains.
- Auto-rotation is in a gray zone of the terms of use (section 1); Anthropic can sanction it at the account level.
- The usage endpoint budget is measured, not documented, and can change.

## 5. Relation to other decisions

- ADR-0011: a new kind of secret, a JSON credential whose generations smithd creates itself when refreshing, not only the operator at import.
- ADR-0025 section 6: the alternative "Copy the host Claude Code OAuth token into the sandbox" was rejected because two sides refresh the same token and because the sandbox gets a long-lived credential. This decision has one refresher, and the sandbox gets only the access token; the reasons for the rejection do not apply to this form.
- ADR-0010: the credential and `oauthAccount` go into the existing `CLAUDE_CONFIG_DIR`.
- ADR-0024: auto-rotation in phase 1 uses `agent switch` and `--resume`.

## 6. Alternatives considered

- **B: the sandbox refreshes by itself, smithd catches it back.** Rejected: one chain allows one refresher, so one account cannot be in two sandboxes; catching back is the most fragile part of claude-swap; a refresh token in the sandbox means lasting access to the account if it leaks. It remains a fallback if S1 shows that Claude Code rejects a credential without a refresh token.
- **C: smithd as a gateway, the sandbox does not see the token.** Rejected: Claude Code behind a gateway does not know the plan and shows dollars, which is exactly the problem this decision solves.
- **Two types (`claude-subscription` and `claude-setup-token`).** Rejected: it needs renaming the existing rows and changes the meaning of the existing type name.
- **The command name `smith auth import` for the new flow.** Rejected: `import` already means replacing the credential.
- **Only the setup-token, without the full profile.** Rejected: it does not solve the dollars, the model list or the usage overview.
- **Reading rate-limit headers in the egress proxy.** Rejected: the egress proxy is CONNECT-only (ADR-0006), and reading headers would need TLS interception.

## 7. Out of scope

- `anthropic-api` and `bedrock` (D10, a separate ADR).
- Codex ChatGPT login; it has the same refresh token problem and comes later by the same pattern.
- Forwarding OTel data to the operator's collector.

## 8. Where we are and what comes next

- 11 October 2026: option A, D1 and D10 agreed; the rest is a proposal.
- 11 October 2026: spikes S1 to S8 done on the host, and S1, S2 and the OTel path in a container too (`docs/observations/subscription-login-spike.md`); changes made in D3, D4, D5, D6 and D7.
- 22 October 2026: adopted. The open questions from the spike are closed, and automatic "continue" went into D8 (see Amendments).
- 22 October 2026: step 1 (D1, D2) implemented and verified on the reference host: login through `smith auth add` and taking over the host login (`docs/observations/subscription-login-host-check.md`).
- 22 October 2026: step 2 (D3, D4, smoke test from D9) implemented in code; the check on the reference host follows.
- 22 October 2026: step 3 (D5, D7) implemented in code.
- 22 October 2026: step 4 (D6) implemented in code.
- 23 October 2026: steps 2, 3 and 4 verified on the reference host: ACC03, ACC04, ACC06 and ACC09 to ACC11 pass (`docs/observations/subscription-login-host-check.md`).
- 23 October 2026: step 5 (D8) implemented and verified on the reference host with three accounts: ACC12 and ACC13 pass.
- 23 October 2026: ACC08 (refresh smoke test with a login check) verified on the reference host on Claude Code 2.1.309. ACC05 and ACC07 are v1 blockers (T-0006).
- Next: merge into `main`.

## Amendments

- 22 October 2026, adoption and open questions: the operator adopted the decision with comments on the open questions. Closed:
  - The behavior of the usage endpoint on 429 stays consciously unmeasured: the budget and backoff from D9 cover that case, and deliberately spending the budget is not worth the risk.
  - The statusline with a setup-token is not checked, because D5 already says `n/a` for `setup-token`.
  - `cost.usage` with a Console API key moves to the ADR on `anthropic-api` (D10).
- 22 October 2026, D3 (chain revocation): the section left a choice between the endpoint and `claude` in the container. Operator: smithd makes the call, the refresh token does not go into the sandbox. The endpoint was read from Claude Code 2.1.308 (`docs/observations/subscription-login-spike.md`, entry of 22 October), and the server response is checked on a real chain during the `smith auth remove` test.
- 22 October 2026, D9 (the pin the refresh bumps): ADR-0027 introduced the daily pin refresh after this ADR, so the credential shape check can no longer wait for a human. The refresh smoke test gets the network-free check from D9. On 2.1.308 it was checked that it tells a correct shape from a wrong one (the same entry in `docs/observations/subscription-login-spike.md`).
- 22 October 2026, D8 (automatic "continue"): section 7 kept it out of scope until decided, and D8 as an open question. Operator: "That is a very important thing for long-running tasks that use up the limit of one account, to switch automatically to another." It goes into D8, with the rules given there. Phase 2 (switching without a restart) stays as it was: only after a separate spike.
- 22 October 2026, D6 and D9 (state of the code): section 1 describes the code of 11 October, when ADR-0025 was on the branch `feat/agent-setup`; now it is on `main`. The MCP gateway receives a plain HTTP request, and the OTel exporter opens a `CONNECT`, so D6 needs a new branch in `smith-egress`. smithd already goes out with its own egress identity, so the question about the `smith_egress` rules from D9 falls away.
- 22 October 2026, D3 (generations): D3 required that the previous secret generation be kept until the new one passes its first use. During implementation it turned out that the previous generation has no use: a refresh immediately kills both the previous access token and the previous refresh token (spike S3), so the newest generation is the only one that works. The risk D3 wanted to cover is smithd going down between writing the new generation and the SQLite row; it is solved by having the read always take the newest generation and align the row with it. The previous generation is deleted as before.
- 22 October 2026, D3 (lock and network call): D3 says a network call never goes under a lock others wait on. The refresh does go under the lock of one profile, together with the delivery to the sandboxes: only launch, the delivery check and a new login of the same profile wait on it, and they need the new token anyway; this way no write into a sandbox can bring back an older token after a newer one. The deadline is 50 s for the call and 20 s per delivery. There is still no global lock across a network call.
- 22 October 2026, D5 and D7 (where the hooks and the statusline live): D5 and D7 say the sandbox user `settings.json`. Agent setup (ADR-0025) rewrites its keys in that file, including `hooks` and `statusLine` when the operator carries them, so a setup refresh would delete Smith's. Therefore they go into the settings snapshot that Smith already gives Claude Code through `--settings`: hooks from it are merged with the other sources, and the snapshot statusline runs the one the launch found, with the same input. A `UserPromptSubmit` hook was added too, so smithd knows when a turn starts; the idle moment from D3 is when the last event of every agent on the login is the end of a turn. The channel to smithd is `events.smith.internal` through the egress proxy (operator, 22 October: "What you propose works, push via curl to events.smith.internal").
- 22 October 2026, implementation order: section 8 listed D1 to D4, then D5 and D7, then D6, then D8. The operator accepted a split into five steps: D1 and D2; D3 and D4, with the smoke test from D9; D5 and D7; D6; D8. The steps are in the plan `2026-10-22-subscription-login-implementation.md`.
- 22 October 2026, D6 (retention, path to the receiver and conflict): during the implementation of step 4 it was decided differently from the D6 text in three places.
  - There is no session summary on `agent stop` and `destroy`. One-minute buckets are kept for 30 days, and then summed into daily ones. Each bucket carries the sandbox, its name and the project, so the history survives `smith destroy` without a separate summary, and a period longer than a month is computed by day. The ADR did not say how long one-minute buckets are kept; 30 days is the proposal from step 4.
  - The receiver learns the sandbox from the first line `smith-egress` writes to the receiver socket (`SMITH-SANDBOX <uuid>`), before the tunnel bytes. The proxy thus does not have to read HTTP inside the tunnel, and the receiver rejects a connection without that line. A plain HTTP request through the proxy is accepted too, not only `CONNECT`. smithd takes the profile and the project from its own records about the sandbox; `OTEL_RESOURCE_ATTRIBUTES` carries only the sandbox, as a label.
  - A "conflict" with the operator's OTel export does not refuse the launch. The operator's export is a variable that turns telemetry on or off (`CLAUDE_CODE_ENABLE_TELEMETRY`), chooses the metrics exporter (`OTEL_METRICS_EXPORTER`) or configures the OTLP exporter (`OTEL_EXPORTER_OTLP_*`). It is checked in the sandbox environment, in the setup secrets and in settings files outside the workspace. Variables that redirect nothing (interval, resource attributes) do not count. Repository files do not count, because Claude Code ignores the exporter variables in them (code.claude.com/docs/en/monitoring-usage, read 22 October 2026). When the operator's export exists, Smith does not add its own, smithd writes that to the log as a warning, and there is no history for that sandbox. A refusal would stop the agent because of a setting that does not endanger the credential.
  - A limit on what the sandbox sends was added too. A point is taken only with a finite value below a bound (a billion tokens, a day of active time, 10,000 USD). The point's time is valid only within the last hour, otherwise it counts as now. The model name is truncated to 128 bytes, and a sandbox names at most eight models per day; the rest count as `other`. An export is at most 1 MiB, and a sandbox may send at most 20 exports at once, then one every two seconds. A bucket holds at most 10^15 tokens of one kind, and the history sums without overflow. A compromised sandbox can thus show wrong numbers only under its own sandbox, and through it in the total of its profile and project. It cannot spoil the totals of others, and the number of rows it creates per day is limited: at most 1440 minutes times ten buckets (eight models, `other` and active time without a model).
  - D6 says that for a subscription "tokens and window percentages" are shown. The history (`--history`) shows tokens; the window percentages stay in `smith usage` (D5). `--json` does not carry an amount for a subscription either: only rows of profiles that pay per token (`billed`) have `cost_usd`.
- 23 October 2026, D8 (on by default, levels and names): D8 says rotation is enabled per project. Operator: rotation is on by default, because granting accounts to a project already says the project uses them ("you add the accounts to the project by hand, which means you want to use them, which means it is fine for them to auto-rotate for an easier UX"). A project turns it off with `smith project set NAME --rotation off`. A sandbox level was added too (operator: "let's add the sandbox to the list as well"): `smith agent rotation [NAME|N] on|off|project` and `--rotation on|off` on `create` and `up` take precedence over the project, in both directions. A profile is excluded from all pools with `smith auth set ALIAS --rotation off`, without changing the profile revision, so the grants stay. There is no global level: every sandbox with a managed account belongs to a project. The policy was carried over from the claude-swap source code (commit 3a4e5c1, read 23 October 2026), with state per sandbox instead of per host; the details are in the plan, section 6.2.
- 23 October 2026, D8 (what may trigger a move): a move in phase 1 restarts the agent, so smithd acts only on evidence that the agent is between turns: the last hook event of a running agent, newer than its start. A limit applies only to the run that reported it and only while nothing newer has arrived from the agent. Windows reported by a sandbox statusline never on their own make the account the agent runs on full: a forced move needs smithd's own usage read or a `StopFailure` from the agent itself, because a sandbox must not move other sandboxes. As a target, an account counts as reported. An account with `--rotation off` is out of the pool only as a target: an agent running on it leaves it when it fills up. Details and limits are in the plan, section 6.3.
- 13 November 2026, D8 (off by default, with a warning): the amendment of 23 October made rotation on for every project. Operator, while preparing the repository for publication as open source: rotation is off by default, and Smith warns that it is in a gray zone and that people use it at their own risk. The reason is section 1 (terms of use) together with the first risk row of section 4: the operator accepted that risk for their own accounts, and a public tool must not make that choice for everyone who installs it. What changed:
  - A project that never set rotation does not rotate (`GetProjectRotation` and `ProjectRotations` in `internal/store/rotation.go`); `--unset rotation` goes back to off. The automatic continue stays on by default and the strategy stays `best`, and both apply only once rotation is on. A login is still part of the pool unless `smith auth set ALIAS --rotation off`.
  - No migration: a project with a stored row keeps what it stored. A project that relied on the old default stops rotating until `smith project set NAME --rotation on`.
  - Turning rotation on prints one warning step, in `smith project set NAME --rotation on`, `smith agent rotation [NAME|N] on` and `--rotation on` on `create` and `up`: "account rotation across claude.ai logins is in a gray zone of Anthropic's terms of use and can get an account limited or closed; you turn it on at your own risk". The same sentence is in the help of `project set`, the cheatsheet and `docs/runbooks/auth-profiles.md` section 12.
  - The terms were not read again for this amendment; the last reading is the one of 11 October 2026 in section 1.
- 23 November 2026, D10 and section 7 (what followed): the separate ADR for `anthropic-api` and `bedrock` that D10 announces has not been written, and the code has neither profile type (the `--type` values of `smith auth add` in `docs/CLI_CHEATSHEET.md`). The Codex ChatGPT login that section 7 leaves for later is ADR-0032; it does not follow the pattern of D3 and D4, because there the sandbox refreshes its login itself (ADR-0032 D4).
- 27 December 2026, D7 (what the hooks send): the hook report also carries the time, the conversation ID and the PID of the agent, and Smith adds a `SessionStart` hook, so that a resume continues the conversation the agent was last in (ADR-0005, amendment of the same day). `SessionStart` neither begins nor ends a turn, so it does not count as the last hook event of D3 and D8. The automatic "continue" of D8 is for the conversation the limit interrupted: when the operator has gone to another with `/clear` or `/resume`, the agent still moves off a full account, but gets no prompt and is not restarted only to continue. The same holds when the limit stopped only a background session of the agent.
