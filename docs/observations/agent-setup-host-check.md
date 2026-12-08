# Agent setup check on the reference host before the merge into `main` (SET20, SET21)

Date: 11 October 2026 | Relates to ADR-0025, the plan `docs/plans-and-decisions/2026-10-11-agent-setup-implementation.md` (section 9) and the runbook `docs/runbooks/agent-setup.md`

The operator's check before the branch `feat/agent-setup` was merged into `main`: installing the build from the branch on the reference host, SET21 (the real Atlassian MCP through the Smith gateway) and SET20 (a real interactive session sees a skill from the setup and a new revision without a restart). The steps say what to run and what to expect; the outcome of each step is in the records (sections 7 and 8.4).

Facts of the live check, 11 October 2026, without a login: `https://mcp.atlassian.com/v1/mcp/authv2` (the path you use on the host) has protected resource metadata; the authorization server is `https://auth.atlassian.com/<id>`, with dynamic client registration and scopes from `read:me` to `write:all:twg`. Smith's discovery passes on that path. The old path `https://mcp.atlassian.com/v1/mcp` does not have that metadata, and its authorization server is `mcp.atlassian.com` itself; that is the fallback variant from section 3.8.

```mermaid
flowchart LR
    B["1. build from the branch"] --> I["1. install on the reference host"]
    I --> IMG["1.5 image with Herdr 0.9.3"]
    IMG --> P["2. trial setup and login"]
    P --> S["2. sandbox trial-setup"]
    S --> T21["3. SET21 Atlassian through the gateway"]
    S --> T20["4. SET20 skill without a restart"]
    T21 --> R["3.7 refresh after an hour"]
    R --> C["5. cleanup"]
    T20 --> C
```

## 0. Before you start

- All commands are for a terminal on the reference host, as you (not root), except those with `sudo`.
- The Atlassian login opens a browser. If you work over SSH from another device, open the browser anywhere and paste the address where it stops (it starts with `http://127.0.0.1:...`, the page will not load) into the terminal where `smith setup oauth login` is waiting.
- You need a second terminal on the reference host while you are in the sandbox (`smith attach` takes the first one).

## 1. Build from the branch and install

### 1.1 State before the install

```sh
smith version
smith list
```

Before the install there are no sandboxes (all were deleted before the new image), and `smith doctor` reports `FAIL Herdr client`: the installed build reads its lock from `/etc/smith/images`, with pin 0.8.2, and the client is 0.9.3. After the install that finding goes away.

What the install changes on the host:

- The registry moves from schema 14 to 18. Before the migration `smithd` itself makes a copy `/var/lib/smith/registry.sqlite.bak-14-18`; that is the way back (section 6).
- Migration 0017 drops the ACP-1.0 tables (`smith agent-config`). Existing sandboxes have no ACP configuration from the next start on; they get an agent setup only with `smith setup bind`.
- `smith-egress` gets a route for `mcp.smith.internal`, and `smithd` the gateway socket `/run/smith/egress-tokens/mcp-gateway.sock`.
- The branch carries `main` with the Herdr pin 0.9.3, but the image tag stays `smith-runtime:ubuntu-26.04-v1`. `install` only checks whether an image with that tag exists, so it skips it, and the existing image has Herdr 0.8.2. The new image is therefore built by hand, in section 1.5.

### 1.2 Build

```sh
cd <checkout of the branch>
git status --short          # empty: the build must be from a commit, otherwise the version carries -dirty
git log --oneline -1        # the last commit of the feat/agent-setup branch
mise exec -- task build     # static binaries of all cmd/* in bin/
./bin/smith version         # v0.1.0-...-g<branch hash>
```

### 1.3 Install

```sh
./bin/smith install
```

`install` as the operator: shows the plan and the hash, asks `Apply this plan now? ... [y/N]`, and on `y` runs `sudo` with the same binary (asks for the password). The `binaries` step copies the new files to `/usr/local/bin`, the `services` step restarts `smithd` and `smith-egress`. The client step and the image are skipped because they are already done, and `doctor` runs at the end. Do not run `sudo smith install` directly: `sudo smith` finds `/usr/local/bin/smith`, that is, the old build (finding #39).

Before `y`, look at the step `Install Smith binaries [binaries]`: every `install -C` line must copy from the `bin/` of the checkout that was just built. The first attempt on 11 October copied from the `bin/` of another checkout, the directory of the previous install, where the old build is: only the lock changed, and the old `smithd` stayed. Fixed on the branch (a plan from a source tree takes that tree's binaries, as well as its lock).

### 1.4 Install check

```sh
smith version                                    # the same hash as ./bin/smith version
/usr/local/bin/smith-egress -version
systemctl status smithd smith-egress --no-pager | grep -E "Active|Main PID"
sudo ls -l /var/lib/smith/registry.sqlite.bak-14-18
sudo ls -l /run/smith/egress-tokens/
smith doctor
smith setup list
```

Expected:

- `egress-tokens/` has `srw-rw---- smith-runtime smith-egress ... mcp-gateway.sock` and the token file `00000000-0000-4000-8000-000000000001` (the gateway's own egress token).
- `smith doctor` without `fail`: `Herdr client` is now `pass`, because the 0.9.3 client matches the new pin. `Image lock` stays `warn` (the helpers are not pinned).
- `smith setup list` works and says there are no setups.

### 1.5 Image with Herdr 0.9.3

Done on 11 October: the image `smith-runtime:ubuntu-26.04-v1` with Herdr 0.9.3 (Claude Code 2.1.296 and Codex 0.153.4 unchanged) is in the Docker of the `smith-runtime` account. The commands below stay for repeating it; after the install the second one is enough, as a check.

Second round, 11 October, after merging `main` with findings #91 and #92: `smith-session-init` with umask 022 and `managed-settings.json` without error reports, `/feedback` and the survey. Before the build delete `bin/linux-amd64`: `smith-imagebuild` takes the helpers from there as soon as all four are present, and does not compile them again when the source has changed (the first attempt of the second round got the old `smith-session-init` that way). Since T-0004 (22 October 2026) `smith-imagebuild` from a source tree compiles the helpers at every build, so the deletion is no longer needed; the commands below record the state at the time.

```sh
rm -r bin/linux-amd64
mise exec -- ./bin/smith-imagebuild --allow-unpinned-helpers interactive
```

```sh
cd <checkout of the branch>
mise exec -- ./bin/smith-imagebuild --allow-unpinned-helpers interactive
docker -H unix:///run/user/1000/docker.sock run --rm --network none --entrypoint /usr/local/bin/herdr smith-runtime:ubuntu-26.04-v1 --version
smith image import smith-runtime:ubuntu-26.04-v1 --from-docker unix:///run/user/1000/docker.sock
```

- `smith-imagebuild ... interactive` builds the interactive recipe from `images/interactive` following the branch's lock file, in your rootless Docker, under the tag from the lock. `mise exec --` provides Go with the pinned version, because the build compiles the helper binaries if they are not in `bin/linux-amd64`. `--allow-unpinned-helpers` is needed because `components.smith-helpers` is not pinned (a dev build; the image gets a label saying so). End of the output: `built smith-runtime:ubuntu-26.04-v1 as sha256:...`.
- `docker ... run ... --version` runs only `herdr` from the new image, without network, and deletes the container. Expected: `herdr 0.9.3`.
- `smith image import REF --from-docker ENDPOINT` moves the image from your Docker into the Docker of the `smith-runtime` account through the control channel (the hash is given, smithd checks it before loading).

New sandboxes get the new image. Existing ones stay on the digest they were created with (Herdr 0.8.2); `smith attach` to them falls back to `ssh -tt` with a note about the version difference. `smith upgrade NAME` moves them to the new image, which is not part of this check.

## 2. Shared preparation: trial setup and sandbox

The trial setup `trial` holds only the trial skill and Atlassian; your real setup is not touched.

### 2.1 Files on the host

```sh
mkdir -p ~/smith-setup-trial/skills/smith-trial ~/.config/smith/setups
cat > ~/smith-setup-trial/skills/smith-trial/SKILL.md <<'EOF'
---
name: smith-trial
description: Smith probe skill. Use only when the user types /smith-trial or asks for the Smith probe word.
---
Reply with exactly this one line and nothing else: SMITH-TRIAL-V1
EOF
cat > ~/.config/smith/setups/trial.yaml <<'EOF'
schema_version: 1
kind: AgentSetup
name: trial
mode: sync
claude:
  skills: [~/smith-setup-trial/skills]
oauth_mcp:
  atlassian:
    url: https://mcp.atlassian.com/v1/mcp/authv2
    tools: [atlassianUserInfo, getAccessibleAtlassianResources, getJiraIssue, searchJiraIssuesUsingJql]
EOF
```

`tools` is an allowlist: the agent sees and may call only these four tools (all four only read).

### 2.2 Publish

```sh
smith setup push trial
```

The first push shows what leaves the device and asks. Expected in the preview: `setup trial (sync): 2 files` (the skill and `mcp.json`), the row `claude: 1 skill`, the row `mcp: atlassian` and the row `oauth mcp: atlassian (through smithd's gateway; grant with smith setup oauth login)`. Answer `y`.

```sh
smith setup show trial
```

### 2.3 Atlassian login

```sh
smith setup oauth login trial atlassian --scope "read:me read:account offline_access read:jira-work"
```

- The CLI prints the login address, says `scope asked for: read:me read:account offline_access read:jira-work` and opens the browser (if the reference host has a screen).
- In the browser: the Atlassian consent for the client "Smith (setup trial, atlassian)". Choose the site (acme) and approve.
- Expected in the terminal: `granted setup trial access to atlassian`, `access token valid until <time>` and `smithd refreshes it`. If it says instead that the server did not issue a refresh token, `offline_access` did not go through; record that.

```sh
smith setup oauth list
```

Expected: the row `trial  atlassian  active  <time>  https://mcp.atlassian.com/v1/mcp/authv2`. Record `TOKEN UNTIL`: you need it in 3.7.

### 2.4 Sandbox

```sh
smith create trial-setup --project smith-test --agent claude --setup trial --start
smith inspect trial-setup | grep -E "^ *(id|network|agent setup)"
smith attach trial-setup --on-mismatch fail
```

`inspect` should say `agent setup` with `trial` (source `flag`) and `network` with `restricted-egress`. `--on-mismatch fail` refuses the attach if Herdr in the sandbox differs from yours, instead of silently falling back to `ssh -tt`. That is how you check that the sandbox runs on the new image (section 1.5); later you just type `smith attach`. Record the `id`: the proxy audit names the sandbox by it (3.5). `attach` opens Herdr with Claude. The next steps are typed in that Claude session, except where it says "second terminal".

## 3. SET21: the real Atlassian MCP through the gateway

### 3.1 The server is connected and sees only the allowed tools

In the Claude session:

```text
/mcp
```

Expected: the server `atlassian` is `connected`. Open it and look at the tools: exactly `atlassianUserInfo`, `getAccessibleAtlassianResources`, `getJiraIssue` and `searchJiraIssuesUsingJql`. No `create...`, `edit...` or `addComment...`. If the server is `failed`, go to 3.8.

### 3.2 A call with your identity

In the Claude session:

```text
Call atlassianUserInfo and tell me only the name and email of the account.
```

Expected: your Atlassian account. Then, with the key of some ticket that exists:

```text
Find the cloudId for acme.atlassian.net with getAccessibleAtlassianResources, then read PROJ-1 with getJiraIssue and tell me only the title and status.
```

### 3.3 The gateway refuses a tool outside the allowlist

Claude does not see `createJiraIssue`, so it cannot even offer it. A direct call outside the list is checked by the gateway itself: let Claude run the command from its environment (`SMITH_MCP_TOKEN` is in it). The arguments are empty, so even if the request went through, it would not create a ticket.

```text
Run exactly this command and show me the whole output:
curl -s -X POST http://mcp.smith.internal/atlassian -H "Authorization: Bearer $SMITH_MCP_TOKEN" -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' -d '{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"createJiraIssue","arguments":{}}}'
```

Expected: `{"error":{"code":-32003,"message":"the setup trial does not allow the tool createJiraIssue of MCP server atlassian"},"id":7,"jsonrpc":"2.0"}`.

If the output says `the gateway token does not belong to this sandbox`, Claude's Bash did not inherit `SMITH_MCP_TOKEN` from the agent's environment; then let it run the same command with `T=$(for p in $(pgrep -f claude); do tr '\0' '\n' < /proc/$p/environ 2>/dev/null | sed -n 's/^SMITH_MCP_TOKEN=//p'; done | head -1)` in front and `$T` instead of `$SMITH_MCP_TOKEN`, and record that it went that way.

### 3.4 The Atlassian token is not in the sandbox

```text
Run: env | grep -oE '^[A-Z_]*(TOKEN|SECRET|ATLASSIAN)[A-Z_]*' | sort
```

Expected: only names, among them `SMITH_MCP_TOKEN` (the gateway bearer, valid only for this sandbox) and Claude's credential; nothing with an Atlassian access or refresh token.

```text
Run: cat /opt/smith/setup/mcp.json
```

Expected: `atlassian` with `"url": "http://mcp.smith.internal/atlassian"` and `"Authorization": "Bearer ${SMITH_MCP_TOKEN}"`, without any token.

### 3.5 Traces in the logs (second terminal)

```sh
sudo journalctl -u smithd --since "-20min" --no-pager | grep "mcp gateway" | tail -5
sudo grep '"gateway POST /atlassian"' /var/log/smith/egress-audit.jsonl | tail -3
sudo grep '00000000-0000-4000-8000-000000000001' /var/log/smith/egress-audit.jsonl | tail -3
```

Expected:

- smithd `mcp gateway` lines with `sandbox=<ID of trial-setup>`, `setup=trial`, `server=atlassian` and the tools called; for 3.3 `note="tool not allowed: createJiraIssue"`.
- Proxy audit for the agent's requests: `"decision":"allow"`, `"host":"mcp.smith.internal"`, `"sandbox"` is the `id` from 2.4.
- Proxy audit for the gateway's requests: sandbox `00000000-0000-4000-8000-000000000001`, `"host":"mcp.atlassian.com"`, `"detail":"public"`. When refreshes happen, `auth.atlassian.com` too.

### 3.6 A new session after the login

MCP servers are read at session start. If the login was done after the sandbox started, or the server was `failed`, `/mcp` then reconnect to `atlassian`, or `smith stop trial-setup` then `smith resume trial-setup`.

### 3.7 Token refresh (after `TOKEN UNTIL` from 2.3)

The access token has a limited lifetime (record how long); the gateway refreshes it a minute before expiry or on the first 401.

1. After the `TOKEN UNTIL` time, ask for `atlassianUserInfo` again in the Claude session.
2. Expected: the answer arrives without an error and without any login in the sandbox.
3. In the second terminal:

```sh
smith setup oauth list
sudo grep '00000000-0000-4000-8000-000000000001' /var/log/smith/egress-audit.jsonl | grep auth.atlassian.com | tail -2
```

Expected: `TOKEN UNTIL` moved forward, state `active`, and the audit shows the gateway's call to `auth.atlassian.com` at the time of the refresh.

Optional, grant expiry: at `https://id.atlassian.com/manage-profile/apps` revoke "Smith (setup trial, atlassian)", then ask for `atlassianUserInfo` in Claude. Expected: an error that says `renew it with smith setup oauth login trial atlassian`, `smith setup oauth list` shows `expired` with a reason, and Claude does not offer a login in the sandbox. Repeating the login from 2.3 brings back `active`.

### 3.8 If something does not pass

| Symptom | Where to look |
| --- | --- |
| login fails before the browser | the CLI message (discovery or registration); record it |
| consent or redirect fails | the message in the browser and in the terminal; try without `--scope` |
| `/mcp` says `failed` | `smith setup oauth list`, smithd log `mcp gateway` for that sandbox, the audit from 3.5 |
| a tool returns an error about the grant | the message names the command; `smith setup oauth list` for the reason |

Fallback variant (the old Atlassian path without metadata): in `trial.yaml` change `url` to `https://mcp.atlassian.com/v1/mcp`, then `smith setup push trial`, `smith setup oauth login trial atlassian` (without `--scope`; that server does not list scopes) and 3.6.

SET21 is `pass` when 3.1 to 3.5 and 3.7 pass.

## 4. SET20: a real session sees a skill from the setup and a new revision without a restart

The same session from 2.4; Claude is not restarted until the end of this section.

### 4.1 The skill from the setup works

In the Claude session:

```text
/smith-trial
```

Expected: `SMITH-TRIAL-V1`. Record whether Claude asked for confirmation or asked anything.

### 4.2 A change and a new skill on the host (second terminal)

```sh
sed -i 's/SMITH-TRIAL-V1/SMITH-TRIAL-V2/' ~/smith-setup-trial/skills/smith-trial/SKILL.md
mkdir -p ~/smith-setup-trial/skills/smith-trial-novi
cat > ~/smith-setup-trial/skills/smith-trial-novi/SKILL.md <<'EOF'
---
name: smith-trial-novi
description: Second Smith probe skill. Use only when the user types /smith-trial-novi.
---
Reply with exactly this one line and nothing else: SMITH-TRIAL-NOVI
EOF
smith setup push trial
```

Expected from `push`: a new revision and the row `running now with it: trial-setup`. A skill does not need a restart, so there is no note `changed; a running agent reads them when it starts again`.

### 4.3 The same session sees the new revision

In the same Claude session, without a restart:

```text
/smith-trial
/smith-trial-novi
```

Expected: `SMITH-TRIAL-V2`, then `SMITH-TRIAL-NOVI`. If `/smith-trial-novi` is not known right away, wait 10 s and try again, then record after how long it arrived. If Claude still returns V1, record that: the spike showed this only in `-p` mode, and that is exactly what SET20 checks interactively.

### 4.4 Sync on a lifecycle command (optional)

Change V2 to V3 on the host without a `push`, then in the second terminal:

```sh
sed -i 's/SMITH-TRIAL-V2/SMITH-TRIAL-V3/' ~/smith-setup-trial/skills/smith-trial/SKILL.md
smith attach trial-setup     # a sync setup publishes itself when the files changed; leave Herdr right away
```

Expected: before Herdr, `attach` prints `setup trial published: revision ..., 1 new file sent`. In the first session `/smith-trial` returns `SMITH-TRIAL-V3`.

SET20 is `pass` when 4.1 and 4.3 pass.

## 5. Cleanup

```sh
smith stop trial-setup
smith destroy trial-setup --purge
smith setup oauth remove trial atlassian
smith setup remove trial
rm -r ~/smith-setup-trial ~/.config/smith/setups/trial.yaml
```

`destroy --purge` asks you to confirm the sandbox ID, `setup remove` asks (or `--yes`). `setup remove` also deletes the grant tokens from the secret store. At `https://id.atlassian.com/manage-profile/apps` revoke "Smith (setup trial, atlassian)", so that the client does not stay registered with Atlassian.

## 6. Going back to a build from `main`, if needed

A build from `main` does not know schema 18 and `smithd` would refuse the registry (`registry schema version 18 is newer than this build supports`). Going back therefore also restores the registry from the copy the migration made (`/var/lib/smith/registry.sqlite.bak-14-18`, copied back with `cp -a` while `smithd` is stopped, with the `-wal` and `-shm` files removed), followed by a build and `smith install` from `main`. `cp -a` keeps the `smith-runtime` owner; the copy was made after a WAL checkpoint, so it is complete on its own. Everything created after the install (setups, grants, new sandboxes) is lost that way, so do section 5 first.

## 7. Record

| Step | Outcome | Note |
| --- | --- | --- |
| 1.4 install | pass (second attempt) | the first attempt took the old `bin/` from the main checkout; fixed on the branch; doctor 27 pass, 2 warn, 0 fail |
| 1.5 image, `herdr 0.9.3` | pass | `attach --on-mismatch fail` passed |
| 1.6 second round (`main` with #91, #92) | pass (in the third round) | in the new `trial-setup` no file in home is writable by others, `~/.smith/claude` is 0700, `~/.smith` and `~/.local/bin` 0755, `~/.smith/setup-links` 0644; `managed-settings.json` has the env block from #92 |
| 2.3 login | pass | `authv2`, narrower scope; the access token is valid for about 8 h |
| 3.1 tools | pass | operator: connected, four tools |
| 3.2 identity | pass | operator: fetches his tickets (`searchJiraIssuesUsingJql`) |
| 3.3 refused tool | pass | `-32003` for `createJiraIssue`, smithd `ms=0` (did not reach Atlassian); someone else's bearer `403` |
| 3.4 no token | pass | agent env: only `CLAUDE_CODE_OAUTH_TOKEN` and `SMITH_MCP_TOKEN`; `mcp.json` without a token |
| 3.5 logs | pass | smithd `mcp gateway` with sandbox, setup and tool; egress audit: the agent's requests `gateway POST /atlassian`, `allow`, the sandbox's `id`; the gateway under `00000000-0000-4000-8000-000000000001` to `mcp.atlassian.com:443`, `public`, one tunnel without `close` (all later calls through the same connection) |
| 3.7 refresh | pass | six minutes after the token expired `atlassianUserInfo` returns name and email without a login; smithd `mcp gateway` `status=200`, `ms=619`; `TOKEN UNTIL` moved forward by about 8 h, state `active`; smithd does not log a successful refresh (only errors); egress audit: the gateway under `00000000-0000-4000-8000-000000000001` to `auth.atlassian.com:443`, `allow`, `public` at the moment of that call, tunnel closed after 90 s |
| 4.1 skill | pass | `SMITH-TRIAL-V1`; `/skills` shows the skill with the label `project` |
| 4.3 new revision without a restart | pass | `push` publishes a new revision, `running now with it: trial-setup`; the same session: `2 skills available`, `SMITH-TRIAL-V2`, `SMITH-TRIAL-NOVI` |
| 4.4 sync on attach | pass (through `start`) | a change without `push` published before `smith start` (a new revision; start of a running sandbox refused as expected); the same session `SMITH-TRIAL-V3` |

## 8. Third round: Herdr 0.9.5 (20 October 2026)

The operator's Herdr client updated itself to 0.9.5, and `smith attach` requires the same version as in the sandbox, so the pin was raised to 0.9.5 (ADR-0027 proposes that attach compare the endpoint generation instead of the version). The operator installed a build with that pin.

Done before the operator's part:

- `smith doctor`: 27 pass, 2 warn (helper pins, nftables without `sudo`), 0 fail; `Herdr client` `pass`, 0.9.5.
- The old `trial-setup` (created on 11 October, image with Herdr 0.9.3) stopped and deleted with `--purge`; `smith gc` has nothing to collect; there are no other sandboxes.
- New `trial-setup` (`smith create trial-setup --project smith-test --agent claude --setup trial --start`): `terminal: herdr 0.9.5`, agent setup `trial`. File permissions are fine (row 1.6).
- Along the way: `/var/lib/pebble/default` in the image is `0777 root`; it comes from the base `ubuntu:26.04` image (not from dpkg), not from Smith.

Left for the operator:

### 8.1 Native attach with Herdr 0.9.5

```sh
smith attach trial-setup --on-mismatch fail
```

Expected: `attaching to trial-setup natively with herdr 0.9.5`, then Herdr with Claude. `--on-mismatch fail` refuses the attach instead of silently falling back to SSH, if the versions differ after all. From a panel of the local Herdr, attach goes over SSH because of nesting (a note in the output), so run this from a plain terminal.

### 8.2 Skill and Atlassian after eight days without use

In the Claude session:

```text
/smith-trial
/mcp
Call atlassianUserInfo and tell me only the name and email of the account.
```

Expected: `SMITH-TRIAL-V1`; `atlassian` is `connected` with four tools; your name and email without any login. The access token expired eight days earlier, so the gateway refreshes the grant on the first call. In the second terminal, `smith setup oauth list` after that shows a new `TOKEN UNTIL` and `active`. If it says `expired` instead, Atlassian refused the refresh token after the pause; record the reason from `smith setup oauth list` and repeat the login from 2.3.

### 8.3 New revision without a restart (optional, repeats 4.2 and 4.3)

```sh
sed -i 's/SMITH-TRIAL-V1/SMITH-TRIAL-V2/' ~/smith-setup-trial/skills/smith-trial/SKILL.md
smith setup push trial
```

Expected: `running now with it: trial-setup`, and in the same Claude session `/smith-trial` returns `SMITH-TRIAL-V2`.

### 8.4 Record of the third round

| Step | Outcome | Note |
| --- | --- | --- |
| 8.1 native attach 0.9.5 | pass | operator: passes; native Herdr 0.9.5 client against the 0.9.5 server in the sandbox |
| 8.2 skill and Atlassian after the pause | pass | operator: everything works; grant without a login after eight days, a new `TOKEN UNTIL`, `active`; smithd `mcp gateway` `atlassianUserInfo` `status=200` |
| 8.3 new revision (optional) | pass | operator: `/smith-trial` in the same session returns V2 |

After that, the cleanup from section 5, then merging the branch into `main` on the operator's word.
