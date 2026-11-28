---
name: api-endpoint
description: Add or change an HTTP endpoint of the Icarri Core API (/v1/auth, /v1/me, /v1/customer, /v1/driver, /v1/admin) or an internal connect-go/gRPC method between the Core API and Payments, Notifications or Realtime. Covers the contract, authorisation, idempotency, storage and tests.
---

# API endpoint (Icarri)

## 1. Pick the audience group

| Caller | Path prefix | Access check (server side, every request) |
|---|---|---|
| Anyone | `/v1/auth/*` | none; rate limited per IP and per phone |
| Any signed-in user | `/v1/me/*` | valid session |
| Customer mode | `/v1/customer/*` | role `CUSTOMER` |
| Driver mode | `/v1/driver/*` | role `DRIVER` **and** an approved driver profile |
| Staff | `/v1/admin/*` | a staff role (`SUPPORT`, `FINANCE`, `ADMIN`, `SUPER_ADMIN`) **and** the endpoint's permission code; separate session audience |

One mobile app calls both customer and driver groups, but the groups stay separate. Never let a
customer endpoint take a `driver_id` that the server should derive from the session, or the other way round.
Read the caller's id from the session, never from the request body.

## 2. Contract first

- HTTP: edit `contracts/openapi/<group>.yaml`. Money is `{ "amount_cents": int64, "currency": "LKR" }`, times are
  RFC 3339 UTC, lists use `limit` + `cursor` and return `next_cursor`, errors are RFC 9457 problem details
  with a stable `code`.
- Service to service: edit `contracts/proto/msr/<service>/v1/*.proto`. Never reuse a field number.
- Regenerate the Go server code with `go generate ./...`. The web and mobile repositories regenerate their API clients from the same file, so tell their owners in the pull request.

## 3. Implement in the owning module

```
internal/<module>/
├── module.go               wiring; the public API other modules may call
├── handler/                HTTP: decode → call service → encode; no SQL, no business rules
├── service/                business rules and transactions; declares the repository interface
└── internal/repository/    pgx SQL for this module's schema only (parameters only, ADR 0007)
```

- Validate every input at the handler (lengths, enums, ranges, phone format). Reject unknown fields.
- A write starts a transaction, sets the request context (`internal/platform`) and keeps the
  transaction short. Never call another service while holding a database transaction.
- A write that books seats or moves money requires an `Idempotency-Key` header and is recorded in
  `platform.idempotency_keys`; a repeat returns the first response.
- Events for other modules or services go through the outbox in the same transaction.
- Load only what the screen shows: select named columns, use keyset pagination, no `SELECT *`.
- Never log request bodies. Log ids, never phone numbers, tokens or names.

## 4. Test

- Handler test: each role that must be refused gets a 403 (customer on a driver route, an unapproved
  driver, a staff token on a customer route), plus validation 400s.
- Service test: the rule itself, including the idempotent repeat and the concurrent case where it matters.
- `go test ./...` must pass, including `internal/archtest`.

## 5. In the pull request

List the endpoint, its group, who may call it, whether it is idempotent, which events it emits, and
any new database queries with the index they use.
