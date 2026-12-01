---
name: contract-change
description: Add or change endpoints, fields, errors or examples in the Icarri API contract (contracts/openapi or contracts/proto), validate it, and regenerate code. Use after a spec is ready and before writing handler code, or whenever the web or mobile apps need something the API lacks.
---

# Change the API contract (Icarri)

The contract is what the web and mobile apps build against. A careless change breaks apps already in users' hands.

## 1. Start from the spec

Every new endpoint or field traces to an acceptance criterion in `docs/specs/`. No spec, no change.

## 2. Edit the right file

Edit the sources in `contracts/openapi/src/`, never `contracts/openapi/openapi.yaml`: that file is
bundled from them.

| Audience | File |
|---|---|
| shared schemas, parameters, errors | `src/10-common.yaml` |
| sign-in | `src/20-auth.yaml` (`/v1/auth/*`) |
| public lists | `src/30-ref.yaml` (`/v1/ref/*`) |
| any signed-in user | `src/40-me.yaml` (`/v1/me/*`) |
| customer | `src/50-customer.yaml` (`/v1/customer/*`) |
| driver | `src/60-driver.yaml` (`/v1/driver/*`) |
| staff | `src/70-admin.yaml` (`/v1/admin/*`) |
| service to service | `contracts/proto/msr/<service>/v1/*.proto` (never reuse a field number) |

Follow the conventions in `contracts/openapi/README.md`: money as `Money`, RFC 3339 UTC times,
keyset pagination (`limit`, `cursor` → `next_cursor`), RFC 9457 problems with a stable `code`,
UUID ids, `operationId` on every operation. Every operation also carries:

- `x-stage`: `L` when the local backend serves it, `S-notify` / `S-card` when only the mock does for now.
- `x-idempotency: required` on writes that book or move money, with the `IdempotencyKey` parameter.
- 401 and 403 on every signed-in operation, and 503 when it calls the Payments service
  (`cmd/core-api/contract_test.go` checks the first).

## 3. Give the mock good examples

Every response has a realistic example (Sri Lankan places, LKR amounts, prototype names), because
the mock server serves examples to the app developers.

## 4. Stay backward compatible

Allowed: new endpoints, new optional request fields, new response fields, new error codes.
**Breaking** (needs a new version path and the app owners' agreement): removing or renaming
anything, making a field required, changing a type or meaning, narrowing allowed values.

## 5. Validate and regenerate

```bash
go generate ./...                           # bundle src/*.yaml into openapi.yaml, then the Go types and the proto code
go test ./contracts/                        # the contract is valid and follows the conventions
go build ./... && go test ./cmd/core-api/   # handlers still match; routes match the contract
```

Commit the generated files with the change: CI runs `go generate ./...` again and fails on any difference.

## 6. In the pull request

Tick "API changed" in the template, list the changed operations, add a dated line under
"Contract changes" in `contracts/HANDOVER.md`, and tell the web and mobile owners.
Then implement with the `api-endpoint` skill.
