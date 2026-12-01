---
name: api-endpoint
description: Add or change an HTTP endpoint of the Icarri Core API (/v1/auth, /v1/me, /v1/customer, /v1/driver, /v1/admin) or an internal connect-go/gRPC method between the Core API and Payments, Notifications or Realtime. Covers the contract, authorisation, idempotency, storage and tests.
---

# API endpoint (Icarri)

## 1. Pick the audience group

The groups are built in `cmd/core-api/server.go` (`httpx.Groups`); register routes on them in the
module's handler.

| Caller | Path prefix | Group | Access check (server side, every request) |
|---|---|---|---|
| Anyone | `/v1/auth/*` | `g.Auth` | none; rate limited per IP and per phone |
| Anyone | `/v1/ref/*` | `g.Ref` | none (public lists) |
| Any signed-in user | `/v1/me/*` | `g.Me` | valid session, account active (`RequireActive`) |
| Customer mode | `/v1/customer/*` | `g.Customer` | role `CUSTOMER`, account active, profile complete |
| Driver mode | `/v1/driver/*` | `g.Driver` | role `DRIVER`, account active, profile complete; most routes also take `g.ApprovedDriver`, except home, onboarding and vehicles |
| Staff | `/v1/admin/*` | `g.Admin` | a staff session, account active, and `g.Can("<permission>")` on the route |

One mobile app calls both customer and driver groups, but the groups stay separate. Never let a
customer endpoint take a `driver_id` that the server should derive from the session, or the other way round.
Read the caller's id from the session, never from the request body.

## 2. Contract first

Use the `contract-change` skill: edit `contracts/openapi/src/NN-<group>.yaml` (or the proto), bundle,
validate and regenerate. Money is `{ "amount_cents": int64, "currency": "LKR" }`, times are RFC 3339 UTC,
lists use `limit` + `cursor` and return `next_cursor`, errors are RFC 9457 problem details with a
stable `code`. The web and mobile repositories regenerate their API clients from the same file.

## 3. Implement in the owning module

```
internal/<module>/
├── module.go               wiring; the public API other modules may call
├── handler/                HTTP: decode → call service → encode; no SQL, no business rules
├── service/                business rules and transactions; declares the repository interface
└── internal/repository/    pgx SQL for this module's schema only (parameters only, ADR 0007)
```

- The contract check (`validate` on every group) rejects requests that break the contract; the
  end-to-end tests check every response against it. Business rules live in the service and answer `problem.Validation` (422),
  `problem.Conflict` / `problem.InvalidState` (409) or `problem.NotFound` (404, also for "not yours").
- A write runs in `s.tx.InTx(ctx, …)`: it sets the request context (actor, request id) for the audit
  columns and change log, and a nested call joins the same transaction. Keep it short, and never call
  the Payments service while holding it (do the call first, then the write; retries use the
  idempotency key).
- A write that books seats or moves money takes `g.Idempotent` on its route (`x-idempotency: required`
  in the contract); a repeat returns the first response.
- Events for other modules or services go through the outbox (`repo.Emit`) in the same transaction;
  payloads carry ids only. Consumers run in the outbox relay (ADR 0008).
- Staff actions record an `audit.Entry` in the same transaction.
- Other modules are called only through their `module.go`. When two modules need each other, the
  later one is linked with a `UseX` method in `cmd/core-api/main.go` (see `UseRatings`, `UseChats`).
- Personal data: a module that stores it implements `Anonymise(ctx, userID)` and is registered with
  `UseAnonymisers`; a module whose open work should block account deletion implements `DeletionBlocker`.
- A time-based rule (expiry, closing, weekly run) is a background job in `cmd/core-api/jobs.go`
  (or the Payments main): idempotent, batched, one instance at a time (ADR 0008).
- Load only what the screen shows: select named columns, use keyset pagination, no `SELECT *`.
- Never log request bodies. Log ids, never phone numbers, tokens or names.

## 4. Test

- The module's in-memory repository (`service/servicetest`) gets the new methods and mirrors the
  database rules (unique keys, status checks), so the service and end-to-end tests see the same behaviour.
- End-to-end test in `cmd/core-api/*_test.go`: `newApp(t)` wires every module in memory with the real
  Payments service, and `a.call(...)` checks every response against the contract. Cover the
  acceptance criteria by id, each role that must be refused (403), another user's resource (404),
  bad input (422), the idempotent repeat, and jobs with `a.runJob(t, "<job name>")`.
- Repository test against PostgreSQL (`dbtest.Core(t)` / `dbtest.Payments(t)`) for every new query;
  it skips without `TEST_DATABASE_ADMIN_URL` and runs in CI.
- `go vet ./...`, `gofmt -l .` and `go test ./...` must pass, including `internal/archtest` and
  `TestRoutesMatchTheContract` (every route is in the contract).

## 5. In the pull request

List the endpoint, its group, who may call it, whether it is idempotent, which events it emits, and
any new database queries with the index they use.
