# Icarri — Phase 1 database (Home · Drive · Profile)

Reference design for the customer and driver flows of Multi Service Ride, built on
the architecture plan: modular monolith on PostgreSQL 16 + PostGIS (Cloud SQL),
a separate Payments & Wallet database, Redis, Cloudflare R2.

The migrations in [`backend/db`](../../backend/db) are the single source of truth. This folder
holds the design rules (this file) and the ER diagram page (`erd.html`), which
`tools/build_erd.py` generates from the migrations, so the picture never drifts from the code.

| Where | What it is |
|---|---|
| `backend/db/core/migrations/` | Core DB: 12 schemas, 61 tables, one migration file per module, roles and grants |
| `backend/db/payments/migrations/` | Payments DB: double-entry ledger, charges, refunds, earnings, payouts, reconciliation |
| `backend/db/*/checks/integrity.sql` | Nightly "data doctor" queries. Healthy = no rows |
| `backend/db/*/tests/rules.sql`, `backend/db/db_test.go` | Rule tests, run in CI on PostgreSQL 16 + PostGIS |
| `backend/db/*/seeds/dev.sql` | Prototype-like data for local, dev and staging |
| `erd.html` | Interactive ER diagram + data dictionary (generated) |
| `tools/` | Generator for `erd.html` |

Every pull request that touches the database builds both databases from the migrations
on PostgreSQL 16 + PostGIS, runs the rule tests (double booking, overselling, fare maths,
tracking timeline, audit stamping, change log, redaction, privilege boundaries, overlapping
trips, PostGIS search, ledger balance, overdraft, escrow double-release, double charge,
two-person payout rule, commission overlap), loads the dev seed, and requires every
integrity check to return no rows. See `backend/db/README.md`.

---

## Rules every change must follow

### Modules and references
- One Postgres schema per module (`identity`, `profile`, `fleet`, `trips`, `dispatch`,
  `tracking`, `reviews`, `chat`, `activity`, `notify`) plus `ref` (reference data) and
  `platform` (shared kernel).
- `FOREIGN KEY` only inside a module, or to `ref`. A link to another module is a plain
  `uuid` column with the comment `-- ref: schema.table`, never a join in application code.
  Use the owning module's Go interface, or a local read model fed by events.
- Users are never hard-deleted. PDPA deletion anonymises `identity.users`, so every
  stored uuid stays valid. `05_core_integrity_checks.sql` (C07) catches any orphan.

### Table kinds
| Kind | Columns | Trigger |
|---|---|---|
| Entity (mutable) | `created_at, created_by, updated_at, updated_by, version` | `platform.stamp_row` (always), `platform.capture_change` (important tables) |
| Event / log (append-only) | `created_at` or `occurred_at`, actor columns, `trace_id` | `platform.forbid_change` |
| Status history | `from_status, to_status, actor_kind, actor_user_id, reason, trace_id, occurred_at` | written by `platform.log_status_change` only |
| Derived read model | `updated_at`, `source_version` | written by an event projector; safe to rebuild |

### Request context (set by the API at the start of every transaction)
```sql
SELECT set_config('app.actor_user_id', $1, true),   -- uuid of the signed-in user, '' for jobs
       set_config('app.actor_kind',    $2, true),   -- CUSTOMER | DRIVER | STAFF | SYSTEM
       set_config('app.request_id',    $3, true),
       set_config('app.trace_id',      $4, true),   -- OpenTelemetry trace id
       set_config('app.change_reason', $5, true);   -- optional, shown in status history
```
Transaction-local, so it is safe with PgBouncer transaction pooling. Triggers read it to
fill `created_by` / `updated_by`, status histories and `platform.change_log`.

### Naming and types
- snake_case; tables plural, columns singular. FKs `<entity>_id`; user links named by role
  (`customer_user_id`, `driver_user_id`, `reviewed_by_user_id`).
- Constraint names: `<table>_<what>_key | _fkey | _chk | _excl`; indexes `_idx`, unique `_key`, BRIN `_brin`.
- PK `uuid` (UUIDv7 from the app). Reference tables use a natural `code text`. High-volume
  logs use `bigint GENERATED ALWAYS AS IDENTITY`.
- Money: `bigint *_cents` + `currency char(3)`. Never `float`, never `numeric` arithmetic in SQL.
- Time: `timestamptz` named `*_at`, stored UTC; dates `*_on`. Display in Asia/Colombo.
- Status / enum values: `text` + `CHECK (... IN (...))`, UPPER_SNAKE. Business-managed
  lists (vehicle types, documents, places) are `ref` tables, never Postgres `ENUM`.
- `NOT NULL` by default. Nullable only when "unknown / not applicable" is a real state.
- `jsonb` only for genuinely open-ended data (event payloads, i18n params, raw webhooks),
  never for fields you filter or join on.
- PII: `*_enc` (AES-256-GCM, Tink keyset in Cloud KMS, key id inside the ciphertext so keys
  rotate), `*_bidx` (HMAC blind index for lookups and uniqueness), `*_hint` (masked display).

### Deletes
- Business records (trips, bookings, payments, ledger) are never deleted; they change status.
- User-owned settings (saved addresses, emergency contacts) are hard-deleted; the change log
  keeps the trail. No scattered `deleted_at` columns: forgotten `WHERE deleted_at IS NULL`
  filters are a classic bug source.
- Reference rows are deactivated (`is_active = false`), not deleted.

### Indexing
- Every index exists for a named query; the comment next to it says which.
- Hot-path list indexes are partial (`WHERE status = 'SCHEDULED'`, `WHERE read_at IS NULL`)
  so they stay small as history grows.
- Composite order = equality columns first, then range / sort columns, then `id` as a
  tie-breaker for keyset pagination. No `OFFSET` paging on user-facing lists.
- GiST for geography, GIN trigram for fuzzy name search, BRIN for time-ordered logs.
- Index a foreign-key column only when something queries by it or deletes its parent.
- Production migrations use `CREATE INDEX CONCURRENTLY`.

### Loading only what a screen needs
- Each screen has a query budget (listed in `erd.html`): Home ≤ 4 indexed lookups, Find a
  Ride 1 query, seat map 2, Profile ≤ 5 in parallel.
- No N+1: list screens read local read models (`trips.user_cards`, `activity.feed_items`,
  `ledger.account_balances`, open `payments.settlements`) instead of calling another module
  per row.
- Counters are maintained, never `COUNT(*)` on a hot path (`seats_available`, rating
  averages, settlement totals, unread via partial index).
- sqlc queries name their columns; no `SELECT *`. List endpoints return card fields only.
- `version` doubles as an HTTP ETag; `updated_at` supports "changed since" sync for the apps.

### Migrations
- Atlas, one directory per database (`backend/db/<db>/migrations`); the first release has one file
  per module. Forward-only. Each migration is reviewed by a code owner of that module; anything
  under payments needs two reviewers. `atlas.sum` must be regenerated after every change (CI checks it).
- Expand → migrate → contract: add a column, backfill, switch reads, and only drop the old
  column a release later. Never rename or drop in the same release as the code change.
- `SET lock_timeout = '3s'` in every migration so it fails fast instead of queueing behind traffic.
- New tables follow the table-kind rules above and get grants through default privileges;
  new history tables must be revoked from app roles explicitly (see the roles migration).

### Roles and limits
- App roles have no DDL, no `TRUNCATE`, no `TEMP`, and cannot write histories, change log or
  balances directly (those are written by `SECURITY DEFINER` triggers).
- `statement_timeout`, `lock_timeout` and `idle_in_transaction_session_timeout` are set per role.
- Reporting reads a replica as `msr_reporting`: read-only, ciphertext only (no KMS access).

### Operations
- Cloud SQL HA, point-in-time recovery, backups copied to asia-southeast1. Target RPO 5 min,
  RTO 1 h. Restore drill every quarter.
- A monthly job runs `platform.ensure_monthly_partitions(...)` so the next months' partitions
  exist; check C11 / P09 alerts if rows hit a default partition.
- `pg_stat_statements`, Query Insights, slow-query log at 500 ms, pgAudit for DDL and role changes.
- Integrity checks run nightly on the replica; any row raises an alert.
- Non-production environments use synthetic data only. Production PII is never copied down.

### Retention (to confirm with legal)
| Data | Kept |
|---|---|
| Ledger, payments, payouts, audit log | 7 years |
| Bookings, trips, status histories | 7 years (financial records) |
| Change log (core) | 2 years |
| Location samples, chat messages, in-app notifications | 180 days |
| OTP requests, delivery log | 90 days |
| Outbox (published), processed events | 7 / 14 days |

## Regenerating the diagram
```bash
pip install pglast
python docs/database/tools/build_erd.py
```
