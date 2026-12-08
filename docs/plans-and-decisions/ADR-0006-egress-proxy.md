# ADR-0006: Egress proxy software for `restricted-egress`

Status: ADOPTED and implemented, option C, our own `smith-egress`; extended by the addenda below and by ADR-0025 D10 and ADR-0026 D6 and D7 (reserved names that end at smithd) | Date: 5 September 2026 | Relates to handover chapters 19, 24; depends on ADR-0002

## Context

ADR-0002 enforces the egress policy with a host nftables rule: everything that leaves under the `smith-runtime` UID may only go to a forward proxy on the host loopback that runs under a separate `smith-egress` UID. The proxy is not the host security boundary, the nftables rule is; the proxy is a policy filter for sandbox traffic and the only place that sees which hostname a sandbox is going to. Handover v2.1 chapter 19 provisionally said "existing software"; this ADR reconsiders that against the requirements.

## Requirements

| ID | Requirement |
| --- | --- |
| R1 | HTTP `CONNECT` for HTTPS destinations; plain HTTP forwarding refused by default, optionally per allowlist |
| R2 | Hostname allowlist with suffix patterns (`*.githubusercontent.com`) and explicit ports |
| R3 | Check of the resolved address before connecting: refuse loopback, link-local, RFC1918, CGNAT 100.64/10, ULA, multicast and metadata addresses; connect to exactly the address that was checked, without a second DNS resolution |
| R4 | No TLS interception |
| R5 | Listener only on the host loopback, under a separate UID; reachable only by the `smith-runtime` UID through nftables |
| R6 | Session identification for audit and later per-session allowlists: a token in the `HTTPS_PROXY` URL that Smith injects into the session; all sessions share one pasta/slirp exit, so the source address cannot be used |
| R7 | Audit log: time, session, destination host:port, allowed/denied, reason, bytes; no content |
| R8 | Limits: connections per session, idle timeout, header size, DNS timeout |
| R9 | Distro-agnostic packaging and a pinned version per ADR-0004 |
| R10 | Minimal attack surface exposed to the untrusted sandbox client |

## Options

**A. Squid.** Mature, in every distro repository. The `dstdomain` ACL covers R2, the `dst` ACL can refuse private ranges, a basic auth helper gives R6, `access.log` gives R7. Weaknesses: the `dst` ACL does its own DNS resolution, separate from the one used to connect, so R3 is not fully guaranteed; a huge codebase with a long CVE history, against R10; configuration and versions differ between distros; caching and other features have to be turned off.

**B. tinyproxy.** A small C proxy, in the repositories. A `Filter` list with regex hostname patterns and `FilterDefaultDeny` gives R2, `BasicAuth` gives part of R6, `ConnectPort` limits ports. Weaknesses: no check of the resolved address (R3 not met), the log is too thin for R7, maintenance is sporadic with known memory CVEs (R10).

**C. Our own `smith-egress`.** A Go program of a few hundred lines: `CONNECT` only, allowlist, resolve then check ranges then connect to the checked address, a token per session, structured audit, hard limits. Meets R1 to R10 by construction, a static binary with no distro dependencies, the same release process as the other Smith binaries. Weaknesses: we maintain code in a security-sensitive place; no caching and no plain HTTP without extra work; this is an exception to the principle "do not build what already exists".

## Comparison

| Requirement | A. Squid | B. tinyproxy | C. smith-egress |
| --- | --- | --- | --- |
| R1 CONNECT, HTTP refused | yes | yes | yes |
| R2 allowlist | yes | yes, regex | yes |
| R3 check of the resolved address | partly, double resolution | no | yes |
| R4 no TLS interception | yes, with ssl_bump off | yes | yes, there is not even an option |
| R5 loopback, separate UID | yes | yes | yes |
| R6 session identification | yes, external auth helper | limited | yes, built in |
| R7 audit per session | yes, with format configuration | weak | yes, structured |
| R8 limits | yes | partly | yes |
| R9 packaging | depends on the distro | depends on the distro | the same static binary |
| R10 attack surface | large | small, but C with a CVE history | small, memory-safe language, one parser |
| Maintenance | upstream | upstream, sporadic | ours |

## Decision

On 5 September 2026 the operator chose option C. The unusual part of the requirements, R3 and R6, is exactly what ready-made proxies do not do well, and packaging per ADR-0004 is trivial when the proxy is one more Smith binary. The attack surface is one `CONNECT` parser in a memory-safe language, exposed only to sandbox clients through nftables. Mandatory conditions: the scope stays `CONNECT` only, without caching and without body parsing; a fuzz test of the parser and negative tests for R3 before release; Squid stays the documented fallback if a need for plain HTTP or caching ever comes up.

## Consequences

- Handover chapter 19 changes "existing software" to `smith-egress`; chapter 24 gets `cmd/smith-egress/`.
- The ADR-0002 rule gets the exact port of the `smith-egress` listener; `smith setup` creates the `smith-egress` account and the system unit.
- The per-session allowlist stays post-MVP; the MVP has one global allowlist with a per-session token for audit only.

## Addendum, 8 September 2026 (egress mode `public`)

The operator asked for a way to give a session access to the whole public internet through the proxy, with the ban on the local network and the host unchanged, and to choose this both globally and per session. The MVP decision "one global allowlist" therefore widens into two modes, both only through `smith-egress`:

- `allowlist` (default): only the hosts and ports on the allowlist, as before.
- `public`: in addition to the allowlist, any host that resolves to **public** addresses, on the ports in `egress.public_ports` (default only 443). The address check (`CheckAddrPolicy`) stays: private ranges (RFC 1918, ULA, CGNAT), loopback, link-local, multicast and metadata addresses are refused in this mode too. IP literals are refused, only names. The mode opens the internet, not the host and not the LAN.

Control has two layers, following the same rule as the network policy: `egress.mode` in the root-owned configuration is the **ceiling** (`allowlist` or `public`), `session_defaults.egress` is the default mode of a new session and must not exceed the ceiling (configuration validation), and `smith create --egress public|allowlist` chooses per session within the ceiling. A request above the ceiling is `policy_denied`, as is an attempt to relax `no-egress` into `restricted-egress`. Legacy: a policy recorded before this mode is read as `allowlist`.

The proxy learns the mode from the token file: a second line `mode public ports 443,80` after the token; a file with only the token is `allowlist`, so an older proxy reads the new files unchanged. An invalid policy line skips the file instead of silently falling back to another mode. The audit record of an allowed request in this mode carries `detail: public`.

This is in tension with handover S31 ("do not open the whole internet just to make the install work"). The decision is the operator's and a conscious one: the allowlist stays the default, `public` exists only when the operator writes it into the configuration as the ceiling and asks for it per session, and it never touches the posture towards the host and the LAN.

## Addendum, 8 September 2026 (plain HTTP forward)

"CONNECT-only" from the decision no longer holds: the proxy also forwards `http://` requests in absolute form (`GET http://host/path`), which a client with `HTTP_PROXY` sends instead of a tunnel. Until now such requests failed with `405` in both egress modes, so plain HTTP from a session had no way out at all.

What the forward does, and what it deliberately does not do:

- The host and port from the URL go through the **same** decision as a CONNECT target: allowlist or `public` mode, the same `CheckAddr` for private addresses, IP literals refused. The `Host` header must name the same host and port as the URL, otherwise `400 host_mismatch`; the policy is checked on the URL, while the origin routes by `Host`, so a mismatch must not pass.
- The request head is rebuilt: an origin-form target, `Host`, the client's headers without the hop-by-hop group (`Proxy-Authorization` above all, because it carries the session token; `Proxy-Connection`, `Connection`, `Keep-Alive`, `TE`, `Trailer`, `Upgrade`), plus `Connection: close`. The body and the whole response go through raw, without parsing.
- One connection, one exchange: `Connection: close` towards the origin means the response closes the relay. A second pipelined client request on the same connection is not processed; clients handle that with a new connection. This removes the whole class of request smuggling problems, and a request that carries both `Transfer-Encoding` and `Content-Length` is refused at once (`400 ambiguous_length`).
- Redirects are **not followed**: `Location` goes back to the client untouched, so every new host is a new decision. Credentials in the URL (`http://user:pw@host`) are refused.
- Methods: GET, HEAD, POST, PUT, DELETE, PATCH, OPTIONS. Everything else is `405` as before.
- The audit `allow` record carries `detail: http METHOD /path`, without the query string, because tokens travel there; in `public` mode with the suffix `(public)`.
- Ports: allowlist entries carry their own; `public` mode lets through only `egress.public_ports`, so `http://` in public mode needs `[443, 80]`.

Security assessment from the conversation with the operator: the HTTP head parser processes bytes the agent writes, which is the same class as any Go service exposed to the network, and the proxy runs without root and without a shell; the proxy sees plaintext content, but that does not change what participants in HTTP traffic expect. There is no reason not to offer it, under the rules above.

## Addendum, 8 September 2026 (no `plain_http` switch)

The first version of the forward sat behind `egress.plain_http` (off by default, rendered as `-plain-http` in the proxy unit). The operator asked what the switch was for when the port already says it all, and he was right:

- An allowlist or `public_ports` entry with port 80 already is the decision "plaintext to this host is allowed". CONNECT to port 80 already passed when the entry had 80, only the proxy did not see the content then; the forward is another form of the same permission, and the one that clients with `HTTP_PROXY` use naturally.
- The switch created an impossible state: port 80 allowed, while the only natural way to use it was refused with `405`. The operator ran into exactly that on the host (`public_ports: [80, 443]` without `plain_http`, finding #71).
- There is no policy "allow 80, but only through a tunnel" that anyone would ask for.
- The removal opens nothing: the shipped allowlist has only 443 everywhere, `public_ports` defaults to `[443]`, so `http://` still gets `403` until someone writes in 80.

The proxy therefore forwards an `http://` request whenever the host and port pass the same decision as a CONNECT target, without a separate switch. Methods outside the forward set stay `405`, origin-form and `*` targets `400`. Requirement R1 ("plain HTTP forwarding refused by default, optionally per allowlist") stays met to the letter: without port 80 on an entry there is no forward.

## Terminology note (8 September 2026)

The word **session** in this document means what is called a **sandbox** since ADR-0015: one isolated environment with its own volumes and boundary, in which one runtime (a container or a microVM) runs. The text was not rewritten, because it describes the decision as it was made; the vocabulary is fixed in ADR-0015.

## Addendum, 30 October 2026 (VM backend, ADR-0037)

The guest of the VM backend gets the same `HTTPS_PROXY` with the session token (R6) as a container; dockerd in the guest gets it through its systemd drop-in, and build and Compose containers through the Docker `proxies` config of the `dev` account. One guest is one trust domain (handover 26.3), so one token for all its containers is enough for audit. R3 and the R8 limits do not change; the number of connections per session can grow because of parallel pulls in the guest, so the R8 limit is checked in the T1 VM branch.

## Addendum, 23 November 2026 (reserved names, current key and command names)

Since ADR-0025 D10 and ADR-0026 D6 and D7 the proxy also answers three reserved names that never leave the host and end at smithd: `mcp.smith.internal` (the MCP gateway) and `events.smith.internal` (hook and statusline events) as plain HTTP requests, and `otel.smith.internal:4318` (the OpenTelemetry receiver) as a CONNECT tunnel. The code is `internal/network/egress/forward.go`. The key `session_defaults` and the command `smith setup` named above are today `sandbox_defaults` (ADR-0015; the old spelling is still read) and `smith install` (ADR-0025 D9).

## Addendum, 23 November 2026 (reading the audit log: `smith egress log`)

R6 gave every session a token so that the audit log names who asked. Until now nothing read that log for the operator: the file was `0600 smith-egress` in a directory of the proxy's own group, and after an agent failed on a host that is not on the allowlist the operator had the agent's error text or `sudo grep`. `smith egress log NAME` shows the records of one sandbox, and an explicit `smith inspect` notes refusals since the runtime started (GitHub issue #37).

The question was how smithd, which runs as `smith-runtime` with the group `smith-control`, gets to a file the proxy account writes. Three ways were weighed, and the operator chose the first on 23 November 2026:

| Way | What it changes | Why it won or lost |
| --- | --- | --- |
| **The control group reads the log directory** | `/var/log/smith` becomes `smith-egress:smith-control`, mode 2750; log files are 0640 | Chosen. It is the token directory's pattern (ADR-0009) the other way round: the setgid bit hands each file to the reader's group without either account joining the other's group. Costs a root step and a unit change |
| The proxy serves the records on a reserved name, for smithd's reserved token only | no host change | Lost. The token would become a credential for the first time, against the rule that it is an audit identifier that opens nothing |
| The proxy sends every record to smithd, which keeps a copy in the registry | a new socket, a schema migration | Lost. Two copies of the same data, and records are lost while smithd is down |

What follows from the choice:

- The `directories` step of `smith install` makes the log directory with the guarded `@install-dir` primitive, because the proxy account owns it and could plant a link there. `smith-egress.service` no longer has `LogsDirectory=`, which would give the directory back to the proxy's own group at every start; it has `ReadWritePaths=-/var/log/smith` and `UMask=0027` instead.
- Members of `smith-control` can read the files directly as well. That gives an operator nothing new: the group already holds the control socket.
- The proxy cannot hand an existing file to a group it is not a member of. At its first start in the new layout it therefore moves a log of another group aside as `.1` and starts a new one, which takes the directory's group. Records written before that stay readable by root only; `smith egress log` names such files in a note instead of failing.
- smithd does not trust the directory: it opens the files without following a symbolic link, requires regular files, bounds the line length, and returns only what parses as a record of the sandbox asked about. The CLI sanitizes what it prints.
- The audit record does not change. It still holds host, port, decision, reason, byte counts and duration, and for a plain HTTP forward the method and the path without the query string, never a header or a token.
- One answer is bounded to 1000 records and to one control line; the per-destination sums always cover the whole window. The window starts at the sandbox's latest run unless `--since` or `--all` says otherwise. A file whose last write is older than the window is not read, and a large file is entered near the window's start by bisection, since records are appended in time order.

Not verified on the reference host yet: the root step with the new directory and unit, and the first start of the proxy over an existing log. The unit tests cover the plan, the unit text, the reader and the command over the control channel with a fake backend.
