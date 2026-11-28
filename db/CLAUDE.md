# CLAUDE.md — databases

The full rules are in [docs/database/README.md](../docs/database/README.md). For any schema change,
use the `db-migration` skill. The rules that cause most mistakes:

- **Never edit a migration that has been applied anywhere.** Add a new one with
  `atlas migrate new --env core <name>` (or `--env payments`), then run `atlas migrate hash`.
- Every table has the audit columns and the `platform.stamp_row` trigger; tables with business
  history also get `platform.capture_change`. Status columns are `text` + `CHECK`, with a
  `*_status_history` table fed by `platform.log_status_change`.
- No foreign key to another module's schema. Store the id and add `-- ref: <schema>.<table>`.
- Money: `bigint` `*_cents` + `currency`, and only in the payments database.
- Personal data: `*_enc` (ciphertext), `*_bidx` (blind index for lookups), `*_hint` (e.g. last 4 digits).
- Every index has a comment naming the query it serves. Prefer partial indexes for "open" rows.
- Grants: a new table gets its schema's default privileges automatically (see the end of
  `*_roles_and_grants.sql`). In the same migration, `REVOKE` what the app role must not do, such as
  `UPDATE, DELETE` on history or other append-only tables.
- Add a rule test to `tests/rules.sql` for each new invariant, and an integrity query to
  `checks/integrity.sql` for anything that could drift.
- After the change: `go test ./db/...` (needs `TEST_DATABASE_ADMIN_URL`) and
  `python docs/database/tools/build_erd.py`.
