---
name: spec-feature
description: Write or update an Icarri feature spec in docs/specs before any contract or code, from the prototype screens, the database design and the user's request. Use when starting a new feature, when a request is vague, or when behaviour must change.
---

# Spec a feature (Icarri)

Specs are the first stage of every feature (docs/adr/0006). Keep them short and exact.

## 1. Gather only what you need

- The prototype: **search** `docs/product/prototype.html` for the screen's words (it is 1.2 MB, never read it whole).
- The data: read the owning module's `internal/<module>/doc.go`, then only the relevant migration tables.
- Existing specs in `docs/specs/` for the same area, so ids and wording stay consistent.

## 2. Write it

Copy `docs/specs/TEMPLATE.md` to `docs/specs/<area>/<feature>.md` and fill in every section:

- **Endpoints:** follow ADR 0003. Customer actions under `/v1/customer`, driver actions under `/v1/driver`,
  staff under `/v1/admin`, shared under `/v1/auth` and `/v1/me`. Never take the caller's id from the request.
- **Rules:** every number (hold time, fees, limits) is a named, configurable value with a default.
- **Acceptance criteria:** `PREFIX-NN`, given / when / then, concrete values. Always include:
  wrong role (403), another user's resource (404), invalid input (422), state conflict (409),
  repeated `Idempotency-Key` returns the first result, and for money the exact amounts.
- **Data:** tables touched and events published. The Phase 1 schema is frozen; if the feature seems
  to need a schema change, say so under open questions instead of designing one.

## 3. Check before handing over

- [ ] Every prototype element on these screens maps to an endpoint field or is listed as out of scope
- [ ] Mobile and web behave the same; admin-only actions sit in an admin spec
- [ ] Every criterion is testable without interpretation
- [ ] Open questions are listed, not guessed; the status is `Draft` until they are answered

Add the spec to the index in `docs/specs/README.md`. Next step: the `contract-change` skill.
