# Specification streams

The basis is the starting specification `../HANDOVER.md` (v2.1, not updated since; where it diverges, the code and the ADRs take precedence) with the ADRs in `../plans-and-decisions/`. Here are the additions that take precedence only in the areas they explicitly change. The names of commands, tables and types in them are a contract, not a claim that they already exist in the code.

| Stream | Files | Status | Milestone | Tests |
| --- | --- | --- | --- | --- |
| Pre-v1 auth: auth profiles, project policy, manual switch | `pre-v1-auth/HANDOVER.md`, `pre-v1-auth/PLAN.md` (AP0-AP5) | ADOPTED, required for v1 | M8a | C01-C48 |
| ACP-1.0: agent configuration profiles | not in this repository | SUPERSEDED by ADR-0025 (11 October 2026); code removed, IDs withdrawn (`retired`) | M8b, replaced by M14 | ACP-T001-T055 (withdrawn), replacement SET01-SET21 |
| Post-MVP BYO AI: OpenCode and BYO API | `post-mvp-byo-ai/SPEC.md`, `post-mvp-byo-ai/PLAN.md` (BY0-BY5) | PLANNED, post-MVP, does not block v1 | after M9 | BYO01-BYO56 |

The pre-v1 auth documents ask for a baseline record and a progress record under `observations/`. Those were working records of the implementation and are not in this repository; `../observations/pre-v1-auth-compatibility.md`, the spike they also ask for, is.
