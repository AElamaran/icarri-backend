# Debugging

Every request can be followed from the app to the database by one id. Parts marked *(Core API
foundation)* arrive with that step of the backend plan.

## 1. Start from the request id

- Every response carries an `X-Request-Id` header, and every error body (RFC 9457 problem JSON) has a
  `request_id` field. *(Core API foundation)*
- The apps show or log that id, and bug reports include it (the GitHub bug template asks for it).

## 2. Find it in the logs

Each service writes one JSON line per event with `request_id`, `trace_id`, `user_id` (a UUID, never a
phone or name), `route`, `status` and `duration_ms`.

```bash
docker compose logs core-api | grep 7f3c9a2e          # services running in Docker
go run ./cmd/core-api 2>&1 | grep 7f3c9a2e            # a service running in your terminal
```

## 3. See the whole path as a timeline

**Not wired yet.** The plan is a Jaeger container (<http://localhost:16686>) showing app → Core API →
Payments → database with the time spent in each step, but the services export no traces yet and
`compose.yaml` has no tracing container. Until then, follow the `request_id` through both services' logs.

## 4. Step through the code

`.vscode/launch.json` has debug configurations for the Core API and the Payments service (Delve). Run
the rest normally, start the one you are investigating under the debugger, and set breakpoints.

## 5. Look at the data

Connect any PostgreSQL client to `localhost:5432` (values in `.env.example`).

| Question | Where to look |
|---|---|
| Who changed this row, and when? | its `created_by` / `updated_by` / `updated_at`, and `platform.change_log` |
| How did this booking or trip reach its status? | `trips.booking_status_history`, `trips.trip_status_history` |
| Which sensitive action did staff take? | `platform.audit_log` |
| Was this event published or consumed twice? | `platform.outbox_events`, `platform.processed_events` |
| Does the money balance? | `db/payments/checks/integrity.sql` (healthy = no rows) |

## 6. Fix it with a test

Reproduce the bug as a failing test first (the `debug-issue` skill walks through it), fix the code,
and keep the test. A bug fixed without a test comes back.

## Common responses

| Status | `code` | Usual cause |
|---|---|---|
| 401 | `unauthenticated` | missing or expired access token: refresh it |
| 403 | `forbidden` | wrong role for this endpoint group |
| 403 | `driver_not_approved` | driver endpoints before the driver profile is approved |
| 404 | `not_found` | the resource doesn't exist **or** isn't yours (deliberately the same answer) |
| 409 | `conflict` | e.g. the seat was just taken, or a state change is no longer allowed |
| 422 | `validation_failed` | the body breaks the contract; `errors` lists each field |
| 429 | `rate_limited` | too many requests; wait for `Retry-After` |
