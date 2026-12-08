# ADR-0034: Documented, explicit `config.yaml` and `config.reference.yaml`

Status: ADOPTED (30 October 2026, the operator approved the ADR and the file proposal); implemented the same day (D1 to D8, tests, CHANGELOG, runbooks; two notation changes and a map merge fix in section 8); an installation check on the reference host is not recorded | Date: 29 October 2026 | Related: ADR-0004 (distribution and setup), ADR-0009 (`egress.sandbox_proxy`), ADR-0011 (`auth`), ADR-0014 (uninstall), ADR-0026 and ADR-0032 (agent models), ADR-0027 (`image_refresh`), ADR-0033 (`remote_control`), finding #54 and finding #88 (old keys in the operator's file), `internal/config/config.go`, `internal/setup/plan.go` (`renderConfig`)

## 1. Context

On 29 October 2026 the operator asked that the `config.yaml` that `smith install` writes contain all options, with comments on what each one does and which values it takes, and that whatever is unused or not enabled stand commented out, "like tsconfig.json in TypeScript when you init it".

### What exists today (`main`, 29 October 2026)

- `renderConfig` (`internal/setup/plan.go:981`) runs the whole `config.Default()` through a `yaml.Encoder`, with two installation changes: `runtime.image_lock` points at the installed copy of the lock, `egress.sandbox_proxy: true`. The header refers to "handover chapter 23.2", a document the operator does not have on the host. There are no comments next to the fields.
- `config.Parse` first takes `Default()`, then decodes the file over it with a strict decoder (`KnownFields`). A key missing from the file gets the value from `Default()`.
- The installation does not touch an existing file ("exists and is left untouched"). On the reference host the operator added `sandbox_defaults.egress: public`, `egress.mode: public` and `egress.public_ports: [443, 80]` by hand; those are the only effective differences from what the installation writes (checked with the parser on 29 October 2026).
- `cmd/smith/setup_image.go:63` already warns when `sandbox_defaults.image` is not the image the lock builds: "sandboxes keep using the configured one".

### Fields no code reads

Search outside `internal/config` (29 October 2026):

| Field | State |
| --- | --- |
| `terminal.pane_history` | parsed, not validated, not read |
| `terminal.remote_version_mismatch` | validated (`ssh-fallback`, `fail`), not read |
| `access.sandbox_listen_port` | validated, not read; the port is 2222 in `internal/sessioninit/defaults.go` and `cmd/smith-ingress` |
| `access.transport`, `identity_scope`, `verify_host_keys`, `ingress_mechanism`, `remote_control.transport`, `terminal.cold_resume_owner`, `sandbox_defaults.workspace_mode`, `cache_scope` | the only allowed value; a policy declaration like `security.*` |

### Explicit or implicit

The first proposal wrote only the values the installation bakes into the host, and the rest as a commented-out default. The operator chose explicit: "so that if a new version changes a default in the code, your behavior does not change at once without you knowing why". The cost of explicit is that a new default does not arrive by itself; D5 makes that visible.

## 2. Decision

### D1. The file is written from a commented template, all values explicit

`renderConfig` moves to the template `internal/setup/templates/config.yaml` through the existing `renderTemplate`, with values from the installation's effective configuration. Every key that has a value is written active, also when it equals the default: including the fixed policy, `""` and `null`. Only the examples (`agent_model.claude`, `image_refresh.components`) and `sandbox_defaults.image` (D2) are commented out.

Notation rules, as in `sshd_config`:

- `key: value` applies;
- `#key: value`, without a space, is an example or a disabled option, enabled by deleting the `#`; the `#` sits at the key's indentation;
- `# text`, with a space, is an explanation: what the field does, which values it takes, what empty means, and whether a change needs `sudo smith install --apply` (accounts, ports, `resources.aggregate`, `host_port_pool`) or only a smithd restart.

The file no longer refers to the handover; the header explains the notation, `config.reference.yaml` and `smith doctor`.

`Default()` gets explicit values where empty meant the same thing today: `sandbox_defaults.egress: allowlist`, `egress.mode: allowlist`, `egress.public_ports: [443]`. Behavior does not change; the file and `Default()` thus stay the same.

### D2. Exception: `sandbox_defaults.image` stays commented out

The image is derived from the lock, it is not a standalone value. Written explicitly, after an upgrade that raises the tag in the lock it leaves sandboxes on the old image. The installation therefore writes `#image: <image from the lock>` with an explanation; a written value is a deliberate pin. A test checks that `Default().SandboxDefaults.Image` equals `image.name:image.tag` from `images/versions.lock.yaml`.

### D3. Unused fields are removed, old files still pass

`terminal.pane_history`, `terminal.remote_version_mismatch` and `access.sandbox_listen_port` leave the schema, and with the last one the old name `access.session_listen_port`, which until now was translated into it. Existing files (the reference host and every host installed so far) have them, and the strict decoder would leave smithd in a restart loop after an upgrade (the same case as finding #54). The parser therefore removes them from the tree as `legacyKeys` before strict decoding and records them; `smith doctor` asks for them to be deleted.

The fixed policy from the second table row stays: like `security.*`, it exists so that an attempt to change it is a visible error, and in the file it documents the guarantees.

### D4. `config.reference.yaml`

Every installation writes `/etc/smith/config.reference.yaml` (root, 0644) from the same template, with `Default()` values and the installation's changes, and overwrites it on every run; the header says smithd does not read it. It is the built-in documentation of the installed version: a `diff` with `config.yaml` shows both the operator's changes and new keys. `smith uninstall` deletes it (ADR-0014). Public documentation and release notes come separately.

### D5. `smith doctor` shows deviations from the default

A new informational row compares the effective configuration with `Default()` plus the installation's changes and lists the keys that differ, with both values. The status is information, not a warning: a manual change is legitimate. The same row also covers the reverse case, a key that stayed on the old default after an upgrade. The keys from D3 get their own row, a warning with guidance to delete them.

### D6. Default model for codex: `gpt-6.1-sol`

`Default().SandboxDefaults.AgentModel` gets `codex: gpt-6.1-sol`, so the installation writes it active. The identifier is from the official model page (learn.chatgpt.com/docs/models, checked on 29 October 2026: `codex --model gpt-6.1-sol`, plans Plus, Pro, Business, Enterprise and Edu "when available"). The Codex adapter passes it as `--model` (`internal/agent/codex/codex.go:87`). The image on the reference host has codex-cli 0.165.0 (`smith image status`, 29 October 2026); one source outside OpenAI reports the error "model is not supported when using Codex with a ChatGPT account" on 0.153.4, which is the pin in the lock, but the daily refresh moves codex further.

Claude has no default model: model names depend on the route (subscription, or a gateway with its own names, ADR-0026), so it stays a commented-out example.

### D7. Tests

- The template rendered with the installation's values, then parsed, equals `Default()` plus the installation's changes.
- The template with all `#key:` markers removed passes `Parse`.
- Reflection over `Config`: every `yaml` tag exists in the template as a key, active or commented out, so a new field cannot get into the code without a comment in the file.
- `Default().SandboxDefaults.Image` equals the image from the lock (D2).
- The old keys from D3 are accepted and reported.

### D8. Documentation

The CLI does not change, so `docs/CLI_CHEATSHEET.md` stays as is (Rule 2 is not triggered). Runbooks and the quickstart that describe `config.yaml` get a pointer to `config.reference.yaml`; the CHANGELOG records the removed keys and the new default codex model.

## 3. Consequences

Positive:

- The operator sees all options, their values and the consequences of a change in one place, on the host.
- Host behavior does not change after an upgrade without a change to the file; doctor shows what differs.
- The test from D7 does not allow a new field without documentation.

Negative:

- A new default does not reach existing hosts by itself; the operator takes it over by hand, from doctor or `config.reference.yaml`.
- The template is a second source of truth next to `Default()`; the tests from D7 keep them together.
- Existing files stay without comments until the operator replaces them.

Risks:

- `gpt-6.1-sol` is not available on every plan; a codex sandbox on such an account does not start the model until the operator changes `agent_model.codex`. Codex gives the error message.

## 4. Alternatives considered

- **Implicit: active only what the installation bakes in, the rest a commented-out default** (the first proposal). Rejected: a new version silently changes host behavior.
- **Comments from Go code (`yaml.Node` HeadComment from tags or a table)**: one source, but comment text in Go strings is hard to read and review; the template is what the operator sees, and D7 keeps it next to the structure.
- **A `smith config reference` command instead of a file**: useful, but needs CLI and cheatsheet work; a file on the host is enough and works without smithd. Can come later.
- **Rewrite the existing `config.yaml` with a migration**: the installation never overwrites the operator's file; that rule stays.

## 5. Out of scope

- Migration of existing `config.yaml` files.
- Public documentation and release notes (operator, 29 October 2026: they come separately).
- A default model for claude.

## 6. Questions for the operator (answered on 29 October 2026)

1. Fields that are not read: remove them, while accepting them in old files (D3).
2. `config.reference.yaml`: yes, as built-in documentation (D4).
3. Model for codex: GPT-6.1-Sol; the identifier `gpt-6.1-sol` from the official page (D6).
4. Explicit or implicit: explicit (D1), with the exception for the image (D2) and the doctor row (D5) as a proposal in this ADR.

## 7. Where we are and what comes next

- 30 October 2026: D1 to D8 implemented, uncommitted. `go test -race ./...` and `golangci-lint` pass. The template is `internal/setup/templates/config.yaml`, the renderer `setup.RenderConfig`, the comparison `config.Diff`.
- `smith doctor` from the branch over the reference host's file (30 October 2026): `Configuration` WARN for the three removed keys, `Configuration defaults` PASS with three differences, `sandbox_defaults.egress`, `egress.mode` and `egress.public_ports`, the operator's manual changes.
- Next: commit per the approved plan, `sudo smith install --apply` on the reference host (writes `config.reference.yaml`, `config.yaml` stays), deletion of the three keys from the reference host's file.
- 23 November 2026 (record brought up to date): the change is on `main` (`CHANGELOG.md`, Unreleased). No document records the installation check on the reference host or the deletion of the three keys there.

## 8. Changes during implementation (30 October 2026)

- **Map merging.** yaml.v3 decodes a map from the file into the existing map from `Default()` and adds keys to it instead of replacing it. With `codex` in `Default()`, a file with only `claude` would still run codex on the default model, and `agent_model: {}` could not remove it. `Parse` now sets an empty map before decoding when the file names `sandbox_defaults.agent_model` or `image_refresh.components`, so the map from the file replaces the default one. Test `TestAMapInTheFileReplacesTheDefault`.
- **Notation of nested examples.** The `#` sits at the indentation of every key (`    #claude-code:`), not only the outer one, so a nested line also follows the rule "no space after `#`", and deleting every `#` gives a valid file.
- **List of lock policies removed from the comment.** The proposal listed the lock's current policy per component in the `image_refresh.components` comment; that would go stale as soon as the lock changes, and the operator's file is not overwritten. The comment points to `smith image status`, which shows the policy live.
- **A file without `agent_model` gets the new default.** On the reference host and every host installed before this, `agent_model` is not written, so after an upgrade codex starts on `gpt-6.1-sol` (doctor does not show this as a difference, because the effective value equals the default). Whoever does not want that writes `agent_model: {}`.
