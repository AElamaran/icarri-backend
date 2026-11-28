# PREFIX: Feature name

- **Status:** Draft | Ready | Built
- **Area:** customer | driver | admin | shared
- **Prototype screens:** names of the screens this covers
- **Modules:** e.g. trips, payments

## Goal

One or two sentences: who needs this and why.

## Screens and flow

What the user sees and does, step by step, matching the prototype. Mobile and web behave the same.

## Endpoints

| Method | Path | Purpose |
|---|---|---|
| GET | /v1/... | ... |

The exact shapes live in `contracts/openapi`; this table is the map.

## Rules

Business rules, limits and defaults (hold time, fees, who may do what). Mark each configurable value.

## Acceptance criteria

- **PREFIX-01** Given ..., when ..., then ...
- **PREFIX-02** Given ..., when ..., then ... (error case: status code and problem `code`)

Include the refusal cases: the wrong role, someone else's resource, invalid input, a repeated request
with the same idempotency key.

## Data

Tables read and written, and events published. Note anything that must not change the schema.

## Out of scope

What this spec deliberately leaves for later.

## Open questions

Questions for the team. The spec is not Ready while any remain.
