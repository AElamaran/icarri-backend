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
| Core API modules, Payments service | Next: sign-in, then profile, payments, trips |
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
```

Sign in as Ishan (+94771234567, customer) or Nimal (+94771230002, driver) with code 1234.

After changing the contract: `go generate ./...` bundles it and regenerates the Go types.

## Read next

- [CLAUDE.md](CLAUDE.md): architecture rules and conventions
- [docs/README.md](docs/README.md): every design document
- [contracts/](contracts): the API the apps are built against
