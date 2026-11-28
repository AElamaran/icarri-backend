---
name: debug-issue
description: Investigate and fix an Icarri bug, failing test or unexpected API response, starting from a request id, error message or bug report. Use for any "this doesn't work", 4xx/5xx response, wrong amount, wrong status or flaky test.
---

# Debug an issue (Icarri)

Find the cause before changing code. Never fix a symptom by loosening a rule, a test or a guard.

## 1. Pin down the facts

- What was expected, according to which spec criterion or contract operation?
- The `request_id` (from the error body or `X-Request-Id`), the endpoint, the user's role, the time.
- Can it be reproduced locally? Note the exact steps.

## 2. Follow the request (docs/engineering/debugging.md)

1. **Logs:** search for the `request_id`; read only the lines around it.
2. **Trace:** open it in Jaeger to see which service and step failed or was slow.
3. **Data:** check the rows involved, their `*_status_history`, `platform.change_log` and, for money,
   `db/payments/checks/integrity.sql`.
4. **Code:** read the owning module's `doc.go`, then only the handler, service and query on the path.

## 3. Reproduce with a failing test

Write the smallest test that fails for the reported reason: a unit test for logic, a handler test for
access or validation, a database rule test for an invariant. Run it and confirm it fails **for the
right reason**.

## 4. Fix the cause

- Wrong role or data visible → fix the guard or the query's ownership filter, and add the refusal test.
- Wrong amount → fix the calculation in cents, and add a test with exact values.
- Race or duplicate → idempotency key, unique constraint or row lock, not a sleep or retry.
- Contract mismatch → decide which side is wrong against the spec; a contract change uses the `contract-change` skill.

## 5. Prove it

Run the new test, then `go test ./...`. In the pull request, describe the root cause in one or two
sentences and link the request id or issue.
