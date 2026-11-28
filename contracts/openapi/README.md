# OpenAPI contract: apps ↔ Core API

The HTTP API used by the mobile app, the user web app and the admin portal, written **before** the
code ([ADR 0006](../../docs/adr/0006-contract-first-and-spec-driven-development.md)). OpenAPI 3.0.3.

| File | What it is |
|---|---|
| `src/*.yaml` | **The sources you edit**, one per endpoint group |
| `openapi.yaml` | The bundled contract every tool reads. Generated; never edit by hand. |

| Source | Holds |
|---|---|
| `src/00-root.yaml` | Title, servers, the conventions every endpoint follows, tags |
| `src/10-common.yaml` | Security, shared parameters, error responses, shared schemas (Money, Location, ...) |
| `src/20-auth.yaml` | `/v1/auth/*` |
| `src/30-ref.yaml` | `/v1/ref/*` |
| `src/40-me.yaml` | `/v1/me/*`: profile, addresses, contacts, activity, wallet, chat, notifications |
| `src/50-customer.yaml` | `/v1/customer/*` |
| `src/60-driver.yaml` | `/v1/driver/*` |
| `src/70-admin.yaml` | `/v1/admin/*` |

## Change it

1. Start from a spec in `docs/specs` and use the `contract-change` skill.
2. Edit the source for the group. Write refs in their final form (`#/components/schemas/Money`), even
   when the target is in another file.
3. Bundle and check:
   ```bash
   go generate ./contracts      # writes openapi.yaml
   go test ./contracts/...      # OpenAPI rules, examples vs schemas, our conventions
   ```
4. Commit the sources and `openapi.yaml` together. CI fails if they differ.

YAML tip: inside `{ ... }` a comma ends the value, so quote any value with a comma:
`example: "12 Flower Road, Colombo 07"`.

## Rules the test enforces

- Every path is under `/v1/` and in one group; the group decides the security (public, `userBearer`, `staffBearer`).
- Every operation has an `operationId` (lowerCamelCase), a summary, a declared tag and `x-stage`.
- Protected operations document `401`; every operation has a `2xx`.
- `x-idempotency: required` operations declare the `Idempotency-Key` header.
- Property names are snake_case. `number` is only for coordinates and ratings; money is always `Money` (integer cents).
- Every example matches its schema (the mock server serves them).

## Conventions (also in the contract's description)

Money `{amount_cents, currency}`, RFC 3339 UTC times, `YYYY-MM-DD` dates in Asia/Colombo, keyset paging
(`limit`, `cursor` → `next_cursor`), RFC 9457 problems with a stable `code` and `request_id`,
`Idempotency-Key` on writes that book or move money, UUID ids, 404 for "not yours".

## Stages

`x-stage: L` operations are served by the local backend. `S-notify` and `S-card` operations are in the
contract and the mock now, and are served when the Notifications service and card payments land.

## Tools

| Tool | Reads `openapi.yaml` to |
|---|---|
| oapi-codegen (backend) | generate Go types and the server interface; a handler that drifts doesn't compile |
| kin-openapi (backend) | validate every request against the contract before handler code runs |
| openapi-typescript / client generators (web, mobile) | generate typed API clients |
| Prism | serve a mock API from the examples (`contracts/HANDOVER.md`) |
| Redoc / Swagger UI | readable docs |
