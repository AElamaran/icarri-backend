// Package platform is the shared kernel every module and service builds on:
// configuration, structured logging, tracing, database pools and transactions,
// the request context written into each transaction, the transactional outbox,
// consumer de-duplication and idempotency keys.
//
// Database: the platform schema in each database (outbox_events,
// processed_events, idempotency_keys, audit_log, change_log, feature_flags,
// client_releases).
//
// Every transaction that writes data first runs
//
//	select set_config('app.actor_user_id', $1, true),
//	       set_config('app.actor_kind',    $2, true),
//	       set_config('app.request_id',    $3, true),
//	       set_config('app.trace_id',      $4, true),
//	       set_config('app.change_reason', $5, true)
//
// so the audit triggers can stamp created_by / updated_by and the change log.
// The final true scopes each setting to the transaction.
//
// Rules: platform imports no domain module or service. Keep it small: code
// moves here only when two or more modules need exactly the same thing.
package platform
