# Architecture decision records

One short file per decision that changes how the system is built: what we decided, why, and what it
costs. The architecture plan PDF is the starting point; an ADR records every change to it.

| # | Decision | Status |
|---|---|---|
| [0001](0001-modular-monolith-and-services.md) | Core API as a modular monolith, plus Payments, Notifications and Realtime services | Accepted |
| [0002](0002-postgresql-and-separate-payments-database.md) | PostgreSQL 16 + PostGIS, with money in a separate payments database | Accepted |
| [0003](0003-role-based-apps-and-endpoint-groups.md) | Role-based mobile and web apps; endpoints grouped by role; separate admin portal | Accepted |
| [0004](0004-three-repositories.md) | Three repositories: backend, web, mobile | Accepted |
| [0005](0005-otp-bypass-until-sms-provider.md) | OTP bypassed in code until the SMS provider is ready | Accepted (temporary) |
| [0006](0006-contract-first-and-spec-driven-development.md) | Spec-driven, contract-first development with OpenAPI 3.0 | Accepted |
| [0007](0007-pgx-queries-and-pinned-tooling.md) | Hand-written pgx queries for now; tooling pinned to Go 1.24 | Accepted |
| [0008](0008-background-jobs-in-process-with-advisory-locks.md) | Background jobs run inside each program, one instance at a time | Accepted |

## Writing one

Copy [0000-template.md](0000-template.md), take the next number, and open a pull request. An ADR is
never edited after it is accepted: a later ADR supersedes it and both link to each other.
