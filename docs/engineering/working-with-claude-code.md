# Working with Claude Code

How we get the best output from Claude Code while keeping token use (cost and speed) low. The same
habits apply in icarri-web and icarri-mobile.

## How this repository is set up for Claude

| Piece | Loaded | Purpose |
|---|---|---|
| `CLAUDE.md` (root) | every session | the rules that must never be broken; kept short on purpose |
| `db/CLAUDE.md` and other nested ones | only when Claude works in that folder | area rules |
| `.claude/skills/*` | only the one-line description, until used | step-by-step recipes: `spec-feature`, `contract-change`, `api-endpoint`, `db-migration`, `debug-issue`, `review-checklist` (icarri-web and icarri-mobile each have `build-screen`) |
| `internal/<module>/doc.go` | when read | what a module owns, in 20 lines, instead of reading the module |
| `docs/specs/*` | when read | the exact behaviour to build, with acceptance-criterion ids |
| `contracts/*` | when read | the exact API |
| `.claude/settings.json` | always | safe commands allowed, risky ones ask, secrets blocked; formats Go after each edit |

## A good session, step by step

1. **One task per session.** Start fresh (`/clear`) for unrelated work. Old context costs tokens and confuses.
2. **Point at the source of truth.** "Implement BOOK-01 to BOOK-06 from `docs/specs/customer/find-and-book.md`"
   beats "build booking". Mention exact files with `@path`.
3. **Plan before big changes.** Use plan mode (Shift+Tab) for anything touching several files; approve the plan, then let it build.
4. **Let the skill drive.** Say "use the db-migration skill" (or let Claude pick it): the skill holds the checklist so you don't have to.
5. **Tests prove it.** Ask for the failing test first, then the code. Paste the test output, not a description.
6. **Review before the pull request:** `/code-review` (the `review-checklist` skill), plus `/security-review` for sign-in, money or personal data.
7. **Long task?** `/compact` with a focus ("keep the booking saga decisions") rather than letting context overflow.

## Choosing the model

| Work | Model |
|---|---|
| Architecture, specs, contracts, tricky bugs, security and money code | the most capable model (Opus) |
| Routine endpoints, tests, refactors following an existing pattern | Sonnet |
| Quick lookups, renames, small edits | Haiku |

Switch with `/model`. Broad searches go to a subagent (the Explore agent), so the main conversation
stays small.

## Saving tokens without losing quality

- **Don't let Claude read large or generated files whole:** `docs/product/prototype.html` (1.2 MB),
  `docs/database/erd.html`, generated Go code (`*.gen.go`) and
  lock files. Search them, or read the spec, contract or migration they come from.
- **Paste the relevant 20 lines of a log, not 2,000.** Better: give the `request_id` and let Claude search.
- **Keep CLAUDE.md short.** A rule that applies to one folder goes in that folder's CLAUDE.md, and a
  procedure goes in a skill.
- **Name things precisely:** spec ids, test names, file paths and request ids let Claude go straight there.
- **Don't re-explain decisions;** link the ADR.

## What Claude must not do here

- Commit, push or apply migrations without being asked.
- Read `.env`, keys or service-account files (blocked in settings).
- Change the database schema or the contract without a spec and a pull request.
- Loosen `internal/archtest` or a database rule to make a test pass.
