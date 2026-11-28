# 0006. Spec-driven, contract-first development with OpenAPI 3.0

- **Status:** Accepted
- **Date:** 2026-11-29

## Context

Three teams (backend, web, mobile) build against one API at the same time. Work with Claude Code is
fastest and most accurate when it reads a short, precise description instead of exploring the whole
code base. Bugs are cheapest to fix before code exists.

## Decision

Every feature goes through four stages, each reviewed in a pull request:

1. **Spec** (`docs/specs/`): screens, rules, edge cases, and numbered acceptance criteria (for example `BOOK-03`).
2. **Contract** (`contracts/openapi`, `contracts/proto`): the exact endpoints, requests, responses and errors.
3. **Tests** written from the acceptance criteria, with the criterion id in the test name.
4. **Code** that makes the tests pass.

Tooling:

- **OpenAPI 3.0.3**, not 3.1: the Go server generator (oapi-codegen), runtime request validation
  (kin-openapi), the mock server (Prism) and the TypeScript generators all fully support 3.0.
- **Go server code is generated** from the contract (oapi-codegen, Echo, strict server); a handler
  that doesn't match the contract does not compile.
- **Requests are validated against the contract** at runtime, before handler code runs.
- **CI** fails if the contract is invalid or the generated code is out of date.
- **The mock server** (Prism) serves the contract's examples so the apps can be built before the backend.

## Consequences

- Apps and backend can't drift apart; the mobile developer works from the mock on day one.
- Every test traces back to a criterion and every criterion to a spec, so review is fast and focused.
- Writing the spec and contract first takes time up front; it is repaid by less rework.

## Alternatives considered

- **Code first, generate the contract from code:** the apps would wait for the backend, and the contract would follow implementation accidents.
- **OpenAPI 3.1:** nicer JSON Schema support, but incomplete Go server tooling today. Revisit when oapi-codegen supports it fully.
