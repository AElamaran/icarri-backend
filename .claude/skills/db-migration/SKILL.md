---
name: db-migration
description: Add or change tables, columns, indexes, constraints, triggers or grants in the Icarri core or payments PostgreSQL database. Use for any change under db/, including new statuses, new history tables and seed or integrity-check updates.
---

# Database migration (Icarri)

The migrations in `db/{core,payments}/migrations` are the single source of truth. The design
rules are in `docs/database/README.md`; read the section for the kind of change before writing SQL.

**The Phase 1 schema is frozen** (CLAUDE.md, rule 8): a migration needs the team's agreement first,
recorded as an open question in `docs/specs/phase-1-map.md`. Prefer solving it in code.

## 1. Decide where it goes

- Which module owns the data? Its schema is the only place for the table. Money and ledger data go in
  the **payments** database, never in core.
- Pointing at another module's row? Store the `uuid` with a `-- ref: <schema>.<table>` comment. No foreign key.
- Changing an existing column used by running code? Plan **expand → migrate → contract** over
  separate releases: add the new column, backfill, switch the code, and drop the old column later.

## 2. Create the file

```bash
cd db
atlas migrate new --env core <short_snake_name>      # or --env payments
```

Never edit a migration that has been applied anywhere, including dev and staging.

## 3. Write the SQL using the house patterns

A normal table:

```sql
CREATE TABLE trips.example (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    trip_id      uuid        NOT NULL REFERENCES trips.trips (id),   -- same module: real FK
    user_id      uuid        NOT NULL,                               -- ref: identity.users
    status       text        NOT NULL DEFAULT 'OPEN',
    amount_cents bigint      NOT NULL CHECK (amount_cents >= 0),
    currency     char(3)     NOT NULL DEFAULT 'LKR',
    created_at   timestamptz NOT NULL DEFAULT now(),
    created_by   uuid,
    updated_at   timestamptz NOT NULL DEFAULT now(),
    updated_by   uuid,
    version      integer     NOT NULL DEFAULT 1,
    CONSTRAINT example_status_chk CHECK (status IN ('OPEN', 'CLOSED'))
);
COMMENT ON TABLE trips.example IS 'What one row means, in one sentence.';

-- Serves: driver "open items" list, newest first (GET /v1/driver/...).
CREATE INDEX example_open_idx ON trips.example (trip_id, created_at DESC) WHERE status = 'OPEN';

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON trips.example
    FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON trips.example
    FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
```

A status that users or support will ask about also gets a history table, fed by a trigger and append-only:

```sql
CREATE TRIGGER log_status AFTER INSERT OR UPDATE OF status ON trips.example
    FOR EACH ROW EXECUTE FUNCTION platform.log_status_change('trips.example_status_history', 'example_id');
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON trips.example_status_history
    FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();
REVOKE INSERT, UPDATE, DELETE ON trips.example_status_history FROM msr_core_app;   -- written only by the trigger
```

Copy the exact shape of an existing history table, such as `trips.trip_status_history`.

Checklist for the SQL:

- [ ] Types: `uuid` ids, `timestamptz` (UTC), `bigint *_cents` + `currency`, `text` + `CHECK` for enums.
- [ ] Personal data only as `*_enc` / `*_bidx` / `*_hint`. The change log redacts columns by name
      (ending in `_enc`, `_bidx`, `_hash`, `token` or `sha256`, see `platform.redact`), so a secret column
      must be named that way. `*_hint` is not redacted: keep hints to something like the last 4 digits.
- [ ] Every index has a `-- Serves:` comment. No index without a known query. Use partial indexes for "open" rows.
- [ ] Large append-only tables (events, samples, logs) are partitioned by month and added to the
      `ensure_monthly_partitions` job (see `db/README.md`, Operations).
- [ ] Grants: new tables inherit the schema's default privileges; `REVOKE` anything the app role must not do.
- [ ] Soft delete or anonymise instead of `DELETE` for anything a user, driver or auditor may ask about later.

## 4. Prove it

- Add a test block to `<db>/tests/rules.sql` for each new rule (it must fail before your change).
- Add a query to `<db>/checks/integrity.sql` for anything that could drift (healthy = no rows).
- Update `<db>/seeds/dev.sql` if screens need sample rows.

```bash
(cd db && atlas migrate hash --env core)        # or payments; commit atlas.sum
go test ./db/... -count=1                       # needs TEST_DATABASE_ADMIN_URL
go run ./cmd/devdb reset                        # local databases rebuilt with the new migration and seeds
python docs/database/tools/build_erd.py         # regenerate the ER diagram
```

A new table with personal data also needs the owning module's `Anonymise` to clear it.

## 5. In the pull request

Say which module owns the change, whether it is expand / migrate / contract, how long it locks
(avoid `ALTER TABLE` rewrites on big tables; build indexes on big tables `CONCURRENTLY` in a
migration of its own), and how to roll back.
