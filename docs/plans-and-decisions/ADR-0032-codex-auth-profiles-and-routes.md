# ADR-0032: Auth profiles for Codex: route per protocol, two credential forms, delivery as `auth.json`

Status: PROPOSED (27 October 2026): D1 (route per protocol) adopted by the operator the same day and implemented (step 4a of the plan: migration 0027, `smith auth route`, `--type openai-gateway|gateway`, `--protocol`); D3 implemented for the `openai-responses` route on 13 November 2026 (step 4b: the Codex adapter consumes a managed credential, the key as `SMITH_OPENAI_KEY`, the provider in argv, `--probe` at `<base>/models`) and verified the same day through a LiteLLM gateway in front of Bedrock Claude models (step 4c, spike S9 online: a turn with a tool call, resume with `-c model`); D2, D3 for the ChatGPT login and D5 implemented on 16 November 2026 as proposed (`codex-subscription`, `auth.json` into the sandbox, revoke on removal) and await the operator's adoption together with D4, measured the same day with a real login (spike S5: the sandbox refreshes on its own, smithd does not) and D6 (verified through LiteLLM on 13 November); the image gains Codex's code-mode host on 16 November (ADR-0027 amendment) | Date: 27 October 2026 | Last amended: 21 November 2026 (terms of use read, see Context) | Related: ADR-0005 (both adapters), ADR-0010 (addendum of 27 October 2026: Codex without prompts), ADR-0011 (auth domain: `AuthProfile`, `Route`, grant as a tuple; `openai-*` protocols foreseen), ADR-0026 (login on the client, delivery into the sandbox, refresh in smithd), plan `2026-10-27-codex-completion.md`, spike `docs/observations/codex-spike.md`

## Context

Today Smith manages credentials only for Claude Code: `claude-subscription` (login or setup-token) and `anthropic-gateway` (type `api-key` with a route of the `anthropic-messages` protocol). The Codex adapter does not implement `agent.AuthConsumer`, so the login into a Codex sandbox is done by hand (plan, section 1). The operator wants both agents as equals: a ChatGPT login for Codex, an OpenAI API key, and his LiteLLM gateway for both harnesses with the same key (plan, section 8, Q1 and Q4).

Facts (sources and dates in the plan and the spike):

- ADR-0011 D1 separated `AuthProfile` (identity, secret) from `Route` (protocol, base URL, models) and defined the grant as the tuple agent + profile + route + models. The code, while there was one protocol, collapsed the link into `auth_profiles.route_id`: one route per profile (`internal/store/auth.go`, checked on 27 October 2026).
- Claude Code speaks Anthropic Messages; Codex speaks only the Responses API (`wire_api = "responses"` is the only documented value, `learn.chatgpt.com/docs/config-file/config-reference`, 27 October 2026). The LiteLLM proxy has `/v1/responses`, natively for OpenAI and Azure, as a bridge to `/chat/completions` for Anthropic, Gemini and Bedrock, and explicitly lists the Codex CLI as a client (`docs.litellm.ai/docs/response_api`, 27 October 2026).
- Codex 0.153.4 reads the login from `$CODEX_HOME/auth.json`; `OPENAI_API_KEY` only in the environment is not a login (`codex login status`: "Not logged in"). `codex login --with-api-key` writes `{"auth_mode":"apikey","OPENAI_API_KEY":"..."}` 0600 offline (spike S4). ChatGPT login: a browser flow with the callback `localhost:1455`, or a device code (beta, needs enabling in the ChatGPT settings); the documentation for remote machines recommends copying `auth.json`, and Codex itself refreshes the token before expiry (`learn.chatgpt.com/docs/auth`, 27 October 2026).
- The egress template already has `api.openai.com`, `chatgpt.com` and `auth.openai.com` (`internal/setup/templates/egress-allowlist.yaml`).

### Terms of use (read 21 November 2026)

What `codex-subscription` does: the account holder signs in once, Smith keeps that login in its secret store and copies its `auth.json` into sandboxes on the same person's workstation, where the unmodified Codex uses and refreshes it (D2 to D4). Smith itself calls OpenAI with the login only to revoke it (`auth remove`, `auth import`).

- Codex authentication documentation (`learn.chatgpt.com/docs/auth.md`, no date printed), section "Fallback: Authenticate locally and copy your auth cache": "If you can complete the login flow on a machine with a browser, you can copy your cached credentials to the headless machine", with the step "Copy `~/.codex/auth.json` to `~/.codex/auth.json` on the headless machine" and an example headed "Copy into a Docker container:". The same section: "Treat `~/.codex/auth.json` like a password: it contains access tokens. Don't commit it, paste it into tickets, or share it in chat." Under "Login caching": "For sign in with ChatGPT sessions, Codex refreshes tokens automatically during use before they expire". The page prefers the device code login on headless machines and says "API keys are still the recommended default for automation" and "Don't expose Codex execution in untrusted or public environments." It says nothing about several copies of one login in use at the same time.
- Terms of Use (`openai.com/policies/terms-of-use`, published and effective 1 January 2026), which cover the services for individuals: "You may not share your account credentials or make your account available to anyone else"; the list of what a user cannot do names "Automatically or programmatically extract data or Output", "circumvent any rate limits or restrictions" and "bypass any protective measures or safety mitigations we put on our Services". Nothing about the Codex CLI, headless use, a copied login file or concurrent sessions.
- Service Terms (`openai.com/policies/service-terms`, updated 13 November 2026): section 4 on Codex speaks only of third-party licenses on generated code; section 15 points services that use "Sign in with ChatGPT" to the Sign in with ChatGPT Terms. Nothing about the Codex CLI login on other machines.
- Usage Policies (`openai.com/policies/usage-policies`, effective 20 November 2026), "Providing access to our models": whoever operates "a model-access intermediary platform or other service that enables third parties" to reach OpenAI models "must obtain our prior review and approval". Smith on the account holder's own workstation gives no third party access; a Smith that served other people's logins or lent one login to several people would fall under this sentence and under the ban on sharing credentials.
- Not read: the Business Terms and the Services Agreement, which govern ChatGPT business plans instead of the Terms of Use, the Sign in with ChatGPT Terms, and the page on Codex account auth in CI/CD that the documentation links to. A login on a business plan is also subject to what its workspace administrator allows.

Reading: copying the account holder's own login into a container, with Codex refreshing it there, is the path the Codex documentation itself describes, which is a firmer footing than the claude.ai login has (ADR-0026, section 1). Three things have no text to lean on: several sandboxes holding a copy of one login at once, unattended runs on a ChatGPT login where the documentation recommends an API key, and any use by someone other than the account holder. OpenAI has given no permission for this use in writing.

The operator's stance (21 November 2026): the reading does not change the decision. Smith does what other tools do and only hands the login to the vendor's own harness, and neither Anthropic nor OpenAI has objected to integrations of this kind. The risk stays with whoever signs in.

## Decision

### D1. One profile = one key; route per protocol

Adopted on 27 October 2026 (operator, on the agent's proposal; the reasoning is in the plan, 6.1).

- `Route` gets `profile_id`; the pair (profile, protocol) is unique. A profile of type `api-key` has zero or more routes. The column `auth_profiles.route_id` stays in the schema as a dead stub: migration 0027 copies the existing link into `routes.profile_id`, the code no longer reads it.
- The protocol says whom the route serves: `anthropic-messages` Claude Code, `openai-responses` Codex. `AgentsFor(profile)` is the union of the agents of its routes; for subscriptions and `git-forge` it stays by type.
- The kind projection (the KIND column): `anthropic-gateway` when the profile has only the Anthropic route (today's profiles stay as they are), `openai-gateway` when it has only the OpenAI route, `gateway` when it has both. At launch the kind is the kind of the route used, so the Claude adapter still sees `anthropic-gateway`.
- The resolver picks the profile by agent as today, then the route by the agent's protocol; a profile without a route for that protocol refuses the launch with `PROVIDER_UNSUPPORTED`. The grant per project stays per agent: `project auth allow PROJECT ALIAS` grants to every agent the profile serves, `--agent` narrows. The agent's default profile (ADR-0018 D10) is set per agent the profile serves.
- The model map per protocol: the Anthropic route needs the roles `primary`, `opus`, `sonnet`, `haiku`; the OpenAI route only `primary` (Codex has one model).
- Harness-bound flags stay on the route: `disable_experimental_betas` makes sense only on the Anthropic route, so `auth set --disable-experimental-betas` changes that one.

CLI:

```
smith auth add litellm --type gateway --protocol anthropic-messages --base-url https://litellm.yours --model primary=... opus=... sonnet=... haiku=...
smith auth add litellm --type anthropic-gateway --base-url ...        # the same as above (alias, today's form stays)
smith auth route add litellm openai-responses --base-url https://litellm.yours/v1 --model primary=...
smith auth route set litellm openai-responses --model primary=...
smith auth route remove litellm openai-responses
smith auth check litellm --probe                                     # a row per route
smith auth import litellm                                            # once for both harnesses
```

`--type openai-gateway` is an alias for `--type gateway --protocol openai-responses`. On a terminal `auth add --type gateway` without `--protocol` asks which harnesses the gateway serves and asks for the models per harness from `/v1/models`.

### D2. Credential forms for Codex

- `codex-subscription`: ChatGPT login, a profile without a route, credential form `codex-login`. The login is made on the client as in ADR-0026 D2: a temporary `CODEX_HOME` 0700, `codex login` opens the browser (callback `localhost:1455`), the CLI picks up `auth.json`, sends it to smithd through the control socket and deletes the directory; `--from-host` shares `~/.codex/auth.json` instead, and the host Codex keeps working, because a Codex refresh token is not consumed by its use (spike S5): the login is one, in two places, and `auth remove` revokes it for both. Identity: the account id, e-mail and plan from the tokens' claims (spike S6), recorded as declared by the token (`codex-token`), since Smith does not verify the JWT with OpenAI.

Implemented on 16 November 2026 (`internal/codexauth`, `internal/auth/codexlogin.go`, `cmd/smith/auth_codex.go`): `smith auth add ALIAS --type codex-subscription` (browser login or `--from-host`), `auth import` signs in again and revokes the previous login, `auth check` reads the login, its access token's expiry and the egress hosts, `auth remove` revokes at the issuer.
- OpenAI API key: type `api-key` with an `openai-responses` route. The official API is the route with the base URL `https://api.openai.com/v1`; LiteLLM is the same route with another base URL. There is no separate type for the official API: the protocol and the delivery are the same.
- `AgentsForType` gives `codex` for `codex-subscription`; for `api-key` the routes decide (D1).

### D3. Delivery into the sandbox

- The Codex adapter implements `agent.AuthConsumer` (`EnvConflicts`: `OPENAI_*`, `CODEX_*`, `CODEX_HOME`, `SMITH_OPENAI_KEY`, proxy and CA variables, like the Claude inventory).
- The `openai-responses` route (the official API or a gateway): the key arrives as the variable `SMITH_OPENAI_KEY` in the staged launch environment (the same as `ANTHROPIC_AUTH_TOKEN` for Claude through a gateway), and the argv carries `-c model_provider="smith"`, `-c model_providers.smith.name="Smith gateway"`, `-c model_providers.smith.base_url="<base URL of the route>"`, `-c model_providers.smith.env_key="SMITH_OPENAI_KEY"`, `-c model_providers.smith.wire_api="responses"` and `--model <primary of the route>`. Spike S9 (offline part, 27 October 2026) showed that 0.153.4 starts that way without a login screen and without `auth.json`, and sends a plain `POST /v1/responses` with the bearer from the environment, which is the flow the LiteLLM bridge accepts; the built-in provider with `openai_base_url` works, but first tries Responses over WebSocket, so the custom provider was chosen.
- `codex-subscription` (ChatGPT login): the credential is the file `$CODEX_HOME/auth.json` (0600 in a 0700 directory, written through stdin as in ADR-0026 D4, never through env or argv), because Codex reads the login only from the file (spike S4). `agent.LoginConsumer` stays Claude's (two files, one composed by smithd); Codex implements `agent.CredentialFileConsumer`, which names the one file the launch writes with the stored document as it is. The file is written on every launch, not only the first, so that a new login (`auth import`) arrives on the next start, and taken out when the sandbox launches with another credential. The launch also pins `cli_auth_credentials_store="file"`, since the sandbox has no keyring.
- A headless profile is refused as for Claude: the credential never through `Config.Env`.

Implemented on 13 November 2026 for the `openai-responses` route (`internal/agent/codex/auth.go`): `EnvConflicts` with the inventory above, `AuthEnv` with `SMITH_OPENAI_KEY` for the kind `openai-gateway` only, the provider overrides on every start and resume, `--model` from the route's primary or the sandbox's routed model (`RouteModel`: the primary role is dropped, the map's model passes, anything else is `MODEL_NOT_IN_ROUTE`), and the probe appends `/models` to a base URL that already ends in `/v1`. The M14f integration test launches the pinned Codex that way. Spike S9 online (13 November 2026) ran the pinned 0.164.0 through a LiteLLM gateway: the turn with a tool call, the three model names the probe lists, and a resume; Codex resumes with its configured default model rather than the recorded one, so the resume argv carries `-c model="<model>"`. The ChatGPT login part was implemented on 16 November 2026 after spikes S4 to S7 (`CredentialFile` in `internal/agent/codex/auth.go`, the write in `internal/sandbox/start.go`).

### D4. Refresh of the ChatGPT login (measured on 16 November 2026, proposed: the sandbox refreshes on its own)

The operator's stance (27 October 2026): ideally outside the sandbox (smithd refreshes, the sandbox gets only the access token, as ADR-0026 D3 and D4), inside the sandbox only if that cannot work. Spike S5 (`docs/observations/codex-spike.md`, 16 November 2026) measured: the access token lives ten days and the id token one hour; Codex refreshes on a 401 or five minutes before the access token expires, through `auth.openai.com`; a refresh rotates all three tokens and rewrites `auth.json` (0600, in place); a refresh token is not consumed by its use, so two copies of one login refresh independently and neither kills the other; only a revoke (`codex logout`, `/oauth/revoke`) kills every copy, and within minutes the access token too.

Proposed decision: the sandbox refreshes on its own, as Codex does by itself; smithd does not refresh. The reasons: the sandbox cannot get an access token without the refresh token, because Codex refuses a file without `last_refresh` and would be unable to continue past the first 401; a refresh in smithd would not stop the sandbox from refreshing anyway; and the measurement shows that parallel refreshes do not interfere. smithd keeps the profile's original triple, which stays valid as long as nobody revokes it, delivers it to every new launch, and revokes it on `auth remove`. What smithd cannot see is the refresh token's expiry (none in the file); a sandbox whose refresh fails shows Codex's own login error and the operator re-imports the profile. ADR-0026 D3 and D4 stay as they are for Claude, whose refresh token Anthropic rotates and whose sandbox gets no refresh token.

### D5. Checks and egress

- `smith auth check ALIAS`: locally as today, per route; for `codex-subscription` the token expiry from the JWT `exp` once S6 confirms the shape. `--probe` for the OpenAI route: `GET <base>/models` with the profile's key through smithd's egress identity, the same pattern as for the Anthropic route.
- The hosts a `codex-subscription` sandbox needs (spike S3, 16 November 2026, everything honours `HTTPS_PROXY`): `chatgpt.com` (the Responses backend, the model list, the MCP catalog, the workspace routing discovery a turn starts with), `ab.chatgpt.com` (feature flags), `auth.openai.com` (refresh and revoke) and `*.oaiusercontent.com` (regional content hosts). The template's `api.openai.com` serves the OpenAI API route, not the login. smithd's probe goes through its egress identity, like the gateway probe.
- `auth remove` for `codex-subscription` revokes the login at `auth.openai.com/oauth/revoke` with the refresh token, as `codex logout` does (`revoke.rs` in the Codex sources): it kills the login in every sandbox that holds a copy. The runbook says that a sandbox must never run `codex logout` or `/logout` on a managed login, because that revokes the profile's credential for every sandbox.
- The image carries `codex-code-mode-host` next to `codex` (ADR-0027 amendment of 16 November 2026): with a ChatGPT login Codex turns Code Mode on from the account's flags and runs its shell tool through that host; without it the agent cannot run a command, and no `-c` override turns the mode off.

### D6. Codex through LiteLLM

An `openai-responses` route on the same profile as the Anthropic route (D1), base URL `https://<litellm>/v1`, model `primary` from the LiteLLM list, delivery through the custom provider (D3). Spike S9 online checks a turn with a tool call over the LiteLLM bridge to a Bedrock Claude model and which model names LiteLLM accepts from Codex.

## Consequences

- Positive: one key is one profile, one rotation, one `disable`, one `check`; the model from ADR-0011 D1 returns to the code; Codex enters the same auth flow (grant, binding, staged launch, `auth check`) without a special path.
- Negative: the route becomes an entity with its own subcommands (`auth route`), so the operator has two concepts; migration 0027 and the CLI change are work done once.
- Risks: a resolver that picks the wrong route would give Claude the OpenAI route or the other way round; therefore the protocol is chosen solely by the agent name, and the adapter checks the kind in `AuthEnv` and refuses a foreign one (`PROVIDER_UNSUPPORTED`), as the Claude adapter does today.
- Risks: a ChatGPT login in sandboxes rests on the Codex documentation for copying a login to another machine, not on a permission for unattended or parallel use (Context, terms of use read on 21 November 2026); OpenAI can limit or close an account, and the account holder carries that risk.

## Alternatives considered

- **Two profiles with the same key** (one per protocol): no schema change, but `auth list` shows two things that are one, `disable` of one leaves the other alive, rotation twice gets forgotten. Rejected by the operator on 27 October 2026.
- **The key through the environment (`OPENAI_API_KEY`)**: Codex 0.153.4 does not count it as a login (S4). Rejected.
- **A separate type for the official OpenAI API**: the same protocol and the same delivery as a gateway, the difference is only the base URL. Rejected; ADR-0026 D10 for Anthropic stays independent.

## Out of scope

- Usage overview and account rotation for Codex (ADR-0026 D5 to D8 are for Claude); Codex hooks and plugins from the setup; a per-sandbox policy override for Codex (ADR-0010 addendum); `model_reasoning_effort` as part of the model map.
