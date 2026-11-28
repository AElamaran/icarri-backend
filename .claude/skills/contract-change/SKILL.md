---
name: contract-change
description: Add or change endpoints, fields, errors or examples in the Icarri API contract (contracts/openapi or contracts/proto), validate it, and regenerate code. Use after a spec is ready and before writing handler code, or whenever the web or mobile apps need something the API lacks.
---

# Change the API contract (Icarri)

The contract is what the web and mobile apps build against. A careless change breaks apps already in users' hands.

## 1. Start from the spec

Every new endpoint or field traces to an acceptance criterion in `docs/specs/`. No spec, no change.

## 2. Edit the right file

| Audience | File |
|---|---|
| sign-in | `contracts/openapi/` auth paths |
| any signed-in user | `/v1/me` paths |
| customer | `/v1/customer` paths |
| driver | `/v1/driver` paths |
| staff | `/v1/admin` paths |
| service to service | `contracts/proto/msr/<service>/v1/` |

Follow the conventions in `contracts/openapi/README.md`: money as `Money`, RFC 3339 UTC times,
keyset pagination (`limit`, `cursor` → `next_cursor`), RFC 9457 problems with a stable `code`,
`Idempotency-Key` on writes that book or move money, UUID ids, `operationId` on every operation.

## 3. Give the mock good examples

Every response has a realistic example (Sri Lankan places, LKR amounts, prototype names), because
the mock server serves examples to the app developers.

## 4. Stay backward compatible

Allowed: new endpoints, new optional request fields, new response fields, new error codes.
**Breaking** (needs a new version path and the app owners' agreement): removing or renaming
anything, making a field required, changing a type or meaning, narrowing allowed values.

## 5. Validate and regenerate

```bash
go test ./contracts/...      # the contract validation test
go generate ./...            # regenerate the Go server code
go build ./...               # handlers that no longer match the contract fail here
```

## 6. In the pull request

Tick "API changed" in the template, list the changed operations, and tell the web and mobile owners.
Then implement with the `api-endpoint` skill.
