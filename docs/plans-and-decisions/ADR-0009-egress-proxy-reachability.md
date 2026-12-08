# ADR-0009: How a session reaches the egress proxy in a rootless network

Status: ADOPTED (operator, 6 September 2026) and implemented: B with A as the fallback, both strictly with the nftables restriction per UID; nothing that runs inside a rootless container may reach anything on the host except the proxy port | Date: 6 September 2026 | Applies to ADR-0002, ADR-0006, handover chapter 19, pre-v1 auth handover chapter 15, BYO spec chapter 15

## Context

`smith-egress` listens on the host loopback `127.0.0.1:<proxy_port>` under a separate UID `smith-egress` (ADR-0006). A session container in rootless Docker lives in the RootlessKit network namespace: its `127.0.0.1` is its own loopback, and all outbound traffic goes through the user-mode network driver (slirp4netns or pasta) as a host socket under the UID `smith-runtime` (spike 4, `docs/observations/compatibility.md`). The default rootless installation starts RootlessKit with `--disable-host-loopback`, so the container cannot reach services on the host loopback, including the proxy.

Consequences today: the egress token chain is not wired into sessions (checkpoint 5), `restricted-egress` sessions on the dev daemon have unrestricted outbound traffic until nftables is applied, and after the ADR-0002 rules are applied they would have no outbound traffic at all. Pre-v1 auth makes this a blocker for v1: the LiteLLM gateway path (AP2) and future BYO endpoints must be reachable from the sandbox through controlled egress.

## Options

**A. Host loopback reachable from RootlessKit with an nftables restriction.** `smith setup` configures the rootless `dockerd` of the `smith-runtime` account with `DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK=false`. The container then sees the host loopback through the slirp gateway address (`10.0.2.2`). The nftables table `smith_egress` (ADR-0002) gets one allow rule: `meta skuid smith-runtime` may `tcp` to `127.0.0.1:<proxy_port>`; everything else outbound from that UID stays drop. With that the container does not see other local services of the host, because those connections also go out as `smith-runtime` sockets.

**B. pasta as the network driver with the same nftables restriction.** `DOCKERD_ROOTLESS_ROOTLESSKIT_NET=pasta` (the `passt` package is already installed in batch 1). pasta maps host addresses into the namespace and has an explicit option for the host loopback (`--map-host-loopback`), better performance than slirp and active maintenance. The restriction per UID is the same as in A.

**C. Proxy inside the RootlessKit netns.** `smith-egress` would run in the same netns as the containers, reachable through the bridge gateway. It would run under the `smith-runtime` UID, so the UID separation from ADR-0006 is lost and nftables per UID can no longer tell the proxy from the sessions.

**D. Proxy as a container on the Smith bridge network.** Its outbound traffic would also go out as a `smith-runtime` socket, so the ADR-0002 rule would have to let through all outbound traffic of that UID. Cancels ADR-0002.

## Comparison

| Criterion | A. slirp + host loopback | B. pasta | C. proxy in the netns | D. proxy container |
| --- | --- | --- | --- | --- |
| Proxy UID separation (ADR-0006) | stays | stays | lost | lost |
| nftables per UID (ADR-0002) | one additional allow rule | same | changes the model | cancels |
| What the container sees on the host | only the proxy port, everything else drop | same | bridge gateway | bridge |
| Host dependency | RootlessKit env in the user service | pasta binary and a RootlessKit >= version with the pasta driver | nsenter, complex lifecycle | Docker network |
| Performance | slirp4netns, known to be slower | better (spike measurement) | best | good |
| Proxy address from the container | `10.0.2.2:<port>` (slirp default) | the host address pasta maps; check with a spike | `172.x.0.1` | alias |

## Decision

B, with A as the fallback if pasta with Docker 29.7 rootless shows a problem in the spike. The operator's condition: neither variant is applied without the nftables rule that allows the `smith-runtime` UID strictly the proxy port; the default posture that a container cannot "poke around the host" stays unchanged. `doctor` checks it as FAIL, not WARN. The design is identical: the host loopback is reachable from the session, and nftables per UID allows `smith-runtime` strictly the proxy port. In both cases:

- `smith setup` writes the env of the rootless daemon of the `smith-runtime` account and updates the nftables table; `doctor` checks that the driver and the rule are applied, and that direct outbound traffic from the `smith-runtime` UID to a public address fails (A11).
- `smithd` creates a per-session token at session start in the token directory that `smith-egress` reads, and injects `HTTP_PROXY`/`HTTPS_PROXY=http://session:<token>@<gateway>:<port>` and `NO_PROXY=localhost,127.0.0.1` into the container env. The token is an audit identifier per ADR-0006, not an auth secret; it is removed on stop and purge.
- `dockerd` gets its own token for registry pulls in `dockerd-proxy.conf` (finding A1-3), with a file that `smithd` renews at start because `/run` is tmpfs.
- A private gateway or local endpoint from the auth and BYO specifications enters the allowlist as an explicit item with `allow_private: true` only for that host and port (preparation P6 from the review); `CheckAddr` otherwise still rejects private ranges.
- The gateway address the session uses is not guessed: `smithd` reads it from the driver configuration or verifies it with a spike and records it in `docs/observations/compatibility.md`.

## Spike result (6 September 2026)

The record is in `docs/observations/compatibility.md`, section 8 (spikes 7 and 8). Summary:

| Question | Answer |
| --- | --- |
| Gateway address from the session | `10.0.2.2` for pasta and for slirp4netns (RootlessKit `--cidr 10.0.2.0/24`); the Docker bridge gateway `172.17.0.1` is not the host |
| Host loopback reachable | yes, in both variants, only when RootlessKit does not get `--disable-host-loopback`; the namespace's own `127.0.0.1` never leads to the host |
| Throughput of the loopback path | pasta 3.6 GB/s, slirp4netns 3.0 GB/s; not a criterion |
| pasta with Docker 29.7.2 rootless | works only with `DOCKERD_ROOTLESS_ROOTLESSKIT_DETACH_NETNS=false`; with the default detach-netns pasta fails at start (`Couldn't switch to pasta namespaces`) with RootlessKit 3.1.0 and pasta 2026_07_28 |

The decision stays B with A as the fallback, made concrete: `smith setup` writes `DOCKERD_ROOTLESS_ROOTLESSKIT_NET=pasta`, `DOCKERD_ROOTLESS_ROOTLESSKIT_DETACH_NETNS=false` and `DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK=false` for the `smith-runtime` daemon; if the daemon with the pasta driver does not bring up the network, `doctor` reports it as FAIL with a remediation to `NET=slirp4netns`. The proxy address for sessions is `10.0.2.2:<proxy_port>`, and `doctor` checks that the RootlessKit CIDR is the default one. The nftables restriction per UID does not change and stays a condition for both variants.

## Consequences

- The spike was run (above); the T2 part, that other host loopback services are not reachable when the nftables rule is applied, waits for batch 2 and the dedicated `smith-runtime` UID.
- ADR-0002 gets the allow rule for the proxy port; ADR-0006 gets a note that the loopback listener is reachable from sessions strictly through that rule.
- Handover chapter 19 and the `smith setup` plan get the driver choice and the rootless daemon env.

## Addendum, 7 September 2026 (implementation)

The chain is wired. What deviated from the text above and why:

- **Configuration switch.** `egress.session_proxy` decides whether a session gets the proxy environment; `smith setup` writes it as `true`, and the default is `false`. Without it the development daemon, where `smith-egress` does not run, would point sessions at an address where nothing answers, so tools in the session would stop working instead of working as before. `egress.gateway` is the proxy address from the session, empty means `10.0.2.2` from spike 7; the ADR required that the address is not guessed, so it is now a configuration field and not a constant in the code.
- **Per-session token.** At session start `smithd` creates a token of 32 random bytes (base64url, 43 characters) and writes it to `/run/smith/egress-tokens/<session-uuid>` with mode 0640. The container environment gets `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`, in both spellings, because some tools read only lowercase. The user name in the URL is literally `session`, as this ADR requires: the proxy (`ParseBasicProxyAuth`) accepts only that, and the token identifies the session. The first version of the implementation put the session UUID there and every request got 407; finding #62.
- **How the proxy reads a token written by another account.** `smithd` runs as `smith-runtime` with the primary group `smith-control`, so a file it creates would have the group `smith-control`, which `smith-egress` cannot read; `chgrp` to a group one is not a member of is not possible without a privilege. The solution is `ExecStartPre=+/usr/bin/install -d -m 2750 -o smith-runtime -g smith-egress ...` in `smithd.service`: the `+` prefix means systemd runs that command as root, and the setgid bit then gives every file that `smithd` creates in that directory the group `smith-egress`, without `smithd` becoming a member of that group. `/run` is tmpfs, so this is repeated on every start.
- **The token is in the container's `Config.Env`, on purpose.** `HTTP_PROXY` must be in the environment for every process in the session to see it, there is no other way. The invariant "no secret in `Config.Env`" is not broken by this, because per ADR-0006 the token is not a credential: it gives nothing that the allowlist would not give every session, it serves so that the audit knows which session sent the request. It is the only value in the container environment besides `SMITH_SESSION_ID`.
- **`dockerd` does not get its own token**, contrary to the text above. ADR-0013 removed pulls: the image comes through the control channel, so the runtime daemon has nothing to download. The token would also have to be renewed on every `smithd` start, and `dockerd` reads its env only at its own start, which would mean a daemon restart and stopping all containers. The proxy variables stay in the drop-in as a fail-closed measure: a pull that someone might start anyway reaches the proxy without a token and is rejected, instead of leaving the host unnoticed.
- **Cleanup.** The token is removed on `stop`, for every profile, and `Reconcile` also deletes every token that does not belong to a currently running session. The second is stronger than the first: a daemon crash or a half-finished stop cannot leave a token that the proxy still accepts.
- **`doctor`.** The `egress-session` check looks at two things the operator can see: whether the configuration gives sessions a proxy at all (on an installed host `session_proxy: false` is WARN, because then `restricted-egress` means no network) and whether the token directory has the proxy's group and the setgid bit (FAIL when it does not, because then every request of every session would be rejected without any sign in the session). The check does **not** prove reachability: whether a session packet reaches the proxy is decided by the network driver and the nftables rule, and that is A11, which runs from the session.

What remains to be proven on the host: A11 in full form (direct outbound traffic to a public address fails, through the proxy to an allowlist host it passes) and that the pasta driver brings up the network on Docker 29.7.2 rootless with `DETACH_NETNS=false`. The first `--apply` with this plan changes the driver and restarts the rootless `docker.service`, which stops all containers of that session; the conversation survives, `smith start` brings the session back.

## Addendum, 9 September 2026: the token is valid from the moment it is written, not from the next timer

Finding #87: the first request of a new sandbox, the repository clone from `workspace init` (ADR-0015), reaches the proxy less than a second after `smithd` writes the token, and until then the proxy loaded tokens only on a 5 s timer or on SIGHUP, so the clone got `407 auth_invalid`. A SIGHUP from `smithd` is out of the question, because these are two accounts and `smithd` has no right to signal `smith-egress`. The solution is in the proxy: when a token is not in memory, `TokenStore.LookupPolicyOrReload` reads the directory again once before rejecting the request, limited to one read per 250 ms, and never for a token whose length is not plausible. The timer stays as the path for revocation and for the case when a miss falls within the limit. The cost is one `ReadDir` over a few files per miss, which is negligible, and an attack through misses is limited to processes in sandboxes anyway, because nftables lets nobody else reach the proxy.

## Terminology note (8 September 2026)

The word **session** in this document means what since ADR-0015 is called a **sandbox**: one isolated environment with its own volumes and boundary, in which one runtime (container or microVM) runs. The text was not rewritten, because it describes the decision as it was made; the vocabulary is fixed in ADR-0015.

## Addendum, 30 October 2026 (VM backend, ADR-0037)

For the VM backend the gateway address is the one passt assigns to the guest; per the passt documentation connections to that address are mapped to the host loopback, except with `--no-map-gw`. As for pasta, the address is not guessed: spike S4 (`tests/spikes/11-vm-qemu/02-boot.sh`) measures that the guest reaches a host loopback service through the gateway and the result goes into `compatibility.md`. The token, `NO_PROXY` and the dockerd proxy drop-in are the same as for containers, except that dockerd lives in the guest here, and the nftables rule per UID stays the only condition (the operator's condition from the Decision applies here too).

## Addendum, 23 November 2026 (current names, who prepares the token directory)

- `egress.session_proxy` is `egress.sandbox_proxy`, the doctor check `egress-session` is `egress-sandbox`, `SMITH_SESSION_ID` is `SMITH_SANDBOX_ID` and the user name in the proxy URL is `sandbox` (ADR-0015, Decision 0); the old key spelling and the user name `session` are still accepted.
- The token directory is no longer prepared by `ExecStartPre=+/usr/bin/install -d ...` but by `ExecStartPre=+smithd --preflight` (`cmd/smithd/preflight.go`): the same owner, group and mode `2750`, set through file descriptors so that a symbolic link is refused, together with the check that the `smith_egress` table is loaded (ADR-0002, section "Drift check").
- `smith setup` is today's `smith install` (ADR-0025 D9).
