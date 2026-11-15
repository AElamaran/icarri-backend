# Database (`backend/db`)

PostgreSQL 16 + PostGIS for the core API, and a separate PostgreSQL database for
the Payments & Wallet service. The migrations here are the single source of
truth; the design rules every change must follow are in
[docs/database/README.md](../../docs/database/README.md) and the ER diagram is
[docs/database/erd.html](../../docs/database/erd.html).

```
backend/db/
├── atlas.hcl                 Atlas config: envs "core" and "payments"
├── core/
│   ├── migrations/           ordered SQL, one file per module + atlas.sum
│   ├── seeds/dev.sql         prototype-like data for local / dev / staging
│   ├── checks/integrity.sql  nightly "data doctor" (healthy = no rows)
│   └── tests/rules.sql       rule tests run by db_test.go
├── payments/                 same layout for the payments database
├── local/init.sql            creates msr_core + msr_payments in Docker
└── db_test.go                builds both databases and runs all of the above
```

## Run it locally

Needs Docker Desktop, the [Atlas CLI](https://atlasgo.io/getting-started) and `psql`.

```bash
docker compose -f backend/compose.yaml up -d
```

```bash
cd backend/db
export CORE_DATABASE_URL="postgres://postgres:postgres@localhost:5432/msr_core?sslmode=disable"
export PAYMENTS_DATABASE_URL="postgres://postgres:postgres@localhost:5432/msr_payments?sslmode=disable"
atlas migrate apply --env core
atlas migrate apply --env payments
psql "$CORE_DATABASE_URL" -v ON_ERROR_STOP=1 -f core/seeds/dev.sql
psql "$PAYMENTS_DATABASE_URL" -v ON_ERROR_STOP=1 -f payments/seeds/dev.sql
```

On Windows PowerShell set the variables with `$env:CORE_DATABASE_URL = "postgres://…"`.
All values for local use are in [backend/.env.example](../.env.example).

## Test it

```bash
cd backend
TEST_DATABASE_ADMIN_URL="postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable" go test ./db/... -count=1 -v
```

For each database the test creates a throwaway database and then:

1. applies every migration in order;
2. runs `tests/rules.sql` as the application role (double booking, fare maths, audit stamps,
   change log, redaction, privilege limits, ledger balance, overdraft, escrow, payout approvals,
   overlapping trips, PostGIS search);
3. runs the integrity checks, which must return no rows;
4. repeats on another fresh database with the dev seed, and runs the checks again.

CI runs the same thing on every pull request that touches the database
(`.github/workflows/database.yml`), plus a check that `atlas.sum` is up to date.

## Change the schema

1. `atlas migrate new --env core <short_name>` (or `--env payments`), then write the SQL.
   Never edit a migration that has been applied anywhere.
2. Follow the rules in [docs/database/README.md](../../docs/database/README.md): audit columns +
   `stamp_row`, `-- ref:` for cross-module ids, a comment on every index saying which query it serves,
   expand → migrate → contract for anything that changes existing columns.
3. New rule? Add a block to `tests/rules.sql`. New invariant? Add a query to `checks/integrity.sql`.
4. `atlas migrate hash --env core`, then `go test ./db/...`.
5. Regenerate the diagram: `python docs/database/tools/build_erd.py` (needs `pip install pglast`).

## Operations

- **Apply in production:** Atlas runs as the migration owner from the deploy pipeline. App roles
  (`msr_core_app`, `msr_payments_app`, …) never run DDL.
- **Monthly partitions:** a scheduled job runs, as the migration owner:
  ```sql
  SELECT platform.ensure_monthly_partitions('platform.change_log', 3);
  SELECT platform.ensure_monthly_partitions('tracking.location_samples', 3);   -- core only
  ```
  Rows in a `*_default` partition mean the job missed a month (checks C11 / P09).
- **Nightly checks:** run `core/checks/integrity.sql` and `payments/checks/integrity.sql` on the
  read replica; alert on any row.
- **Login roles:** the roles migration creates `msr_*` login roles with their limits. With Cloud SQL
  IAM authentication, create the IAM database users with these names, or grant the roles to the IAM
  users and copy the `ALTER ROLE … SET` limits onto them.

## Dev seed: who is who

| Person | id | Role |
|---|---|---|
| Ishan Fernando | `11111111-0000-4000-8000-000000000001` | customer, seat 6 on the Kandy van, wallet Rs 3,450.00 |
| Nimal Perera | `…000000000002` | driver, HiAce `WP CAB-1234` + Prius, online, two incoming requests |
| Sanduni Kumari | `…000000000003` | driver, Axio, Colombo → Galle |
| Ruwan Jayasinghe (Lanka Travels) | `…000000000004` | bus operator, Colombo → Jaffna |
| Kasun Fonseka / Chamara Pathirana | `…000000000005` / `…006` | three-wheeler / bike drivers |
| Ishara D. / Kasun R. / Achini W. | `…007` / `…008` / `…009` | customers (ride requests) |
| Dev Admin | `…000000000099` | ADMIN (approved the KYC) |
| Passenger 01–12 | `…000000000101`–`…112` | other passengers on the Kandy and Matara trips |

Encrypted columns in the seed hold placeholders until the backend crypto package exists;
replace the seed with a Go seeder at that point.
