# 0007. Hand-written pgx queries for now; tooling pinned to Go 1.24

- **Status:** Accepted
- **Date:** 2026-11-29

## Context

The architecture plan names sqlc for database access. sqlc parses SQL with a C library, so on
Windows it needs a C compiler or Docker, and neither is on the development machines yet. The
installed Go is 1.24.1, while the newest releases of several libraries (kin-openapi from v0.140,
oapi-codegen from v2.8) need Go 1.25 or 1.26.

## Decision

- **Database access:** each module's `internal/repository` package uses pgx with hand-written SQL. Every
  value is a parameter (`$1`, `$2`, ...); building SQL from strings is forbidden. Writes run through
  `db.InTx`, which sets the request context for the audit triggers. Store code is covered by
  integration tests against PostgreSQL + PostGIS (CI, and locally once Docker is installed).
- **Pinned versions** that build with Go 1.24: oapi-codegen v2.6.0 (as a `go tool`), kin-openapi
  v0.133.0 and the oasdiff YAML snapshots it was built with, Echo v4.13.4, golang-jwt v5.3.1,
  go-redis v9.7.3, pgx v5.7.2.

## Consequences

- No generated query code to keep in step; the cost is more hand-written scanning code and the
  discipline to keep every query parameterised, which review and tests enforce.
- Upgrading Go to 1.26 unlocks current releases of kin-openapi and oapi-codegen; do it in one pull
  request and re-run every test.

## Revisit

When Docker is installed everywhere (or CI generates code), reconsider sqlc for new modules; the
store packages' tests stay the same either way.
