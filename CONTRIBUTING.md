# Contributing to icarri-backend

## How a change flows

1. **Spec first.** New behaviour starts with a spec in `docs/specs/` ([how](docs/specs/README.md)).
2. **Contract next.** API changes go into `contracts/` before code. If the change affects the apps,
   say so in the pull request and tell the web and mobile owners.
3. **Tests from the acceptance criteria,** named with the criterion id.
4. **Code** until the tests pass.

## Branches and commits

- Branch from `main`: `feat/<scope>-<short>`, `fix/…`, `chore/…`, `docs/…`.
- [Conventional Commits](https://www.conventionalcommits.org/): `feat(trips): hold seats for 10 minutes`.
  Scopes: a module name, `db`, `contracts`, `platform`, `ci`, `docs`.
- Small pull requests: one feature or fix, ideally under 400 changed lines excluding generated code.

## Pull requests

- Use the template, link the spec, and fill in the checklist honestly.
- CI must be green: formatting, vet, unit and architecture tests, contract validation, generated code
  up to date, and the database tests when `db/` changes.
- At least one approving review. Database, payments and security changes need a second reviewer.
- Review with the `review-checklist` skill (or `/code-review`), and run `/security-review` on anything
  touching sign-in, money or personal data.

## Definition of done

- [ ] Acceptance criteria covered by tests that fail without the change
- [ ] Refusal cases tested (wrong role, someone else's data, bad input, repeated idempotency key)
- [ ] Contract, spec and `doc.go` updated; ER diagram regenerated if the schema changed
- [ ] Logs carry the request id and no personal data
- [ ] No new dependency without a reason in the PR

## Working with Claude Code

Read [docs/engineering/working-with-claude-code.md](docs/engineering/working-with-claude-code.md):
how to get the best output from Claude while keeping token use low.

## Debugging

Read [docs/engineering/debugging.md](docs/engineering/debugging.md): request ids, logs, traces,
the debugger and the database.
