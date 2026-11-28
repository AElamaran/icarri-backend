## What and why

<!-- One or two sentences. -->

**Spec:** <!-- docs/specs/... and the criterion ids this covers, e.g. BOOK-01..BOOK-04 -->

## Changes

- 

## Contract and apps

- [ ] No API change
- [ ] API changed in `contracts/` (backward compatible)
- [ ] **Breaking** API change: web and mobile owners told, and the new version is documented

## Database

- [ ] No schema change
- [ ] New migration (never an edit to an applied one), `atlas.sum` updated, ER diagram regenerated
- [ ] Changes a column in use: expand → migrate → contract plan described below

## Checklist

- [ ] Tests named after the acceptance criteria, and they fail without this change
- [ ] Refusal cases tested: wrong role, someone else's data, bad input, repeated idempotency key
- [ ] No secrets or personal data in code, logs, fixtures or this description
- [ ] Reviewed with `/code-review`; `/security-review` run if this touches sign-in, money or personal data
- [ ] Docs updated where behaviour changed (`doc.go`, spec, README)

## How to test

<!-- Commands or steps a reviewer can run locally. -->

## Rollback

<!-- How to undo this safely if it misbehaves in production. -->
