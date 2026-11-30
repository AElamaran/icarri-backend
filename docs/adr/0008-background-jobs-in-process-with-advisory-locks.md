# 0008. Background jobs run inside each program, one instance at a time

- **Status:** Accepted
- **Date:** 2026-11-30

## Context

Several rules are time-based: ride requests and offers expire, shifts without a heartbeat close,
chats close a day after the trip, outbox events must reach their consumers, old rows must be purged,
weekly payouts run on Mondays and deleted accounts are anonymised after 30 days. Until now these ran
"on read" (dispatch) or not at all (Recent Activity stayed empty). The Core API and Payments may run
as several instances, and Phase 1 must also run locally with `go run`.

## Decision

- A job is a named function run on a fixed interval: `platform/jobs`. Each program (Core API,
  Payments) registers the jobs of its own modules and starts the runner beside its HTTP server.
- Before each run the runner takes a PostgreSQL session advisory lock named after the job
  (`pg_try_advisory_lock`). If another instance holds it, that run is skipped. So any number of
  instances may run the runner; each job still runs once at a time.
- Jobs are idempotent and work in small batches, so a run cut short by a deploy just continues
  next time. Calendar rules ("on Mondays") are written as interval jobs that check the date and use
  an idempotency key per period.
- Runs use the SYSTEM actor and a request id `job:<name>:<uuid>`, so audit columns, change log
  and logs show who changed what. A panic or error in a run is logged; the next run tries again.
- `JOBS_ENABLED=false` turns the runner off for an instance, for deployments that keep serving
  instances and job instances apart.
- The outbox relay is a job: it hands each unpublished event to in-process consumers (first:
  the activity projector), de-duplicated per consumer through `platform.processed_events` in the
  same transaction as the consumer's writes. When Pub/Sub arrives, the relay publishes instead and
  the consumers subscribe; the consumer code and its de-duplication stay the same.

## Consequences

- No new program to deploy or operate; jobs see the same configuration, pool and module APIs.
- On a platform that stops instances when idle (scale to zero), at least one instance must stay up
  with `JOBS_ENABLED=true`, or a scheduler must keep one awake.
- A slow job holds one database connection for its lock while it runs; batches keep runs short.
- Dispatch keeps its on-read refresh, so a request still moves when it is polled between runs.

## Alternatives considered

- **A separate worker program:** cleaner isolation, but one more binary, image and configuration
  for a small team; `JOBS_ENABLED` gives the same split when needed.
- **An external scheduler calling HTTP endpoints:** ties local development to cloud services and
  adds endpoints that must be protected.
- **A job queue library (river, asynq):** a new dependency and tables (the schema is frozen) for
  what interval jobs over existing tables already do.
