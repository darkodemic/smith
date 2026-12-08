# Security policy

Smith is a security boundary: it runs coding agents in sandboxes, holds model
and git credentials for them, filters their network egress and changes the
host through a root step. Reports about that boundary are welcome and are
handled before anything else.

## Reporting a vulnerability

Report privately through GitHub: open the repository's **Security** tab and
choose **Report a vulnerability**. That opens a private advisory only the
maintainer can read.

Do not open a public issue, discussion or pull request for a vulnerability,
and do not include working exploit details anywhere public before a fix is
released.

A useful report has:

- the Smith version or commit (`smith version`), the host distribution and
  kernel, and the backend (rootless Docker or VM);
- what an attacker needs to start from (code running in a sandbox, a local
  account on the host, a network position) and what they gain;
- the steps to reproduce it, and the output of `smith doctor` when the
  finding depends on the host setup.

Never put real credentials, tokens or private keys in a report. Smith redacts
secrets in its own output, but check what you paste.

## What to expect

Smith is maintained by one person, so the times below are goals, not
guarantees:

- an acknowledgement within 5 working days;
- an assessment (accepted, needs more information, or out of scope) within
  14 days;
- a fix or a mitigation for an accepted report as soon as it is ready,
  released together with an advisory that credits the reporter unless they
  ask not to be named.

Please give the fix a reasonable time before publishing details; 90 days from
the report is the default when nothing else is agreed.

## Supported versions

Smith is pre-1.0. Security fixes go to `main` and into the next release; older
tags are not patched.

| Version | Supported |
| --- | --- |
| `main` and the latest release | yes |
| anything older | no |

## Scope

In scope, with code running inside a sandbox as the usual starting point:

- escaping a sandbox to the host, to another sandbox, or to the Docker or
  control socket;
- reading a credential the sandbox was not granted, or any credential leaking
  into a command line, the container environment, a log, the journal or
  terminal text;
- network egress that bypasses `smith-egress` or its allowlist, including
  reaching private, loopback or metadata addresses;
- a local unprivileged account that is not the operator using the control
  socket, the SSH relay or a Smith-owned file to act as the operator or as
  root;
- the root step (`smith install --apply`): doing something the approved plan
  did not show, or following a path an unprivileged account controls;
- the supply chain of the sandbox image: a component that is fetched without
  its pinned checksum or signature being verified.

Out of scope:

- What an agent does inside its own sandbox with the credentials and network
  access that sandbox was granted. Isolation exists between sandboxes, never
  inside one: everything in a sandbox shares its files, credentials and
  network.
- Vulnerabilities in the agents themselves (Claude Code, Codex), in Docker,
  QEMU, the kernel or other upstream components. Report those upstream; tell
  us too when Smith's configuration makes one reachable or worse.
- Attacks that start from root or from the operator's own account on the
  host.
- Denial of service against a sandbox from inside that same sandbox.

## What the isolation does and does not promise

Container sandboxes run under rootless Docker and share the host kernel; they
are hardened, not a virtual machine. The VM backend (QEMU/KVM) puts a
hypervisor between the sandbox and the host. Choose the profile for the code
and the agent you do not trust. The invariants Smith is built to keep are
listed in [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md), section 7.

Account rotation between claude.ai logins is off by default and sits in a gray
zone of Anthropic's terms of use; turning it on is at your own risk and is not
a security matter this policy covers.
