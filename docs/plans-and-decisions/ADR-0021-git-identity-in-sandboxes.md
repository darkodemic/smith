# ADR-0021: Git identity in the sandbox (with the git-forge profile, shared per project, from the host)

Status: ADOPTED and implemented (11 October 2026, operator: "Fine, that is a good solution for us"; D1 to D7 implemented, section 7) | Date: 11 October 2026 | Related: ADR-0015 (git-forge profile and token staging), ADR-0019 (local repository through `smith up`), ADR-0018 (`smith up`, `smith init`)

## 1. Context

Trial on the reference host on 10 October 2026: in sandbox `smith-trial-git2-1` the agent stopped before its first commit and asked "Git identity is not set, under which name/email should I make the commit?". The same would happen in every sandbox, also with a repository cloned from GitHub.

Facts (verified on 10 October 2026 in the code and on the reference host):

- The sandbox is the account `dev` with its own home volume. The image's system gitconfig has only `credential.helper` (`images/interactive/Dockerfile`), and smith never writes `user.name` or `user.email`. The only fixed identity is `smith <smith@localhost>` for the temporary snapshot of uncommitted changes in `internal/localrepo`, which never becomes an agent commit.
- The git-forge profile (ADR-0015) stores host, forge, owner, `username` (the transport user name, e.g. `x-access-token`, not the commit author), repositories, permissions and expiry. There is no author identity.
- A project may have at most one git-forge profile per host (`gitCredentialRecords` refuses two), so the host determines the profile uniquely.
- The operator uses different emails for work (`@acme.example`) and personal use (`@personal.example`). His `~/.gitconfig` has one identity and no `includeIf` rules, so the identity from the host alone does not tell work from personal.
- GitHub ties a commit to an account by the author email.
- Git since version 2.36 has `includeIf "hasconfig:remote.*.url:..."`: part of the configuration applies only in a repository where some remote matches the pattern. The image is Ubuntu 26.04 with a newer git.
- `smithd` already writes files into the sandbox home as `dev` on every start (`writeSandboxFile`: the `gh` shim, `smith-agent`), without a new image.

The operator replaced the first proposal (identity only from the host) with his own: the identity goes with the git-forge profile, because that way it follows the account the agent pushes with. Fallback sources cover repositories without an `origin` and folders without git, which have no profile.

## 2. Decision

### D1. The identity is an optional part of the git-forge profile

- The profile gets `git_name` and `git_email`, both or neither.
- `smith auth add --type git-forge` gets `--git-name` and `--git-email`. Without them, on a terminal, it asks once: `? Git identity for commits through ALIAS [Name <email>]`, with a suggestion from `git config user.name` and `user.email` of the folder the command runs in (so an `includeIf` from the host applies too). Enter accepts the suggestion, `none` leaves the profile without an identity. Without a terminal and without the flags the profile stays without an identity and the command says so.
- Validation: name 1 to 200 characters, email up to 254 characters with exactly one `@`, no spaces, `<`, `>` or control characters in either.
- The identity is not a secret: `auth inspect` and `auth list --json` show it.

### D2. `smith auth set` changes the identity of an existing profile

- `smith auth set ALIAS --git-name NAME --git-email EMAIL` sets the identity, and `--no-git-identity` deletes it. For now only for git-forge profiles.
- Today there is no command that changes profile data (`auth import` changes only the token), so this is a new command; later it can take other fields too.
- Running sandboxes get the new identity at once, the same way as a rotated token (`RestageGitCredentials`).

### D3. Order in the sandbox

Git's order applies, from strongest:

| Source | Who writes it | Applies to |
| --- | --- | --- |
| repository config (`.git/config`) | the agent, or `smith up` for an identity set on the host only for that repo (D5) | that repository |
| `~/.gitconfig` | the agent or the operator in the sandbox (`git config --global`) | the whole sandbox |
| `~/.config/git/config` | `smithd`, on every start (D4) | the whole sandbox, below `~/.gitconfig` |

In the file `smithd` writes:

1. For each git-forge profile of the project that has an identity: `includeIf "hasconfig:remote.*.url:https://HOST/**"` (and the ssh forms `git@HOST:*/**`, `ssh://git@HOST/**`) includes a file with that identity. In git's glob `**` crosses `/` only as a whole path component, so the scp form needs `*/**`. A repository with an `origin` on `github.com` thus gets the identity of the profile for `github.com`, also when the agent clones it itself later.
2. The default `[user]`, for repositories without a remote to the host of some profile and for folders:
   1. the identity that all git-forge profiles of the project with an identity share (the identity follows the project);
   2. otherwise the identity from the host that the CLI sent at creation (D6);
   3. otherwise nothing, so the agent asks as it does now.

A change by the operator or the agent in the sandbox (`~/.gitconfig` or the repository config) always wins over what smith writes.

### D4. Delivery: `smithd` writes the file on every start

- After token staging, and before the clone and before the agent, `smithd` writes `~/.config/git/config` as `dev`, and for each host `~/.config/git/smith/HOST.gitconfig`. The file carries a comment saying smith writes it and that one's own settings go in `~/.gitconfig`.
- If `~/.gitconfig` does not exist, `smithd` creates an empty file with a comment. Otherwise a git `--global` write goes to the XDG file when `~/.gitconfig` does not exist, so the next start would overwrite what the agent wrote.
- Without an identity the file keeps only the comment, so an identity written earlier disappears.
- A failed write does not stop the start (like the `gh` shim): without the file the agent asks, as it does now.
- No new image and no file on the host; the values are in gitconfig quotes, with `\` and `"` escaped.

### D5. `smith up` carries over an identity set only for the repository

If the checkout on the host has an identity in its config (`git config --local user.name` and `user.email`), `up` writes it into the config of the same repository in the sandbox. That is the operator's explicit choice for that repository and in git it wins over everything else. Other local settings are not carried over.

### D6. The identity from the host goes with sandbox creation

- `smith create` and `smith up` read `git config user.name` and `user.email` in the bound folder (without one, in the current folder) and send them with `sandbox.create`. When either of the two is missing, they send nothing.
- `smithd` keeps them in the sandbox policy, so they apply after `stop`/`start` too; no file is created on the host.

### D7. Visibility

- After creation `create` and `up` print one line, e.g. `· git identity: Alice Jones <alice@personal.example> (from ~/.gitconfig)`. When the project's profiles share an identity, that is the only line (`(profile gh-acme)`); otherwise one line per host follows: `· git identity on github.com: Alice Jones <alice.jones@acme.example> (profile gh-acme)`. Without an identity: `· no git identity: the agent asks whom to commit as; ...`.
- `smith inspect` (and `--json`) shows the same; `auth inspect` shows the profile's identity.

## 3. Examples

```text
$ smith auth add gh-acme --type git-forge --host github
...
? Git identity for commits through gh-acme [Alice Jones <alice@personal.example>] Alice Jones <alice.jones@acme.example>
  ✓ stored profile gh-acme, expires 2027-10-11
...
git identity:  Alice Jones <alice.jones@acme.example>

$ smith auth set gh-personal --git-name "Alice Jones" --git-email alice@personal.example
  ✓ gh-personal commits as Alice Jones <alice@personal.example>

$ smith up
  ✓ created acme-3
  · git identity: Alice Jones <alice.jones@acme.example> (profile gh-acme)
```

The file in the sandbox of a project that has `gh-acme`:

```ini
# Written by smithd on every start (ADR-0021). Your own settings go in
# ~/.gitconfig or in a repository, which override this file.
[user]
	name = "Alice Jones"
	email = "alice.jones@acme.example"
[includeIf "hasconfig:remote.*.url:https://github.com/**"]
	path = smith/github.com.gitconfig
[includeIf "hasconfig:remote.*.url:git@github.com:*/**"]
	path = smith/github.com.gitconfig
[includeIf "hasconfig:remote.*.url:ssh://git@github.com/**"]
	path = smith/github.com.gitconfig
```

## 4. Consequences

Positive:

- The agent commits without asking, under the email of the account it pushes with; work and personal do not mix even when the host has one identity.
- Covers `smith create` without a folder, repositories the agent clones itself and repositories without an `origin`.
- No new image; an identity change also reaches running sandboxes.

Negative:

- By author, an agent commit looks like the operator's (the committer too); telling them apart is left for later (section 6).
- A database migration (two columns in `auth_git_forge`) and a new `smithd`: a new CLI with an old daemon refuses fields the daemon does not know, so both are installed together (`bin/smith setup`).
- `~/.config/git/config` in the sandbox belongs to smith and is overwritten on every start.

Risks:

- A remote with a host not in the form from D3 (e.g. a port in the URL) does not get the profile's identity, but the default one.
- A repository with remotes to two hosts gets the identity of the last matching `includeIf` block.

## 5. Alternatives considered

- **Only the identity from the host** (the first proposal): the operator's single identity would write the personal email into work repositories too, and `smith create` without a folder would have nowhere to read it from. It stays as a fallback (D3, step 2.2).
- **Only the profile's identity**: a repository without an `origin` and a folder without git have no profile, and exactly that case raised the question.
- **Identity per project (`smith project set --git-name ...`)**: one more step for each project; can come later as a manual change, if needed.
- **`up` writes the identity into each repository over SSH**: does not cover `create` or repositories the agent clones later; `includeIf` covers both.
- **`GIT_AUTHOR_*` in the agent environment**: the environment is fixed for the whole process, does not follow the host per repository, and would also override an identity the operator set in the repository.

## 6. Out of scope

- The agent as committer (e.g. `claude (smith-trial-git2-1)`) with the operator as author: postponed until the operator asks for it.
- Identity per project as a manual change.
- Commit signing (GPG or SSH key).
- Identity for profiles that are not git-forge.

## 7. Implementation (11 October 2026)

| Part | Where |
| --- | --- |
| Identity, validation, parsing `Name <email>`, choice per D3, files | `internal/gitident` (`Identity`, `New`, `Parse`, `Decide`, `Plan.Files`) |
| Storage with the profile (D1) | migration `0014_git_forge_identity.sql` (`git_name`, `git_email` in `auth_git_forge`); `auth.GitForgeSpec.GitName/GitEmail`, `putGitForge`, `SetGitIdentity` without raising the metadata revision |
| API | `GitForgeParams.GitName/GitEmail`, method `auth.set` (`AuthSetParams`), `CreateRequest.GitIdentity` and `Policy.GitIdentity`, `SandboxInfo.GitIdentity` |
| Delivery (D4) | `internal/sandbox/gitidentity.go`: after token staging on every start (a failure is only logged) and in `RestageGitCredentials` (after `auth set`, `import`, `enable`, `disable`); `~/.gitconfig` is created only when it does not exist |
| Identity from the checkout (D5) | `localrepo.Checkout.Identity` from `git config --local`, written in `FinishScript` |
| Identity from the host (D6) | `createStep` reads `git config user.name/user.email` in the bound folder and sends it; the source (`--show-origin`) goes into the output |
| CLI (D1, D2, D7) | `auth add --git-name --git-email` and the terminal question, `auth set`, the `git identity` row in `auth inspect` and `smith inspect`, output after `create`/`up`; an old daemon that does not know the field gives a version skew error (`skewError`) |

Finding during implementation: in git's glob `**` crosses `/` only as a whole path component, so `git@HOST:**` does not match `git@HOST:owner/repo`; the pattern is `git@HOST:*/**` (a test with real git also covers the group `group/sub/repo`).

Evidence: `internal/gitident` tests with real git (every remote form gets the right identity, `~/.gitconfig` and the repository config take precedence, a name with quotes), store (round trip, upgrade from schema 13), auth service, sandbox service (files as `dev`, restage after a change and a deletion, `~/.gitconfig` untouched, a bad identity refused), CLI (flags, the question, `none`, repeated input, `auth set`, output after `create`, `inspect`), localrepo (an identity from the checkout with an apostrophe in the name reaches the sandbox). The integration test `TestIntegrationM13fGitIdentity` on the dev daemon with the real image (git 2.53.0): a real `git commit` as `dev` over SSH carries the profile's identity in a repository on `github.com` and without a remote, `git config --global` goes to `~/.gitconfig`, and after `auth.set` without an identity the commit carries the operator's identity from the create request; `TestIntegrationM10aGitCredentialStagedIntoSandbox` still passes.

## 8. Addendum, 23 November 2026 (later decisions)

- Section 4 names `bin/smith setup` as the command that installs a new `smith` and `smithd` together. Since ADR-0025 D9 that command is `smith install`; `smith setup` is the command group for agent setups.
- Section 6 leaves commit signing out of scope. It is decided in ADR-0035: an SSH signing key with the git-forge profile. Staging that key into the sandbox, which adds a signing block to the per-host files of D3 and D4, is not implemented yet (ADR-0035, section 7).
