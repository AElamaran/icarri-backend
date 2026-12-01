---
name: review-checklist
description: Review an Icarri pull request or local diff against this project's architecture, security, database and API rules. Use when asked to review a PR, a branch or the current changes, before opening a pull request, or with the built-in /code-review and /security-review commands.
---

# Review checklist (Icarri)

Read the diff first (`git diff main...HEAD`, or the PR). Report only real problems, each with the file
and line, what breaks and a concrete fix. Group them as **blocking**, **should fix** and **nit**. Say
plainly when a section has nothing to report.

## Architecture

- [ ] Code sits in the module that owns the data; no other module's tables are queried.
- [ ] No Core API module imports `payments`, `notifications` or `realtime`; services import only
      `platform` (`internal/archtest` passes and was not loosened).
- [ ] Money stays in the payments database, as `bigint` cents plus currency, with no floats anywhere.
- [ ] Customer, driver and admin endpoints stay in their own groups; access is checked on the server.
- [ ] Contract (`contracts/openapi`, `contracts/proto`) changed together with the code, and nothing breaks
      existing clients.
- [ ] A decision that changes the architecture plan has an ADR.

## Security

- [ ] No secrets, keys, tokens or real personal data in code, tests, fixtures, logs or the PR text.
- [ ] Caller identity comes from the session, never from the request body or query string.
- [ ] Inputs are validated; SQL is parameterised pgx (ADR 0007); no string-built queries.
- [ ] Personal data is stored encrypted (`*_enc` / `*_bidx` / `*_hint`) and never logged; a module
      that stores it implements `Anonymise` and is registered with `UseAnonymisers`.
- [ ] Staff actions are checked with `g.Can(...)` and recorded in the audit log in the same transaction.
- [ ] Rate limits on anything that sends an OTP, SMS or email, or that can be enumerated.
- [ ] New dependencies are needed, pinned and from a trusted source.

## Data and reliability

- [ ] Migrations are new files (no edits to applied ones), `atlas.sum` is updated, and changes to
      columns in use follow expand → migrate → contract.
- [ ] New tables have audit columns and triggers; new statuses have `CHECK` values and history.
- [ ] Each new query has a supporting index, and each new index names its query.
- [ ] Money and booking writes are idempotent; events go through the outbox; consumers de-duplicate.
- [ ] Background jobs are idempotent and batched, and are listed in `cmd/core-api/jobs.go` (ADR 0008).
- [ ] No network call to another service inside a database transaction.
- [ ] Errors are wrapped and returned, not swallowed; failure paths leave data consistent.

## Tests and docs

- [ ] New rules have tests that would fail without the change (Go tests, `rules.sql`, integrity checks).
- [ ] Refusal cases are tested for each role that must not get access.
- [ ] `go vet`, `gofmt -l`, `go test ./...` pass, and the in-memory repositories mirror any new database rule.
- [ ] A contract change has a dated line in `contracts/HANDOVER.md` and the bundle is regenerated.
- [ ] README, `doc.go`, `CLAUDE.md` or the ER diagram are updated where the change affects them.
