# Runbook: auth profiles (import, rotation, disable, revocation, migration)

Date: 6 September 2026 | Relates to `docs/specs/pre-v1-auth/HANDOVER.md` chapters 8, 13, 14 and 19 | The commands are the implementation contract from M8a (AP1-AP4).

Rules that apply in every procedure: a secret never goes as a command argument, into shell history, into `list`/`inspect` output, into the journal or into Docker metadata; local deletion or disable is not revocation at the provider; Smith never restarts the agent on its own.

## 1. Registration and import

```sh
# Claude subscription as a claude.ai login (ADR-0026, default): smith on this machine
# runs `claude auth login --claudeai` in a temporary directory, the login finishes in the
# browser, and smithd verifies the account with Anthropic and from then on refreshes the token itself:
smith auth add claude-work --email name@acme.example
# or take over the login Claude Code already has on this machine (asks before taking over;
# Claude Code here asks for /login after that):
smith auth add claude-work --from-host

# Token from the official `claude setup-token` flow (valid for a year; Smith hands it over as
# CLAUDE_CODE_OAUTH_TOKEN), then a secure import:
smith auth add claude-ci --credential setup-token --account-label ci-account
# or without a terminal:
printf '%s' "$TOKEN" | smith auth add claude-ci --credential setup-token --secret-stdin

# LiteLLM virtual key (not the master key) and the approved endpoint with a role map:
smith auth add litellm-work --type anthropic-gateway --base-url https://llm.company.example \
  --upstream aws-bedrock --model primary=company-sonnet --model opus=company-opus \
  --model sonnet=company-sonnet --model haiku=company-haiku
# on a terminal without --model the command asks the gateway which models the key may use (GET /v1/models through
# smithd's own egress token) and offers a choice per role; --upstream aws-bedrock also turns off
# Claude Code's experimental betas for that route (--keep-experimental-betas keeps them,
# --disable-experimental-betas turns them off for any upstream; later `smith auth set ALIAS ...`)

# The same key for Codex too: a profile is one key, a route per protocol (ADR-0032 D1). Codex speaks
# the Responses API, so its route carries the base URL to which Codex appends /responses and only the primary role:
smith auth route add litellm-work openai-responses --base-url https://llm.company.example/v1 --model primary=company-sonnet
smith auth route set litellm-work openai-responses --model primary=company-opus   # moves the revision: projects approve again
smith auth route remove litellm-work openai-responses                              # the last route stays
# An OpenAI API key for Codex is the same kind of route with the official base URL:
printf '%s' "$OPENAI_KEY" | smith auth add openai-personal --type openai-gateway --base-url https://api.openai.com/v1 --model primary=gpt-5 --secret-stdin

smith auth list
smith auth inspect claude-work
smith auth check litellm-work
smith auth check litellm-work --probe   # the only network call: GET /v1/models with the profile's key
```

`auth check` is a local check (metadata, availability of the secret in the store, shape of the route). There is no network call. For setup-token and gateway, `expiry` is `unknown` because the provider does not expose it. A gateway profile has two more rows: `egress` (whether the allowlist lets through the route's host and port; `auth add` refuses the same thing up front, as for git-forge, and in `egress.mode: public` it is only a warning) and `start-model` (whether `sandbox_defaults.agent_model.claude` and the default models of the projects that grant it are role names or models from the map). With `--probe` (T-0027) smithd calls `GET {base}/v1/models?limit=1000` once with the profile's key as the bearer token, through its own egress token (public mode, port 443; the probe does not reach a private gateway), timeout 3 s, no redirects, and adds the rows `reachable` (DNS, TLS, HTTP), `credential` (200 versus 401 and 403), `models` (every role of the map in the gateway's list, otherwise a WARN with the list) and `start-model` (the same models as above, but against the key's list). The key goes to the gateway and nowhere else; it is not in the log or the output. A daemon without `smith-egress` refuses the probe.

Start model with a gateway profile (T-0024): Claude Code gets the map as `ANTHROPIC_MODEL` and `ANTHROPIC_DEFAULT_{OPUS,SONNET,HAIKU}_MODEL`, and `--model` with a full ID goes to the gateway literally and is stronger than the map. So at a launch through the gateway the start model must be a role name (`opus`, `sonnet`, `haiku`; `primary` is dropped because `ANTHROPIC_MODEL` carries it) or some value from the map. A model from `sandbox_defaults.agent_model` that the map does not know is dropped with a warning in the smithd log, and the agent starts with the route's primary model (`smith inspect` shows it in the `start model` row); `--model` on create, or a project default model that the map does not know, refuses the create or the launch with `MODEL_NOT_IN_ROUTE` and the names that would work. The same project works both with a subscription and with a gateway when its model is a role name: `smith project set NAME --model opus`. `smith project auth explain NAME` warns in advance.

The login (`--credential login`) has a few rules:

- It needs `claude` on the machine where `smith` runs, and a browser; your own `~/.claude` is not touched. The temporary directory (0700) is under `$XDG_RUNTIME_DIR`, and without that variable in the system temporary directory; it is deleted even when you interrupt the login or close the terminal.
- smithd verifies the account through `GET /api/oauth/profile`, under its own egress identity `00000000-0000-4000-8000-000000000003`, only towards `platform.claude.com` and `api.anthropic.com`. Without `smith-egress` (development daemon) the login is refused.
- One account in one organization can have only one live profile; a second attempt says to use `smith auth import`.
- A login lasts about four weeks from the moment of login and refreshing does not move that. `auth inspect` shows the end, and `auth check` warns seven days earlier. Logging in again is `smith auth import claude-work` (same account, same organization).
- `--from-host` takes over the login from `$CLAUDE_CONFIG_DIR` or `~/.claude` under Claude Code's locks (`.oauth_refresh.lock` in the directory and `<directory>.lock` next to it) and smithd refreshes it right away; Claude Code on that machine asks for `/login` after that.
- smithd refreshes the access token itself about 15 minutes before it expires (it lasts 8 h) and writes it right away into every sandbox whose agent runs with that login. The agent gets only the access token in `$CLAUDE_CONFIG_DIR/.credentials.json` (0600) and the `oauthAccount` block in `.claude.json`, never the refresh token or `CLAUDE_CODE_OAUTH_TOKEN`. Every 10 minutes smithd checks that the file in the sandbox is current and puts it back if it is missing (for example after `/logout` in the sandbox).
- A turn that coincides with a refresh can fail once with "OAuth token revoked"; the next prompt works.
- When Anthropic refuses the refresh token (`invalid_grant`), the profile is quarantined: `auth list` says `QUARANTINED`, `auth check` gives `FAIL`, and the only remedy is `smith auth import`. smithd retries other refresh errors every two minutes.
- If smithd is not running, the sandbox works until the access token expires (at most 8 h), then gets 401 until smithd comes back.
- Usage is shown by `smith usage` (`--watch` to refresh every 30 s): the session window (5 h), the week and the weeks of individual models, with the reset and the `ahead of pace` label when weekly usage runs ahead of an even pace. smithd reads `/api/oauth/usage` itself, every 5 minutes while some agent runs with the login and every 10 minutes otherwise, and in between takes the windows the sandbox statusline reports; after a 429 it slows down. The command only asks smithd.
- The agent in the sandbox reports the end of a turn, the conversation it is in and the statusline to smithd through hooks and a statusline that Smith puts into the settings snapshot (`~/.smith/bin/smith-event`, over `events.smith.internal` through the egress proxy). When a turn stops at a limit (`StopFailure` with `rate_limit`), `smith usage` and `smith inspect` show the sandbox as stopped until the reset, and the next normal end of a turn clears that. The operator's statusline from the setup still works: Smith's runs it with the same input. A statusline change during the session (`/statusline` or `settings.json`) applies only after `smith agent resume`, because Smith's statusline from the snapshot takes precedence.
- In the last hour before expiry smithd refreshes the token when all agents on the login are between turns, so that no turn fails; 15 minutes before expiry it refreshes in any case.
- Tokens over time are shown by `smith usage --history` (`--since 24h`, `7d` or `30d`, default `7d`; `--by profile|project|model|sandbox`, default `profile`), for every profile type. The numbers are sent by Claude Code's OpenTelemetry export from every sandbox behind `smith-egress` to `otel.smith.internal:4318`; smithd knows the sandbox from the proxy token. For a subscription tokens are shown, without dollars; for a gateway profile the `COST` column gives an estimate. Minute buckets are kept for 30 days, then summed per day. If the sandbox environment, the setup secrets or the user `settings.json` already have `CLAUDE_CODE_ENABLE_TELEMETRY`, `OTEL_METRICS_EXPORTER` or `OTEL_EXPORTER_OTLP_*`, Smith does not add its export and there is no history for that sandbox (the warning is in the smithd log). The repository's `.claude/settings*.json` does not count, because Claude Code ignores the exporter variables there.

## 2. Grant per project

```sh
smith project add company-product
smith project auth allow company-product claude-work       # first grant for claude: becomes the default on its own
smith project auth allow company-product litellm-work      # second grant; with --default it would become the default
smith project auth apply company-product --file /path/to/repo/.smith.yaml   # optional, the repo only narrows
smith project auth explain company-product
smith create task-a --project company-product --agent claude
smith start task-a
```

The profile is the second positional argument (`--profile` does not exist). The agent is derived from the profile: `claude-subscription` serves `claude`, a gateway serves the agent of each of its routes (a profile with an `anthropic-messages` and an `openai-responses` route is granted to both `claude` and `codex` at once, ADR-0032), `git-forge` is granted to the whole sandbox (agent `*`); `--agent` narrows the grant to one agent and is refused for `git-forge`. The first grant for an agent becomes the default without `--default` (the command prints `made the project default for claude`); `--default` moves the default to another granted profile; a repeated `allow` of the same profile approves a new metadata revision and keeps the default. `revoke PROJECT PROFILE` removes the grant; if the default was removed and exactly one grant for that agent remains, it becomes the default and the command prints that.

A sandbox without a registered project gets a runtime, but an agent that uses a credential does not start (`AUTH_PROFILE_REQUIRED`); the global default (`smith auth default set claude --profile X`) applies only where the project allows it.

The global default is usually not set by hand (ADR-0018 D10): the first profile `auth add` creates for an agent becomes its global default and the command prints that (`claude-work: made the global default for claude (first profile for the agent)`). Later profiles do not move it, except with `smith auth add ALIAS --set-default`. `git-forge` has no default and refuses `--set-default`.

## 3. Rotation (rotate)

Symptoms: `auth check` reports `AUTH_SECRET_UNAVAILABLE`, or the token expired or was revoked at the provider (the agent reports an auth error).

```sh
printf '%s' "$NEW_TOKEN" | smith auth import claude-ci --secret-stdin   # setup-token or gateway
smith auth import claude-work                                            # login: a new login in the browser
```

For a profile with a login, `import` does not accept a pasted token: it starts a new login (`--email` and `--sso` as with `add`), and the new login must be of the same account in the same organization. smithd writes it right away into the sandboxes that run with the profile, then revokes the previous login; the agents are not restarted. This is also the monthly step when the login nears its end, and the only way out of quarantine.

Import raises the secret generation; the output says how many active executions still run with the old generation. They are not restarted automatically: for each sandbox `smith agent stop NAME` then `smith agent resume NAME` when convenient.

## 4. Disable and remove

```sh
smith auth disable claude-work     # new launches refused (AUTH_PROFILE_DISABLED), active agents keep running
smith auth enable claude-work
smith auth remove claude-work      # refuses while grants, bindings or a default exist
smith auth remove claude-work --force
```

`remove` deletes the secret locally and leaves a tombstone; a re-created alias gets a new ID and does not inherit grants. For a profile with a login, `remove` first revokes the login at Anthropic; if that fails, it reports it and removes the profile anyway. For other types neither disable nor remove revokes anything at Anthropic or LiteLLM.

## 5. Lost or compromised token

1. `smith auth disable ALIAS` (blocks new launches).
2. `smith auth inspect ALIAS` and `smith list` (AUTH column) show the affected sandboxes.
3. `smith agent stop NAME` for each affected sandbox (explicitly; Smith does not stop it on its own).
4. Revocation or rotation at the provider (Claude account, LiteLLM admin).
5. `smith auth import ALIAS --secret-stdin` with the new token, `smith auth enable ALIAS`.
6. `smith agent resume NAME` per sandbox.

No claim is made that the old secret is gone from process memory, snapshots or earlier backups.

## 6. Manual profile change (switch)

```sh
smith agent switch task-a --auth-profile litellm-work --dry-run
smith agent switch task-a --auth-profile litellm-work
smith agent switch task-a --default
smith --remote home agent switch task-a --auth-profile litellm-work
```

States: RUNNING with an active agent -> controlled stop then resume of the same conversation; RUNNING with a stopped agent -> only the binding (`--resume` starts it); STOPPED -> binding for the next start; PAUSED -> refused, first `smith unpause`; FAILED or an unclear state -> `RECOVERY_REQUIRED`, see section 8. A busy agent without `--force` gives `AGENT_BUSY` and stays untouched.

## 7. Legacy sandboxes without a binding (`legacy-unmanaged`)

`smith list` shows `unconfigured` in the AUTH column, `smith doctor --auth` reports them as WARN. Adoption is explicit:

```sh
smith agent stop legacy                                   # if the agent is running
smith agent switch legacy --auth-profile claude-work      # the project must have a grant
smith agent resume legacy
```

Sandboxes created before ADR-0010 do not exist on this host (no real Claude sandbox was started before the wrapper), so there is no cold migration because of a token in `Config.Env`. If such a sandbox ever shows up: `smith stop`, backup, recreate through `smith start` (volumes and identities stay), a recommendation for upstream rotation.

## 8. Failed switch, daemon crash, recovery

- Preflight failed (`AUTH_POLICY_DENIED`, `AUTH_SECRET_UNAVAILABLE`, `AUTH_CONFIG_CONFLICT`): the old agent keeps running, nothing changed.
- The target launch failed after the stop (`SWITCH_FAILED`): runtime RUNNING, agent FAILED, conversation and native ID untouched; `smith agent resume NAME` with the previous profile (`--auth-profile`) or another approved one.
- Daemon restarted in the middle of a launch: `Reconcile` marks the execution `RECOVERY_REQUIRED` if the agent is running (it cannot be attributed to the launch) or `FAILED` if it is not; `smith doctor --auth` reports that as FAIL; `smith agent stop NAME` then `smith agent resume NAME` records fresh evidence.
- Settings conflict (`AUTH_CONFIG_CONFLICT`): the message names the file and the key (`/workspace/.claude/settings.json: apiKeyHelper`, `env.ANTHROPIC_BASE_URL`); remove the key from the file, there is no flag to bypass it.

## 9. Secret store

File backend: `<state_dir>/secrets`, directory 0700 and files 0600 owned by the daemon account (`auth.secret_store: file`, optionally `auth.secret_dir`). This is access control, not encryption; `smith doctor --auth` reports FAIL when the directory has a wider mode, a different owner, or when a file's generation does not match the profile. The directory is excluded from export and backup (M9).

## 10. Gateway problems

`GATEWAY_UNREACHABLE`, TLS or DNS errors show in the agent panel; Smith does not change the profile on its own (no fallback on 429). Check from the sandbox: `smith ssh NAME` then `curl -I https://llm.company.example/`; `localhost` in the container is not the host. A private gateway goes into the egress allowlist as an entry with `allow_private: true` only for that host and port (ADR-0009).

The image's managed file (`/etc/claude-code/managed-settings.json`, the drop-in files `managed-settings.d/*.json`, `managed-mcp.json`) stands above every other settings source, even above Smith's `--settings` snapshot. So the managed launch reads it before starting (T-0026) and refuses the launch with `AUTH_CONFIG_CONFLICT` when one of those files carries a key that would override what smithd pins: helper commands and a forced login (`apiKeyHelper`, `forceLoginMethod`, `forceLoginOrgUUID`), variables from the inventory (`ANTHROPIC_*`, proxy, TLS), the locks `allowManagedHooksOnly`, `allowManagedPermissionRulesOnly`, `disableAllHooks`, `allowedProviders`, or `permissions.defaultMode` different from the pin, or `permissions.disableBypassPermissionsMode` when the mode is `bypassPermissions`. The message names the file and the key; the remedy is an image rebuild from the repository or removing the drop-in file, because Smith's file is only `skipDangerousModePermissionPrompt` and `DISABLE_*` variables. A present `managed-mcp.json` is not an error: `smith inspect` shows it in the `managed file` row, because it only adds MCP servers next to the ones from the setup.

`400 Extra inputs are not permitted` on the first prompt through a gateway in front of Bedrock: Claude Code sends the full set of beta headers and fields to `ANTHROPIC_BASE_URL` (context management, `strict` and `defer_loading` on tools, `output_config.format`, `task_budget`, MCP tool search), and Bedrock refuses what the gateway does not bridge. The remedy is `CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1`, which Smith sets at every launch when the route says so: `--upstream aws-bedrock` at `auth add` turns it on by default, `smith auth set ALIAS --disable-experimental-betas` afterwards, `--keep-experimental-betas` reverts it; the `experimental betas` row of `smith auth inspect ALIAS` shows the state. The name is in the inventory, so the sandbox cannot set it itself. Grants stay: what changes is what the agent sends, not whom it trusts.

`403 team not allowed to access model ... Tried to access X` on the first prompt, which Claude Code shows with the prefix `Please run /login`, is not a credential problem: the gateway does not know the model `X`. Until 25 October 2026 this could have been the start model from the configuration, the project or `--model` that bypassed the map; now the launch drops or refuses such a model (`MODEL_NOT_IN_ROUTE`, section 1). If it still shows, the model was changed manually in the session (`/model`) to a name the map does not have, or the profile's map differs from what the key may use: `smith auth inspect ALIAS` shows the map, and the gateway administrator the key's list.

## 11. Git token for the sandbox (`git-forge`, ADR-0015)

A profile type for `git push` and `gh` from the sandbox; the same secret store and the same grants as the other profiles, just a different consumer. The grant is for the whole sandbox, without `--agent`.

```sh
# 1. Profile for the whole account: the command prints (and in a terminal opens) the GitHub page for a fine-grained token with
#    a prefilled name, expiry and permissions; you choose the token's scope on the form, and GitHub defaults to
#    "All repositories" there, so such a token covers the whole account (or the organization chosen as resource owner).
#    Smith only checks that the token authenticates (GET /user), prints the login and the expiry GitHub reports, then saves;
#    inspect and check for such a profile say "scope as chosen on the form, by default all repositories".
smith auth add gh-work --type git-forge                      # --host github is the default; --host gitlab for GitLab
smith auth inspect gh-work           # host, forge, repositories (can be empty), permissions, expiry
smith auth check gh-work             # expiry (WARN under 30 days), host on the egress allowlist; no network

# 1b. The same, but with the repositories the token must reach: the listed ones are printed for the form (and into its
#     description) and each is checked for push after entry; if one has no access, the profile is not saved. The resource
#     owner (target_name) is derived from the URLs; several owners = one profile per owner.
smith auth add gh-work --type git-forge --repos-from-path ~/Projects/acme --expires-in 365
smith auth add gh-work --type git-forge --repo git@github.com:acme/api.git --repo https://github.com/acme/web --no-open

# 2. Grant to the project, then the sandbox: the token is staged in /run/smith-git/credential (root:dev 0640, tmpfs)
#    before the clone and before the agent; git reads it through smith-git-credential, gh through the ~/.local/bin/gh shim.
smith project auth allow acme-platform gh-work
smith create task-42 --project acme-platform --agent claude --task-file ./task.md --start

# 3. Rotation: the same URL from the saved metadata, a new token, a new check; running sandboxes
#    get the new file without a restart. disable removes the file from live sandboxes, enable puts it back.
smith auth import gh-work --expires-in 365

# 4. Git identity (ADR-0021): the name and email under which the sandbox commits in repositories on the profile's
#    host. auth add asks for it on the terminal (the suggestion is your git identity) or takes it through
#    --git-name and --git-email; an existing profile changes it like this, and running sandboxes get it right away.
smith auth set gh-work --git-name "Alice Jones" --git-email alice.jones@acme.example
smith auth set gh-work --no-git-identity

# 5. Commit signing (ADR-0035): a GitHub or GitLab profile gets an SSH signing key at auth add (--no-signing skips it).
#    The key is staged in /run/smith-git/signing/HOST.key (root:dev 0640, tmpfs) at every start, with the git
#    configuration that signs with it next to it, and git signs commits and tags in the repositories whose remote
#    is on the profile's host. A tag there takes a message (`git tag NAME -m MESSAGE`; `git tag --no-sign NAME`
#    makes a lightweight one), and the agent is told so at its launch. inspect shows the state per host.
smith auth signing-key gh-work           # the public key, to add to the account by hand when the token could not
smith auth check gh-work                 # signing, signing-registered, signing-identity
smith inspect task-42                    # commit signing on github.com: signed, ssh key SHA256:... (profile gh-work)
smith auth set gh-work --no-signing      # remove the key; running sandboxes stop signing at once
smith auth set gh-work --signing         # make a new one; it is registered at the next auth import, or by hand
```

A commit shows as "Verified" on the forge when the key is on the account (`smith auth check` says whether Smith registered it) and the committer email, the profile's git identity, is a verified email of that account. `smith inspect` says `not staged` when the profile has a key and the running sandbox does not hold it: the smithd log says why, and the usual reason is an image built before commit signing: rebuild the image and run `smith upgrade NAME`; until then the sandbox commits unsigned. In the sandbox `git config --global commit.gpgsign false` turns signing off, and `git log --show-signature` verifies the sandbox's own signatures when the profile has a git identity. `smith project auth revoke` takes the token and the key out of the project's running sandboxes at once.

The profile's identity applies to repositories whose remote is on the profile's host (`https://github.com/...`, `git@github.com:...`). Other repositories, and a folder without git, get the identity that all git-forge profiles of the project share, otherwise yours (`git config user.name` and `user.email` in the bound folder, which `smith create` and `smith up` send), otherwise none, and then the agent asks. In the sandbox smithd writes it into `~/.config/git/config` at every start; `~/.gitconfig` and the repository config are stronger and smith does not touch them, and an identity set only in the local checkout carries over with `smith up`.

What applies and what does not: `--allow-workflows` adds `workflows=write` (off by default; `auth.git_forge.allow_workflows: true` in `config.yaml` changes the default), and a project with `--requires-workflows` refuses a grant of a profile without that permission. GitLab has no equivalent, so the flag has no effect there; the protection there is protected branches and variables. `--host` takes `github`, `gitlab` or the host of a self-hosted instance; without it the host is taken from the `--repo` URLs, otherwise `github.com`. `--no-open` prevents opening the form (it opens only in an interactive terminal, for GitHub and GitLab, when `xdg-open` is on the PATH). `--forge` and `--username` are needed only for self-hosted and generic servers. The path from `--repos-from-path` is used only to find clones, nothing else is derived from it. The token is never in argv, in `Config.Env`, in the journal or in the agent's environment; the helper answers only for the profile's host. If `auth add` says `ENDPOINT_NOT_APPROVED`, the host is not on the egress allowlist and the message gives the exact line to add (watch out for finding #74 when applying it).

## 12. Account rotation between logins (ADR-0026 D8)

Do not mix this up with section 3: there the credential of one profile changes, while here smithd itself moves the agent from one claude.ai login to another when the first one fills up.

Rotation is off unless you turn it on for a project (or for one sandbox); it then runs over the `login` profiles with a grant for the project. A project with one login has nowhere to rotate to.

> **Warning.** Account rotation is in a gray zone of Anthropic's terms of use: it moves an agent between claude.ai logins without a person in between, and Anthropic can limit or close an account for it. Smith leaves it off and warns when you turn it on; you use it at your own risk.

```sh
smith project auth allow my-project personal
smith project auth allow my-project second
smith project auth allow my-project third
smith project set my-project --rotation on     # prints the warning above
smith project show my-project          # rotation: on (strategy best, automatic continue on); rotation pool: personal, second, third
```

- When the sandbox's login passes 90% of the session or the week (or the week of the model the agent works on), smithd restarts the agent at the end of the next turn with `--resume` on the login with the most room. The conversation goes on, and the next request is more expensive, because the cache does not carry over.
- A turn that stops at a limit (`StopFailure` with `rate_limit`) is moved at once and continues with the message "The previous turn stopped at a usage limit before it finished. Continue the task where you left off." After a `/clear` or a `/resume` to another conversation there is nothing to continue: the agent moves without a message.
- When all logins are full, the sandbox waits for the first reset and continues, on the same login too if that one comes back first. `smith usage` and `smith inspect` show which login and until when.
- Three "continue" messages in a row that hit the limit again stop rotation for that sandbox, until one turn ends normally.
- Rotation touches the agent only between turns: the agent's last hook event is the end of a turn. After a smithd restart this is known only from the next event, so a sandbox that stopped at a limit before the restart waits for the agent to report something again (or for your prompt).
- Numbers from the statusline can trigger a preventive move, but never a forced one: that needs smithd's reading or the agent's own `StopFailure`.
- When a move fails, smithd returns the agent to the previous account and does not touch the sandbox for 10 minutes; `smith inspect N` shows `last move failed`.

Settings, from the narrowest:

```sh
smith agent rotation 2 off                                  # this sandbox does not rotate (for example interactive work)
smith agent rotation 2 project                              # the project setting applies again
smith up --rotation on "long task"                          # the new sandbox rotates even when the project does not
smith project set my-project --rotation off                 # the project does not rotate (the default)
smith project set my-project --rotation-strategy consume-first   # first the login whose week resets earliest
smith project set my-project --auto-continue off            # rotates, but does not continue an interrupted turn
smith auth set third --rotation off                         # rotation never moves the agent to third; an agent already on it leaves when it fills up; the grant stays
```

Overview: `smith inspect N` (`rotation`, `last move`, `waiting`, `automatic continue`, `rotation stopped`, `last move failed`), `smith project show NAME` (pool), `smith usage` (a sandbox that waits for a reset or has stopped). In the smithd log: `rotation moved the agent`, `every account of the project is at its limit; waiting`, `rotation stopped for the sandbox`, `rotation could not move the agent`.

## 13. Codex through a gateway or the OpenAI API (ADR-0032)

Codex takes the same profiles as Claude Code, through the `openai-responses` route: the OpenAI API itself (`--type openai-gateway --base-url https://api.openai.com/v1`) or a gateway that speaks the Responses API (LiteLLM: `smith auth route add ALIAS openai-responses` on the profile that already serves Claude Code, section 1). The route maps one model, `primary`. A Codex sandbox needs a granted profile like a Claude Code one (`AUTH_PROFILE_REQUIRED` without one, section 2), and the interactive profile: the credential is staged as a file, never passed through the container environment.

What the launch does: the key reaches Codex only as `SMITH_OPENAI_KEY` in the agent's environment, and the argv carries the route as a custom model provider (`-c model_provider="smith"`, `model_providers.smith.base_url`, `env_key`, `wire_api="responses"`) plus `--model` with the route's primary; a resume carries the same model as `-c model="..."`, because Codex would otherwise continue the conversation with its own default model. `auth.json` is not written; `codex login status` in the sandbox says "Not logged in", which is expected. The approved sandbox environment may not carry `OPENAI_*`, `CODEX_*`, `SMITH_OPENAI_KEY`, proxy or TLS variables: the launch refuses them with `AUTH_CONFIG_CONFLICT`.

Start model: the route's primary, or the sandbox's model when it is the model the route maps; a role name other than `primary` or a model outside the map is refused (`MODEL_NOT_IN_ROUTE`) when it came from the request or the project, and dropped for the primary with a warning when it came from the configuration (section 1, T-0024).

`smith auth check ALIAS --probe` asks the route for its model list at `<base URL>/models` (the base URL already ends in `/v1`). "Model metadata for `<model>` not found. Defaulting to fallback metadata" in Codex's panel is a warning about an unknown model name on a gateway, not an error.

Verified on 13 November 2026 against a LiteLLM in front of Bedrock Claude models (spike S9 in `docs/observations/codex-spike.md`): a turn with a tool call, a resume, and the model names as the gateway lists them (`claude-sonnet-5.5` and the like, what `--probe` shows); a name the gateway does not know gets 403 and Codex fails the turn after five retries. A sandbox reaches the gateway only when the egress admits its host: `smith auth check ALIAS --probe` says when the host is missing from the allowlist, and until it is added only a sandbox created with `--egress public` reaches it.

A ChatGPT subscription is a `codex-subscription` profile: `smith auth add ALIAS --type codex-subscription` runs `codex login` on your machine in a private, temporary `CODEX_HOME` (the browser opens; your own Codex login stays untouched) and stores the login file; `--from-host` shares the login Codex already holds in `~/.codex/auth.json` instead, after asking, and Codex on your machine keeps working. The profile serves `codex`; grant it like any other (section 2). The launch writes the file as `/home/dev/.codex/auth.json` (0600) before every start, so a new login from `smith auth import ALIAS` arrives at the next start; Codex refreshes the tokens in the sandbox on its own (the access token lives ten days), smithd keeps its copy, which stays valid until a revoke. `smith auth check ALIAS` names the account the tokens declare (Smith does not verify it with OpenAI), when the stored access token ends, and whether the egress allowlist admits `chatgpt.com`, `ab.chatgpt.com`, `auth.openai.com` and `*.oaiusercontent.com` (ports 443), which a Codex sandbox needs; until they are on the allowlist only a sandbox created with `--egress public` reaches ChatGPT.

Never run `codex logout` (or `/logout` in the TUI) in a sandbox on a managed login: it revokes the refresh token at OpenAI for every copy of the login, the profile's and the host's included, and within minutes the access token stops working too. `smith auth remove ALIAS` does that revoke on purpose; `smith auth import ALIAS` revokes the previous login after the new one is stored, so sandboxes that ran on it need `smith agent resume`. An API key is not a `codex-subscription`: it is an `openai-gateway` profile (above).
