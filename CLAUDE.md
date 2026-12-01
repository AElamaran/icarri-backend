# CLAUDE.md — icarri-backend

Backend for Icarri Multi Service Ride (Sri Lanka): seat booking, parcels, tickets, offers, wallet.
Phase 1 builds Home, Drive and Profile for customers and drivers, plus the admin portal's API.
The apps live in two other repositories: **icarri-web** (user web app + admin portal) and
**icarri-mobile**. They are built from `contracts/`, so this repository is their source of truth.

## Architecture rules (do not break these without a new ADR in docs/adr)

1. **Modular monolith plus services** ([ADR 0001](docs/adr/0001-modular-monolith-and-services.md)).
   The Core API is one Go program made of modules in `internal/<module>`. Payments & Wallet,
   Notifications and Realtime & Tracking are separate programs. `internal/archtest` enforces the
   import rules; if it fails, fix the design, never the test.
2. **A module owns its tables, and is layered.** `internal/<module>/` holds `module.go` (wiring and
   the public API other modules use), `handler/` (HTTP), `service/` (business rules; declares the
   repository interface it needs) and `internal/repository/` (SQL; only this module can import it).
   Handlers never touch repositories; other modules use only `module.go`. `internal/archtest` enforces it.
   There are no foreign keys across modules; cross-module ids are marked `-- ref:` in the SQL.
3. **Money lives only in the payments database** ([ADR 0002](docs/adr/0002-postgresql-and-separate-payments-database.md)).
   The Core API asks Payments over connect-go and never stores balances. Amounts are `bigint` cents
   plus a currency code; floats never carry money, not in SQL, Go, JSON or TypeScript.
4. **Apps are role-based; endpoints are separated by role** ([ADR 0003](docs/adr/0003-role-based-apps-and-endpoint-groups.md)).
   The mobile app and the user web app both show customer or driver screens by the user's role and
   call the same endpoints: `/v1/customer/*`, `/v1/driver/*`, plus the shared `/v1/auth/*` and `/v1/me`.
   The admin portal is a separate app that calls `/v1/admin/*` with a separate staff sign-in. The
   server checks role (and an approved driver profile for `/v1/driver/*`) on every request; it takes
   the caller's id from the session, never from the request.
5. **Contract first.** Change `contracts/openapi` (apps) or `contracts/proto` (services) before the
   handler, then regenerate. A breaking change needs a new version and a note to the app owners.
6. **Every money or booking write is idempotent** (`Idempotency-Key` header / `idempotency_key` field).
   Events go out through the transactional outbox; consumers de-duplicate with `platform.processed_events`.
7. **The database enforces invariants** (seat double-booking, overdraft, ledger balance, status
   transitions), each with a test in `db/*/tests/rules.sql`.
8. **The database schema is frozen for Phase 1** unless the team agrees a change. Prefer solving in code.

## Security rules

- Never read, print or commit secrets: `.env`, keys, service-account files, tokens.
- Personal data (phone, NIC, email, bank details) is stored only as `*_enc` / `*_bidx` / `*_hint`.
  Never log it, and never put it in URLs, events or error messages.
- Each transaction that writes sets the request context first (see `internal/platform/doc.go`), so
  audit columns and the change log are filled in.
- **OTP is bypassed for now** ([ADR 0005](docs/adr/0005-otp-bypass-until-sms-provider.md)): with
  `AUTH_OTP_MODE=bypass` a fixed code signs in any phone number. The server must refuse to start with
  bypass on when `APP_ENV=production`; keep the test that proves it.
- App database roles never run DDL. Use parameterised pgx queries only ([ADR 0007](docs/adr/0007-pgx-queries-and-pinned-tooling.md)).
- New dependencies need a reason in the pull request. Pin exact versions.

## Conventions

- **Go:** `gofmt`, `go vet`, errors wrapped with `%w`, `context.Context` first, no global state, no
  `panic` in request paths, table-driven tests next to the code.
- **SQL:** follow [docs/database/README.md](docs/database/README.md) and the `db-migration` skill.
- **HTTP:** follow the `api-endpoint` skill: RFC 9457 problem details, keyset pagination, RFC 3339 UTC times.
- **Commits:** Conventional Commits, such as `feat(trips): hold seats for 10 minutes`. Scopes are
  module names, `db`, `contracts`, `platform`, `ci` or `docs`.

## Reading guide (saves tokens)

- Start from the spec (`docs/specs/`), the contract (`contracts/`) and the module's `doc.go`, not the code base.
- Never read whole: `docs/product/prototype.html` (1.2 MB, search it), `docs/database/erd.html`,
  generated code (`*.gen.go`, such as `internal/platform/api/types.gen.go`), `go.sum`.
- Skills hold the procedures: `spec-feature`, `contract-change`, `api-endpoint`, `db-migration`,
  `debug-issue`, `review-checklist`. More in [docs/engineering/working-with-claude-code.md](docs/engineering/working-with-claude-code.md).

## Commands

```bash
go vet ./... && go test ./...      # unit + architecture tests
gofmt -l .                         # must print nothing
docker compose up -d               # local PostgreSQL + PostGIS, Redis and MinIO
go run ./cmd/core-api & go run ./cmd/payments   # the two programs (see README)
python docs/database/tools/build_erd.py   # after any schema change
```

Database tests need `TEST_DATABASE_ADMIN_URL`; see [db/README.md](db/README.md).

## Workflow

- Branch from `main` (`feat/…`, `fix/…`, `chore/…`, `docs/…`), open a pull request using the template,
  and review it with the `review-checklist` skill. CI must be green.
- Record a decision that changes the architecture plan as an ADR in `docs/adr/`.
- Keep this file short; detail belongs in the linked docs, `doc.go` files and skills.

## Where we are (update when a step lands)

- Done: databases with rule tests, seeds and integrity checks; module layout with import rules;
  Phase 1 specs (`docs/specs`); the OpenAPI contract (`contracts/`) with a mock server and the app
  developers' handover guide (`contracts/HANDOVER.md`).
- Done: Core API foundation in `internal/platform` (config, logx, problem, reqctx, authn, pii, db,
  httpx with contract validation, idempotency) and `cmd/core-api` with the role-based route groups.
  Modules implement `Register(g Groups)`; `cmd/core-api/server_test.go` lists what is left.
- Done: identity (sign-in with OTP bypass, sessions, refresh rotation, logout, staff sign-in) and
  profile (`/v1/me`, name completion, driver application), with service tests and an end-to-end
  HTTP test that checks every response against the contract.
- Done: local database tool (`cmd/devdb reset`), and driver onboarding: direct-to-bucket uploads
  (`platform/uploads`, `platform/objectstore`, MinIO in compose), driver documents (profile) and
  vehicles with seat layouts and documents (fleet).
- Done: Payments service (`cmd/payments`, `internal/payments`) with its proto contract
  (`contracts/proto`, code in `internal/platform/rpc`), and the Core API `wallet` module that calls
  it: wallet, top-ups (fake card provider), ride payments, earnings, payout account and requests.
- Done: trips (`internal/trips`): places, Find a Ride, seat maps, bookings (cancel, pay by wallet or
  cash), posting trips and running them (boarding, passengers, depart, complete, cancel, cash
  received). Fleet gives `TripVehicle`, profile gives `Card` and `RequireApprovedDriver`, identity
  gives `Phone`.
- Done: dispatch (`internal/dispatch`): shifts with heartbeats, ride requests, offers to the 5
  nearest eligible drivers, first acceptance wins and becomes an ON_DEMAND trip via
  `trips.CreateOnDemand`. Expiry runs on read until a worker exists.
- Done: reviews (ratings both ways; averages to profile and trips cards; trips reads them through
  `UseRatings`), SOS (trips), Home for both modes and Recent Activity (activity; degrades without
  Payments).
- Done: admin driver review (KYC): queues and search, documents and their files (download links),
  approve / reject drivers, vehicles and documents, suspend (takes the driver offline via
  `dispatch.TakeOffline`) and reinstate. Admin routes check a permission with `g.Can(code)`
  (identity `RequirePermission`); staff writes go to `platform/audit` in the same transaction.
- Done: admin users (profile, through identity's `StaffAccounts` / `Suspend` / `Reactivate`), trip
  and booking lookup, staff trip cancel and the SOS queue (trips). Every signed-in group runs
  identity `RequireActive`: the session must be open and the account not suspended.
- Done: admin finance: payouts (two approvers above Rs. 50,000; money moves at mark-sent through
  `PAYOUT_CLEARING`), payout-account verification and commission rules (wallet → Payments RPCs), and
  refunds to the wallet (trips → Payments; the platform bears them). Payments audits these in its own
  `platform.audit_log`.
- Done: admin reference data (places in trips, vehicle types in fleet; `role.grant`) and the audit
  log (identity merges `platform/audit` reads of both databases, Payments' through wallet; subject
  types are upper case). The admin API is complete.
- Done: saved addresses and emergency contacts (profile; per-user limits under the profile lock),
  account deletion requests (identity asks trips, dispatch and wallet through `DeletionBlocker`;
  signing in again cancels) and legal documents.
- Done: chat (`internal/chat`): trips opens a booking's conversation on confirmation and ends it
  through `UseChats` (24 hours after the trip, or after a cancel or no-show); chat names bookings
  through `trips.BookingChats`. Every locally served operation in the contract is implemented.
- Done: background jobs, part one ([ADR 0008](docs/adr/0008-background-jobs-in-process-with-advisory-locks.md)):
  `platform/jobs` (interval jobs under advisory locks, `JOBS_ENABLED`), `platform/outbox` (relay to
  in-process consumers, de-duplicated in `processed_events`), the activity projector (Recent Activity
  from events), `dispatch.sweep`, `chat.close` and `platform.purge`. Jobs are listed in
  `cmd/core-api/jobs.go`; end-to-end tests run them with `a.runJob`.
- Done: background jobs, part two: `payouts.weekly` in Payments (each ended week's settlement
  becomes a WEEKLY payout request for finance, or carries over) and `identity.anonymise` (identity
  clears sign-in identifiers and calls each module's `Anonymise` through `UseAnonymisers`).
- Next: open questions 10–12 (money and records kept after deletion, personal data in the change
  log), the Notifications service and the Payments outbox relay, then the real card provider.
