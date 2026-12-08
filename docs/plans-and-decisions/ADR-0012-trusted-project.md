# ADR-0012: Trusted Project entity instead of a label

Status: ADOPTED (derived from `docs/specs/pre-v1-auth/HANDOVER.md` chapter 9, confirmed on 6 September 2026) and implemented | Date: 6 September 2026

## Context

`Session.Project` is today a free label set by `smith create --project`. Pre-v1 auth and BYO require a trusted `Project` with a stable ID, a trust domain (work/personal), a repo association approved by the operator and grants to auth/AI profiles. A repo file, an `origin` URL or a label must not determine the Project, because the agent can change them.

## Decision

- `Project` becomes an entity in the registry (`projects`: ID, name, trust domain, approved repo association, revision). The session gets `project_id` (nullable); the existing label stays as `project_label` so that today's calls work and the migration is additive.
- `smith create --project NAME` references a registered Project; an unknown name is an error with instructions for `smith project add`. A session without a Project may exist, but a managed agent launch with an auth profile requires a Project with a grant (`PROJECT_NOT_AUTHORIZED`).
- Grants bind to stable IDs and revisions, not to aliases; rename does not carry the grant over, remove and recreate of the same name gives a new ID. Note of 23 October 2026 (finding B9 of the code review): today no mutation changes `MetadataRevision` (expiry and git identity keep it on purpose), so re-approval on a metadata change is a hook for a future mutation of the route or the profile kind; the check in the resolver stays for that reason.
- The repo `.smith.yaml` can only select and narrow within the host grants (`effective = host_grants INTERSECT repo_restriction`, an empty set is deny-all).

## Consequences

- M8a introduces the table and the CLI `smith project add|list|show`, `smith project auth allow|apply|explain`.
- `CreateRequest.Project` in M7.5 stays a label; it changes into a reference in M8a with a test that covers both forms.

## Terminology note (8 September 2026)

The word **session** in this document means what since ADR-0015 is called a **sandbox**: one isolated environment with its own volumes and boundary, in which one runtime runs (a container or a microVM). The text was not rewritten, because it describes the decision as it was made; the vocabulary is fixed in ADR-0015.

## Addendum, 23 November 2026 (what differs today)

- The trust domain is not used: `--trust-domain` was removed from the CLI on 9 September 2026 (ADR-0015, revision of Decision 2); the columns stay and new records leave them empty.
- An unregistered name given to `smith create --project` is not an error at create. It stays a label without grants (`internal/sandbox/create.go`), and the refusal comes at the managed agent launch, as the same bullet says. The columns on the table `sandboxes` are `project` (the label) and `project_id`.
- Without `--project` the project comes from `SMITH_PROJECT` or from the binding of the folder (ADR-0018 D1).
