# ADR-0035: Commit signing in the sandbox (SSH signing key with the git-forge profile)

Status: ADOPTED on 30 October 2026 (operator: "let's go with that approach", a key per profile, GitLab in the same scope; "The ADR is approved"); slice 1 (key, storage, registration, CLI) implemented on 30 October 2026, D2/D4/D5 refined during implementation (section 9); slices 2 and 3 (staging and gitconfig in the sandbox, output after `create`/`up`, `smith inspect`) implemented on 3 December 2026, D3 and D6 refined during implementation (section 9); the check against a real forge account, a commit that shows as "Verified", is open (issue #49) | Date: 30 October 2026 | Last amended: 4 December 2026 | Related: ADR-0015 (git-forge profile and token staging), ADR-0021 (git identity in the sandbox; signing was left out of scope there, section 6), ADR-0011 (secret store)

## 1. Context

Dogfooding on 30 October 2026: the agent in the sandbox has the PAT of the git-forge profile (ADR-0015) and the author identity (ADR-0021), but cannot sign a commit. The PAT is a transport credential: it authenticates `git push` and API calls. A commit signature is a local cryptographic operation over a private key that does not exist in the sandbox. On GitHub such commits stand without a badge, and with vigilant mode turned on for the operator's account they show as "Unverified".

Facts (checked against the official documentation on 30 October 2026):

- GitHub: `POST /user/ssh_signing_keys` (`key`, `title`) adds an SSH signing key to the account. A fine-grained token for that carries the account permission "SSH signing keys" (write; in the template URL `git_signing_ssh_public_keys=write`), a classic token the scope `write:ssh_signing_key`. `GET /user/ssh_signing_keys` and `DELETE /user/ssh_signing_keys/{id}` go with the same permission (read and write respectively). **A token can carry account permissions only when the resource owner is the user themselves**; a token whose resource owner is an organization (our case for profiles with an organization `Owner`, e.g. `acme`) cannot register a key.
- GitHub marks a commit as "Verified" when it is signed with a key that is on the account and the committer email is a verified email of that account. Our sandbox already commits with the profile identity as author and committer (ADR-0021 D3), so the email matches without extra work.
- GitHub vigilant mode (the account setting "Flag unsigned commits as unverified", off by default): every commit and tag gets a status. "Verified" when it is signed and the committer is the only author with vigilant mode; "Partially verified" when it is signed but some author who is not the committer has vigilant mode; "Unverified" when the signature cannot be verified or when the commit is unsigned and the committer or some author has vigilant mode. GitHub recommends it only to someone who signs all commits. For us: when it is on, every unsigned agent commit is "Unverified", and with this ADR "Verified", because the author and committer are the same.
- GitLab: `POST /user/keys` (`title`, `key`, `usage_type` = `auth`, `signing` or `auth_and_signing`, optional `expires_at`) adds a key; `GET /user/keys`, `DELETE /user/keys/:key_id`. All it needs is a token authenticated with the `api` scope, which is already in our default set (`GitLabScopes`). "Verified" needs a key on the account with a usage type that allows signing and a committer email that is a verified email of the account.
- Git since 2.34 signs with an SSH key (`gpg.format ssh`, `user.signingkey`, `commit.gpgsign`); GitLab also requires OpenSSH 8.1 or newer and warns that OpenSSH 8.7 has broken signing. The image is Ubuntu 26.04 with git 2.53 and a newer OpenSSH.
- GitHub GraphQL `createCommitOnBranch` creates a commit that GitHub signs itself and marks as "Verified" (changelog 13 September 2021). It works only through the API, not through `git commit` and `git push`.
- Smith today: the profile token is staged at every start as the tmpfs file `/run/smith-git/credential`, root:dev 0640, through `smith-session-init git-credential stage` with a document on stdin (ADR-0015 D2, `internal/sandbox/gitcredential.go`); after that `smithd` writes, as `dev`, `~/.config/git/config` and `~/.config/git/smith/HOST.gitconfig` with the identity (ADR-0021 D4, `internal/sandbox/gitidentity.go`, `internal/gitident`). The secret store (`secrets.Store`) has `Import`, `Replace`, `Resolve`, `Remove` by reference and generation. `RestageGitCredentials` rewrites the staged file in running sandboxes after a profile change.
- OpenSSH refuses a private key with group or world bits ("UNPROTECTED PRIVATE KEY FILE") only when the file belongs to the user who loads it (`sshkey_perm_ok` in `authfile.c` checks `st_uid == getuid()`). A file that belongs to root and is read through the `dev` group passes, just like the staged token. An integration test proves this before the ADR is marked as implemented.

## 2. Decision

### D1. The key is part of the git-forge profile, one per profile

- A GitHub or GitLab forge profile gets an ed25519 key pair for signing. The private key lives in the secret store under its own reference (`git-forge/ALIAS/signing-key`, generation as for the token), the public key (one OpenSSH line, comment `smith ALIAS`), the SHA256 fingerprint and, when smith registers it, the key's id on the forge go into `auth_git_forge` (migration: `signing_public_key`, `signing_key_id`, `signing_registered_at`).
- The key is created by `smithd`, in Go (`crypto/ed25519`, `golang.org/x/crypto/ssh` for the OpenSSH format), without `ssh-keygen` on the host; the private key never touches the host disk outside the secret store.
- `smith auth add --type git-forge` creates the key by default for the `github` and `gitlab` forges; `--no-signing` skips it. A generic forge does not get a key (there is no API for registration and no defined verification).
- `smith auth set ALIAS --signing` creates a key for an existing profile; `--no-signing` removes it from the store and, when smith registered it, from the forge. The key is not tied to the token: `auth import` (token rotation) and `SetGitForgeExpiry` do not touch it.
- A key per profile, not per sandbox or per project: the key is tied to the account the agent pushes with, so it follows the profile just like the identity; one entry on the account per profile, revocation with one click independent of the operator's personal key; the agent cannot sign anything outside the sandbox.

### D2. Registration on the forge: from the CLI with the token in hand, otherwise manually

Registration is done by the CLI, at the moment the token exists outside the secret store (`auth add` and `auth import`), the same as the token check (ADR-0015 D2). `smithd` never calls the forge: it has no route out to forge hosts, and it does not return the token to the CLI. That is why `auth set --signing` on an existing profile creates a key that waits for the next `auth import` or a manual step.

| Forge | When the token can | What the CLI does |
| --- | --- | --- |
| GitHub, resource owner a user, token requested with `git_signing_ssh_public_keys=write` | yes | `POST /user/ssh_signing_keys`, title `smith ALIAS`; `id` and time are recorded through `auth.set` |
| GitHub, resource owner an organization (a profile with an `Owner` that is an organization) or a token without the permission | no | prints the public key and the step: `https://HOST/settings/ssh/new`, key type "Signing Key" |
| GitLab, token with `api` | yes | `POST /user/keys` with `usage_type=signing`, without `expires_at`; `id` is recorded |

- Whether the resource owner is an organization the CLI asks GitHub without a token (`GET /users/{owner}`, public; the `type` field). When it cannot ask, the owner counts as an organization and the manual step follows. Without a repository the owner is the user.
- The template URL of the form for a new GitHub token (ADR-0015 D2) gets `git_signing_ssh_public_keys=write` only when the owner is not an organization; with an organization the permission does not exist on the form, so the command does not ask for it and says right away that the key will go manually. The profile's recorded permissions carry it under the same condition, and a successful registration adds it even when the form was not asked (evidence that the token has it).
- Registration is best-effort: 201 records the id; 401 refuses the token as usual; 403 and 404 (GitHub answers that way to a fine-grained token without the permission) and every other status warn and print the manual step; 422 "key is already in use" (GitLab 400 "has already been taken") means the key is already on some account: a warning without a record. The profile is saved in every case: the key exists, commits will be signed, and "Verified" arrives when the key appears on the account.
- `auth import` registers a key that is not registered (created through `auth set --signing`, or refused with the old token): the form for a new token then asks for the permission too.
- `smith auth signing-key ALIAS` prints the public key to stdout, alone, for manual registration, or `--json` with the fingerprint and the registration.

### D3. Delivery into the sandbox: with the token, over the same channel

- `stageGitCredential`, together with the `credential` document, also stages one file `/run/smith-git/signing/HOST.key` (OpenSSH private key, PEM) for every grant whose profile has a key, root:dev 0640 like the token, through an extended `smith-session-init git-credential stage` (the document on stdin gets a second section, or a second call `signing-key stage HOST`; an implementation detail). `unstage` and `stop` delete everything; `pause`/`unpause` behave as for the token.
- In `~/.config/git/smith/HOST.gitconfig` (ADR-0021 D3, the file that applies through `includeIf` per remote host) `gitident.Plan` gets a signing block:

  ```ini
  [gpg]
  	format = ssh
  [gpg "ssh"]
  	allowedSignersFile = ~/.config/git/smith/allowed_signers
  [user]
  	signingkey = /run/smith-git/signing/github.com.key
  [commit]
  	gpgsign = true
  [tag]
  	gpgSign = true
  ```

  `allowed_signers` (`EMAIL namespaces="git" ssh-ed25519 AAAA... smith ALIAS`, one line per profile with an identity) is written by `smithd` along with the other files, so `git log --show-signature` and `git verify-commit` work in the sandbox too.
- The signature follows the remote host just like the identity: a repository with `origin` on `github.com` signs with the key of the profile for `github.com`, a repository without a remote to the host of some profile stays unsigned (there is no key that would be "Verified" there; `[commit] gpgsign` does not go into the default part of the file). `~/.gitconfig` and the repository config are above it, so the agent or the operator in the sandbox can turn signing off (`git config commit.gpgsign false`).
- A profile with a key but without an identity: the commit is signed, but on the forge it stays "Unverified" because the committer email does not match the account. So `auth add`, when it creates a key and the identity is `none`, says that a signature without an identity does not give "Verified"; `auth check` repeats it as a WARN.
- A failure to stage the key does not stop the start, just like the identity: the commit is then not signed, an event goes to the sandbox log and `smith inspect` says "commit signing: not staged".
- `RestageGitCredentials` after `auth set --signing`/`--no-signing` rewrites both the key and the gitconfig files in running sandboxes, as after an identity change.

### D4. `auth check`

New checks for a git-forge profile on a GitHub or GitLab forge, all local (like the other git-forge checks, `smithd` does not call the forge):

| Check | PASS | WARN | FAIL |
| --- | --- | --- | --- |
| `signing` | key in the store, fingerprint printed | profile without a key ("commits from sandboxes are not signed; `smith auth set ALIAS --signing`") | key in the metadata, but the secret store does not have that generation |
| `signing-registered` | smith recorded the registration (id, date) | registration not recorded (manual step, organization as owner, refused): "if commits show as unverified, add the key at ..." | - |
| `signing-identity` | the profile has an identity | key without an identity: "signed commits show as unverified on the forge" | - |

A check whether the key is still on the account (`GET`) stays out of scope: it would need a token in the CLI or a route out for the daemon.

### D5. Lifecycle

- `auth remove` and `auth set --no-signing` delete the private key from the store and the public one from the metadata; the operator removes the key from the account on the forge manually, the command names the page. Deletion through the API would need the token in hand, which the CLI does not have then.
- The key is not rotated with the token and has no expiry. Key rotation is `auth set --no-signing` then `--signing`, or `--rotate-signing-key` if needed (outside the first slice).
- Sandbox export/import (`internal/sandbox/export.go`) does not carry the key: it is not in the sandbox but in the store, and `start` stages it again.

### D6. Visibility

- `auth inspect ALIAS` gets the rows `signing key:  SSH ed25519 SHA256:... (registered on github.com 2026-10-30)` or `(not registered: add it at https://github.com/settings/ssh/new as a Signing Key)` or `signing key:  none`; `auth list --json` the same in fields. The public key is in `--json` and in `auth inspect --show-signing-key`.
- `create` and `up` print after the `git identity` line `· commit signing on github.com: ssh key SHA256:... (profile gh-acme)`; without a key nothing (there is nothing to report), with a key but without an identity `· commit signing on github.com: key staged, commits show as unverified without a git identity`.
- `smith inspect` (and `--json`) shows the state per host: `signed`, `not staged`, `none`.

## 3. Examples

```text
$ smith auth add gh-personal --type git-forge --host github
...
? Git identity for commits through gh-personal [Alice Jones <alice@personal.example>]
  ✓ stored profile gh-personal, expires 2027-10-30
  ✓ signing key SHA256:Qm7w... registered on github.com as "smith gh-personal"
git identity:  Alice Jones <alice@personal.example>
signing key:   SSH ed25519 SHA256:Qm7w... (registered on github.com)

$ smith auth add gh-acme --type git-forge --host github --owner acme --repo acme/widgets
...
  ✓ stored profile gh-acme, expires 2027-10-30
  · signing key SHA256:9kLp... made; a token owned by an organisation cannot register it.
    Add it once at https://github.com/settings/ssh/new as a Signing Key:
    ssh-ed25519 AAAAC3Nz... smith gh-acme

$ smith auth check gh-acme
  ✓ signing             SSH ed25519 SHA256:9kLp...
  · signing-registered  registration not checked: the token cannot read the account's keys; add the key at https://github.com/settings/ssh/new if commits show as unverified
  ✓ signing-identity    Alice Jones <alice.jones@acme.example>

$ smith up
  ✓ created acme-4
  · git identity: Alice Jones <alice.jones@acme.example> (profile gh-acme)
  · commit signing on github.com: ssh key SHA256:9kLp... (profile gh-acme)
```

In the sandbox:

```text
dev@acme-4:~/smith$ git commit -m "feat: ..."
dev@acme-4:~/smith$ git log -1 --show-signature
Good "git" signature for alice.jones@acme.example with ED25519 key SHA256:9kLp...
```

## 4. Consequences

Positive:

- The agent's commits are "Verified" on GitHub and GitLab without the operator's personal key entering the sandbox; the key is visible on the account as a separate entry `smith ALIAS` and is revoked independently.
- The same channel as the token: nothing on the host outside the secret store, the tmpfs disappears with `stop`, no new image for the git part (extending `smith-session-init` needs an image rebuild, see the risks).
- The signature follows the remote host through the existing `includeIf`, so it also works for repositories the agent clones itself.
- An operator with vigilant mode no longer sees "Unverified" on the agent's commits.

Negative:

- A profile whose token belongs to an organization (company) needs one manual step: the public key in the account settings. `auth check` cannot verify it, only remind.
- One more database migration and a new `smithd`; an old CLI with a new daemon works (the fields are optional), a new CLI with an old daemon gets `skewError` for `--signing`.
- Extending `smith-session-init` (staging a second file) needs a new image; a sandbox with an old image gets a clear error, as today for `git-credential stage`, and the start goes on without signing.

Risks:

- Two profiles that share an account (e.g. personal and company on the same GitHub account) register two keys on the same account; GitHub allows that, and a 422 for the same key cannot happen because the keys are different.
- A repository with remotes to two hosts signs with the key of the last matched `includeIf` block, the same as the identity (ADR-0021 risks).
- The agent can turn signing off in `~/.gitconfig`; that is by design (the operator's and the agent's settings are stronger), and `auth check` does not see into the sandbox.
- The OpenSSH version in the image: GitLab says 8.7 has broken signing; image refresh (ADR-0027) does not pin OpenSSH, so the signing integration test stands as a guard.

## 5. Alternatives considered

- **GitHub GraphQL `createCommitOnBranch`**: GitHub signs itself and marks "Verified", without a key. It bypasses `git commit` and `git push`: the agent would send files through the API, without local history, rebase and hooks. It stays as a fallback for tools that work through the API anyway, not for a coding agent.
- **Forwarding the operator's SSH or GPG agent into the sandbox**: the agent would sign with the operator's personal key, which erases the difference between the agent and the operator on the account, and it works only while the operator's session is alive (sandboxes run without it). Rejected.
- **Importing the operator's own key into the profile**: the same problem of telling apart and revocation; a key that smith created is revoked without harm to the operator.
- **GPG key instead of SSH**: GitHub and GitLab support both, but GPG needs `gpg` in the image, a keyring in the sandbox home and a uid with an email; the SSH format works directly from a file with `ssh-keygen -Y` and already has everything in the image.
- **A key per sandbox**: every sandbox would add an entry to the account (and delete it on `destroy`), which needs a permission that a company token does not have; per profile it is one entry, once.
- **A key per project**: a project can have several forge profiles with different accounts; the key must be on the account that is pushed with, which is the profile.

## 6. Out of scope

- Generic forge (Gitea, Forgejo, a standalone git server): no key is created; if needed, it is created without registration and the operator adds it manually.
- Push signing (`push.gpgSign`) and tag signing through a separate policy; `[tag] gpgSign` goes with the commit as a simple default.
- The agent as committer, separate from the operator as author (ADR-0021 section 6); when it comes, GitHub "Verified" then needs the committer email to be the email of the account the key belongs to, so that is solved together.
- Signature verification on smith's side (e.g. `smith fetch` refuses an unsigned commit): nothing; the forge shows the status.

## 7. Implementation

Slice 1 (30 October 2026, branch `feat/commit-signing`): key, storage, registration and CLI.

| Part | Where |
| --- | --- |
| Key generation (ed25519, OpenSSH PEM), fingerprint, `allowed_signers` line | `internal/gitsign` (`Generate`, `ParsePublic`, `Fingerprint`, `AllowedSigner`); the test signs and verifies with the real `ssh-keygen -Y` |
| Storage with the profile (D1) | migration `0026_git_forge_signing.sql` (`signing_public_key`, `signing_generation`, `signing_key_id`, `signing_registered_at` in `auth_git_forge`, schema 26); `store.GitForge`; `auth.GitForgeSpec.Signing` (`SigningKey`); private key under the reference `<secret_ref>-signing` |
| Service | `internal/auth/signing.go`: `makeSigningKey` in `Add` (except `NoSigning` and generic forge), `SetSigning`, `SetSigningRegistered` (adds the permission), `SigningPrivateKey` (for slice 2), `signingChecks`; `Remove` deletes the key too |
| Forge API (D2) | `internal/gitforge/signing.go`: `RegisterSigningKey` (GitHub `POST /user/ssh_signing_keys`, GitLab `POST /user/keys` with `usage_type=signing`), `OwnerIsOrg` (`GET /users/{owner}`), `CanRegisterSigningKey`, `SigningKeyURL`, `WithSigningPermission`; the `Verifier` interface carries both methods |
| API | `GitForgeParams.NoSigning`; `AuthSetParams.Signing`, `AuthSetParams.SigningKeyID`; `auth.set` with `Signing` restages running sandboxes |
| CLI | `auth add --no-signing`, registration after saving (`cmd/smith/auth_signing.go`), `auth import` registers an unregistered key, `auth set --signing/--no-signing`, `auth signing-key ALIAS`, the `signing key` row in `auth inspect`; cheatsheet (120 nodes) |
| Evidence | `internal/gitsign` (ssh-keygen), `internal/gitforge` (fake server: 201, 401, 403/404, 422, GitLab 201/400/403, `OwnerIsOrg`), `internal/store` (round trip, upgrade from schema 25), `internal/auth` (`TestGitForgeSigning`), `cmd/smith` (`TestAuthAddGitForgeSigning`: user, organization, unclassified owner, 403, duplicate, `--no-signing`, `auth set`, `import`, `signing-key`, GitLab, generic, claude profile) |

Slices 2 and 3 (3 December 2026, branch `feat/commit-signing-in-sandbox`): staging, git configuration and visibility. What differs from D3 and D6 is in section 9.

| Part | Where |
| --- | --- |
| Key document and the staged files | `internal/gitsign/keydoc`: the JSON document `{"keys":[{"host","private_key"}]}`, strict parsing, `Path(host)` = `/run/smith-git/signing/HOST.key`, `ConfigPath(host)` and `GitConfig(host)` = the signing block in `/run/smith-git/signing/HOST.gitconfig`; standard library only, because the image helper links it |
| Staging in the image (D3) | `internal/sessioninit/gitsigning.go`: `smith-session-init git-signing stage --gid GID` (document on stdin; per host the key and the signing configuration, root:GID 0640 below a 0750 directory; the document is the whole set) and `git-signing unstage`; the directory and file helpers are shared with `git-credential`. Needs an image rebuild |
| Root allowlist | `rootAllowed` of the container and the VM executor accepts `git-signing stage` and `unstage` |
| Staging from the daemon (D3) | `internal/sandbox/gitsigning.go`: `stageGitSigning` runs inside `applyGitIdentity`, so a start, an unpause and the restage after `auth set`, `auth import` and a grant change all stage the keys before the git configuration is written; a failure is a warning in the daemon log, unstages what was there and never stops the start. `RestageGitCredentials` takes the project of a revoke |
| Git configuration (D3) | `gitident.Plan.Signing` (`HostSigning` per host: profile, fingerprint, public key, state); `Plan.Files` writes the include of the staged configuration into `smith/HOST.gitconfig` for a host whose profile has a key, and `smith/allowed_signers` |
| What the agent is told | `gitident.SigningNote`, computed at a launch from the keys in the runtime (`agentGitNote`) and carried in `agent.Spec.GitNote`: the Claude adapter appends it to its environment rule, the Codex adapter passes it as `-c developer_instructions=...` |
| Visibility (D6) | `SandboxInfo.GitIdentity.Signing` with the state observed in the running runtime by a start and an explicit inspect (`infoWithSigning`); `cmd/smith/commitsigning.go`: the line after `create --start` and `up`, the warning after `start`, the lines of `smith inspect`; cheatsheet |
| Evidence | `internal/gitsign/keydoc` (round trip, strict parsing, no key in an error text); `internal/sessioninit` (modes, the whole set, symbolic links refused); `internal/gitident` (`TestFilesIncludeTheStagedSigningConfiguration`, and `TestFilesMakeGitSignAndVerify` with a real git and ssh-keygen: a signed commit verified through `allowed_signers`, a tag with a message signed and verified (an empty message too), a tag without one refused, `git tag --no-sign` lightweight, a repository without a remote on the host unsigned, `~/.gitconfig` turns signing off, a home whose staged files are gone commits unsigned); `internal/sandbox` (`TestStartStagesTheSigningKeyAndRestageFollowsTheProfile`, which also covers a failed staging and a revoke; `TestStartWithoutSigningSupportStillStartsAndKeepsTheSigningBlockOut`; `TestProfileWithoutAKeyStagesNothing`); `cmd/smith` (`TestCreateAndInspectShowCommitSigning`); `tests/integration` (`TestIntegrationCommitSigningInSandbox`: the real interactive image with git 2.53 and OpenSSH 10.2, the key read as the sandbox user from a root-owned 0640 file, `git verify-commit` and `git verify-tag`, a tag without a message refused at once, `--no-signing` and `--signing` on a running sandbox, a start after the key was removed); `internal/gitident` `TestSigningNoteTellsTheAgentHowToTag`, `internal/agent/claude` and `internal/agent/codex` (`TestGitNoteReachesCodexAsDeveloperInstructions`) for the note |

Still open: a commit pushed from a sandbox that shows as "Verified" on GitHub and on GitLab, checked by the operator with a real account (issue #49), and a VM sandbox with a key.

### Implementation plan (from the adoption)

| Part | Where |
| --- | --- |
| Key generation, OpenSSH format, fingerprint, `allowed_signers` line | new package `internal/gitsign` (`Generate`, `Fingerprint`, `AllowedSigner`) |
| Storage with the profile (D1) | migration `00NN_git_forge_signing.sql` (`signing_public_key`, `signing_key_id`, `signing_registered_at` in `auth_git_forge`); `auth.GitForgeSpec.Signing*`; reference `git-forge/ALIAS/signing-key` in `secrets.Store` |
| Registration (D2) | `internal/gitforge`: `RegisterSigningKey`, `ListSigningKeys`, `DeleteSigningKey` for GitHub (`/user/ssh_signing_keys`) and GitLab (`/user/keys`, `usage_type=signing`); the template URL gets `git_signing_ssh_public_keys=write` without `target_name` |
| Staging (D3) | `smith-session-init git-credential stage` also accepts keys per host (`images/*/context`, image rebuild); `internal/sandbox/gitcredential.go` sends them with the document; `unstage` deletes `signing/` |
| gitconfig (D3) | `gitident.Plan` gets `Signing map[host]keyPath` and `AllowedSigners`; `Plan.Files` writes the block and `allowed_signers`; `internal/sandbox/gitidentity.go` passes them on |
| API and CLI (D1, D2, D4, D6) | `AuthSetParams.Signing *bool`, `GitForgeParams.NoSigning`; `auth add --no-signing`, `auth set --signing/--no-signing`, `auth inspect --show-signing-key`, `auth check` checks, the line after `create`/`up`, `smith inspect`; `docs/CLI_CHEATSHEET.md` in the same commit (Rule 2) |
| Evidence | `internal/gitsign` tests (a key that `ssh-keygen -Y sign` accepts, `allowed_signers` that `ssh-keygen -Y verify` accepts); gitforge tests with a fake server (201, 401, 403, 422, GitLab 201 with `usage_type`); store round trip and upgrade; sandbox service (file staged root:dev 0640, restage after `auth set`); integration test on the dev daemon with a real image: `git commit` as `dev` gives a signature that `git verify-commit` accepts with `allowed_signers`, a repository without a remote stays unsigned, after `--no-signing` the commit is not signed |

Order of the slices: (1) `gitsign` + store + `auth add`/`auth set` with registration and the manual printout; (2) staging and gitconfig with an image rebuild; (3) `auth check`, `inspect`, the `create`/`up` line. Each slice is its own PR with the cheatsheet when it changes the CLI.

## 8. Sources

- GitHub REST: [SSH signing keys](https://docs.github.com/en/rest/users/ssh-signing-keys), checked on 30 October 2026
- GitHub: [Permissions required for fine-grained personal access tokens](https://docs.github.com/en/rest/authentication/permissions-required-for-fine-grained-personal-access-tokens), the account permission "SSH signing keys"
- GitHub: [Managing your personal access tokens](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens), template URL parameters, `git_signing_ssh_public_keys`, account permissions only when the user is the owner
- GitHub: [About commit signature verification](https://docs.github.com/en/authentication/managing-commit-signature-verification/about-commit-signature-verification) and [Displaying verification statuses for all of your commits](https://docs.github.com/en/authentication/managing-commit-signature-verification/displaying-verification-statuses-for-all-of-your-commits) (vigilant mode)
- GitHub: [Telling Git about your signing key](https://docs.github.com/en/authentication/managing-commit-signature-verification/telling-git-about-your-signing-key), git 2.34
- GitHub Changelog, 13 September 2021: [A simpler API for authoring commits](https://github.blog/changelog/2021-09-13-a-simpler-api-for-authoring-commits/), `createCommitOnBranch`
- GitLab: [User SSH keys API](https://docs.gitlab.com/api/user_keys/), `usage_type`
- GitLab: [Sign commits with SSH keys](https://docs.gitlab.com/user/project/repository/signed_commits/ssh/), conditions for "Verified", OpenSSH 8.1 and 8.7

## 9. Addenda

### 30 October 2026: registration from the CLI, local checks, manual deletion on the forge

While implementing slice 1 it turned out that `smithd` has no route to forge hosts (the gateway probe goes through its own egress token only for gateway routes) and that it does not return the token to the CLI. So D2 says that the CLI does the registration with the token in hand (`auth add`, `auth import`), that `auth set --signing` creates a key that waits for the next `auth import` or a manual step, that the checks in D4 are local (the recorded registration instead of a `GET` to the forge), and that the key is removed from the account manually (D5). Whether the GitHub owner is an organization the CLI asks with a public `GET /users/{owner}`, without a token, because the owner is derived from the repository and can also be the user themselves. The command `smith auth signing-key ALIAS` was added. The rest of the decision stands.

### 3 December 2026: slices 2 and 3, what the implementation settled

- **A subcommand of its own, not a second section of the credential document (D3).** The keys go through `smith-session-init git-signing stage`, with a JSON document that holds every key of the sandbox. A supervisor from an image built before this refuses the unknown subcommand and leaves the staged token as it is; a second section in the credential document would have made that supervisor refuse the token too.
- **The signing block is staged with the key, and the home only includes it (D3).** D3 put the block into `~/.config/git/smith/HOST.gitconfig`. That file is in the sandbox user's persistent home, and the key is on a tmpfs: a block there outlives the key, and with `commit.gpgsign = true` and a `user.signingkey` that names a missing file git refuses every commit. A start that ends before the configuration is rewritten (a credential that cannot be staged, a key removed while the sandbox was stopped and an image that cannot take the new state) would leave such a block. So the supervisor writes `/run/smith-git/signing/HOST.gitconfig` next to `HOST.key`, after the key and removed before it, and the home file carries `[include] path = /run/smith-git/signing/HOST.gitconfig` for every host whose profile has a key. Git skips an include that is not there, so a runtime without the key commits unsigned, as before, whatever the home says.
- **Tags are signed, as D3 says, and a signed tag takes a message (operator, 4 December 2026).** With `[tag] gpgSign = true` every new tag is a signed, annotated tag, and such a tag has a message. `git tag NAME -m MESSAGE` and `git tag -a NAME -m MESSAGE` sign, and an empty message (`-m ""`) is accepted. A plain `git tag NAME` is refused by git and makes nothing: "Please supply the message using either -m or -F option", or "fatal: no tag message?" under `GIT_EDITOR=true`, which Claude Code sets. `git tag --no-sign NAME` makes a lightweight tag; a lightweight tag cannot be signed, because it is a ref without an object that could hold the signature. The image holds no editor, so the refusal comes at once and nothing waits for input (checked in the image with git 2.53 and on the reference host with git 2.56). A first version of this slice left `[tag]` out so that a plain `git tag NAME` kept working; the operator chose the signed default of D3. Two alternatives were not taken: `tag.forceSignAnnotated` leaves `git tag -a NAME -m MESSAGE` unsigned, the form agents write most; and a wrapper around git that answers a plain `git tag` with advice repeats what git already does and is bypassed by whatever calls `/usr/bin/git` or a git library.
- **The agent is told (operator, 4 December 2026: "add an explanation of these git commands to the agent's instructions in the sandbox").** A launch in a sandbox that signs carries a short note (`gitident.SigningNote`): in which repositories git signs, and the three forms of `git tag` above. Claude Code gets it at the end of `rules/smith/environment.md`, which Smith rewrites at every launch. Codex gets it as the configuration override `developer_instructions` ("additional developer instructions injected into the session" in its configuration reference), because its global `AGENTS.md` belongs to the agent setup or to the sandbox. The note names the hosts whose key is in the runtime at the launch; a key made or removed while the agent runs reaches git at once and the note at the next launch. The comment of the staged configuration file says the same. The note is context about the sandbox in Smith's reserved rule, not a policy: the agent's own git configuration stays above Smith's.
- **A failed staging removes what was staged before.** A restage that cannot place the new set (the supervisor fails, the secret store does not answer for every key) unstages: an earlier key left in place would keep signing under a fingerprint the profile no longer shows.
- **A key without an identity (D3).** The profile's host file is then written for the include alone. `allowed_signers` gets no line for it, since the line needs the committer email, so `git log --show-signature` does not verify such commits in the sandbox.
- **`allowed_signers`** is written whenever a granted host could sign, with or without a key, so that a removed key leaves it. An email with `*`, `?`, `!` or `,` gets no line: the field is a pattern list.
- **The failure is a daemon log warning, not a sandbox event (D3).** `smith inspect` and the lines below carry it to the operator and name the log.
- **The state is observed, not recorded (D6).** A start and an explicit `smith inspect` ask the running runtime whether the sandbox user can read each host's key and its staged configuration: `signed`, `not staged` or `none` (the profile has no key). Every other view (the result of another lifecycle command, a lookup by another command) does not ask, because the answer costs an exec per host, and leaves the state of a profile with a key empty. A sandbox that does not run has no state either, because the tmpfs with the key is gone; the JSON field is then left out and the text says that the key is staged when the sandbox starts. A paused sandbox cannot be asked and says so. `signed` does not look into `~/.gitconfig` or a repository, where the sandbox user may have turned signing off.
- **The line comes after the start, not after the `git identity` line (D6).** Only the started runtime shows whether the key arrived. `create --start` and `up` print `· commit signing on HOST: ssh key SHA256:... (profile ALIAS)` after the start step, a `create` without a start prints it with `staged when the sandbox starts`, and a plain `start` prints only the warning `! commit signing on HOST: not staged, commits are not signed: ...` with the remedy (rebuild the image, `smith upgrade NAME`).
- **The text for a key without an identity** is "the profile has no git identity, so the forge may show the commits as unverified", not "show as unverified": the sandbox then commits under its default identity, and when that email is a verified email of the same account the forge verifies the commit.
- **`auth inspect --show-signing-key` (D6) was not built.** `smith auth signing-key ALIAS` prints the key, and `auth inspect --json` carries it.
- **A revoke reaches the running sandboxes.** `smith project auth revoke` was meant to take the token out of the project's running sandboxes at once (ADR-0015), and did not: the restage looked up the projects that grant the profile after the grant was gone. With a private key in the same place this had to hold, so the revoke now names its project to the restage, and the token, the key and the include leave the running sandboxes.
- **Host names** in the key document are letters, digits, dots, hyphens and underscores, at most 230 bytes: they name files and stand in a git configuration.
- **Helper pin (ADR-0042 D3).** `smith-session-init` changed, so the tree no longer matches `components.smith-helpers` of the lock. A development install needs `--allow-unpinned-helpers` until the pull request of the next release records the pins.
- **Not checked:** the VM backend (the supervisor and OpenSSH are the same binaries as in the container image, but no VM sandbox was run with a key), a commit that shows as "Verified" on a real forge account, and a running Codex with the note (`developer_instructions` is in the configuration reference and in the 0.166.0 binary; no Codex conversation was run with it).
