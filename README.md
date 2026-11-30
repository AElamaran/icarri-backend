# icarri-backend

Backend for **Icarri — Multi Service Ride**: seat booking, parcel sharing, a ticket and voucher
marketplace, offers and a wallet, launching in Sri Lanka.

This repository holds the Go services, both PostgreSQL databases, the API contracts that the apps are
built from, and the design documents.

| Repository | What it holds | Built by |
|---|---|---|
| **icarri-backend** (this one) | Core API, Payments service, databases, contracts, docs | backend team |
| icarri-web | User web app (customer and driver modes) and the admin portal | web team |
| icarri-mobile | Mobile app (customer and driver modes) | mobile developer |

## Status

| Area | State |
|---|---|
| Databases (core + payments) | Done: migrations, rule tests, dev seed, integrity checks ([db/](db)) |
| Module layout and import rules | Done ([internal/](internal)) |
| Feature specs for Phase 1 | Done ([docs/specs/](docs/specs/README.md)) |
| API contract for the apps (126 operations) and mock server | Done ([contracts/HANDOVER.md](contracts/HANDOVER.md)) |
| Core API foundation (server, guards, errors, validation, idempotency, tokens, encryption) | Done ([cmd/core-api](cmd/core-api), [internal/platform](internal/platform)) |
| Core API: sign-in, profile, driver onboarding and vehicles, wallet and earnings | Done ([internal/](internal)) |
| Core API: Find a Ride, bookings, posting and running trips, paying by wallet or cash | Done ([internal/trips](internal/trips)) |
| Core API: going online, on-demand ride requests and offers | Done ([internal/dispatch](internal/dispatch)) |
| Core API: ratings, SOS, customer and driver Home | Done ([internal/reviews](internal/reviews), [internal/activity](internal/activity)) |
| Payments service (wallet, top-ups with a fake card provider, ride payments, earnings, payouts) | Done ([cmd/payments](cmd/payments), [internal/payments](internal/payments)) |
| Admin API: staff sign-in, driver and vehicle review (KYC), permission checks, audit log | Done ([internal/profile](internal/profile), [internal/fleet](internal/fleet), [internal/platform/audit](internal/platform/audit)) |
| Admin API: users and suspension, trip and booking lookup, cancelling trips, SOS queue | Done ([internal/profile](internal/profile), [internal/trips](internal/trips), [internal/identity](internal/identity)) |
| Admin API: payouts with two approvers, account verification, refunds, commission rules | Done ([internal/wallet](internal/wallet), [internal/payments](internal/payments)) |
| Admin API: places and vehicle types, the audit log across both databases | Done ([internal/trips](internal/trips), [internal/fleet](internal/fleet), [internal/identity](internal/identity)) |
| Saved addresses, emergency contacts, account deletion requests, legal documents | Done ([internal/profile](internal/profile), [internal/identity](internal/identity)) |
| Chat between a booking's customer and driver (closes 24 hours after the trip) | Done ([internal/chat](internal/chat)) |
| Background jobs: outbox relay into Recent Activity, dispatch sweep, chat closing, purges ([ADR 0008](docs/adr/0008-background-jobs-in-process-with-advisory-locks.md)) | Done ([internal/platform/jobs](internal/platform/jobs), [internal/platform/outbox](internal/platform/outbox)) |
| Background jobs: weekly payouts (Payments), anonymising deleted accounts | Done ([internal/payments](internal/payments), [internal/identity](internal/identity)) |
| Notifications service, Payments outbox relay, real card provider | Next |
| Notifications, Realtime services | Later; not needed to run locally |

## Layout

```
.
├── contracts/              the agreement with the apps and between services
│   ├── openapi/            HTTP API used by mobile, web and admin
│   └── proto/              internal API between Core API and the services
├── cmd/                    (planned) one program per service: core-api, payments, ...
├── internal/               Go code, one package per module (see internal/archtest for the import rules)
├── db/                     PostgreSQL migrations, seeds, rule tests, integrity checks
├── docs/                   architecture plan, decision records, database design, prototype
├── compose.yaml            local PostgreSQL + PostGIS and Redis
├── .env.example            local settings (copy to .env, which is never committed)
├── CLAUDE.md               rules for Claude Code and for people
└── .claude/  .github/      Claude Code settings and skills; CI and pull-request templates
```

## Getting started

Needs Go 1.24+ and Docker Desktop.

```bash
go vet ./... && go test ./...      # unit, contract and architecture tests (database tests skip without a database)
docker compose up -d               # PostgreSQL + PostGIS, Redis, and MinIO for uploaded files
```

Then build the local databases and run the Core API:

```bash
cp .env.example .env               # local settings with public development keys
go run ./cmd/devdb reset           # create, migrate and seed both databases (local only)
go run ./cmd/core-api              # http://localhost:8080/healthz and /readyz
go run ./cmd/payments              # in a second terminal: http://localhost:8090/healthz
```

The Core API calls Payments for every money endpoint; without it those endpoints answer 503 and the
rest works. Top-ups open a test checkout page (no real money) with "Pay" and "Fail".

Sign in as Ishan (+94771234567, customer) or Nimal (+94771230002, driver) with code 1234.

After changing a contract: `go generate ./...` bundles the OpenAPI contract, regenerates the Go
types, and lints and regenerates the service contracts in `contracts/proto` (buf, pinned in
`tools/go.mod`; the first run builds it).

## Read next

- [CLAUDE.md](CLAUDE.md): architecture rules and conventions
- [docs/README.md](docs/README.md): every design document
- [contracts/](contracts): the API the apps are built against
