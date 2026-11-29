# Protobuf — service to service

Internal contracts between the Core API and the three services, served with connect-go
(gRPC-compatible) over private Cloud Run ingress with service-identity auth. Apps never call these.

Packages (`go generate ./internal/platform/rpc` lints them and regenerates the Go code in
`internal/platform/rpc`; buf and the plugins are pinned in `tools/go.mod`):

| Package | Server | Called by | Examples |
|---|---|---|---|
| `msr.payments.v1` ([payments.proto](msr/payments/v1/payments.proto)) | Payments & Wallet | Core API (`internal/wallet`, `internal/trips`) | `GetWallet`, `CreateTopUp`, `PayBookingFromWallet`, `RecordCashPayment`, `GetEarnings`, `RequestPayout`; finance: `ListPayoutQueue`, `ApprovePayout`, `MarkPayoutSent/Paid/Failed`, `VerifyPayoutAccount`, `RefundBooking`, `GetBookingRefunds`, `ListCommissionRules`, `ScheduleCommissionRule`; `ListAuditLog` |
| `msr.notify.v1` (planned) | Notifications | Core API | `SendOtp` (most traffic goes through Pub/Sub instead) |
| `msr.realtime.v1` (planned) | Realtime & Tracking | Core API | `PublishTripEvent`, `GetLiveLocation` |

Rules:

- Never change or reuse a field number. Remove a field by marking it `reserved`.
- Every request that changes state carries an `idempotency_key`.
- A breaking change gets a new package version (`v2`). `buf lint` runs with every `go generate`;
  check a change with `go tool -modfile=tools/go.mod buf breaking contracts/proto --against '.git#branch=main,subdir=contracts/proto'`.
- Every call carries the service credential (`Authorization: Bearer`) and the caller's context
  (`X-Request-Id`, `X-Actor-User-Id`, `X-Actor-Kind`), added by `rpc.ClientInterceptor`.
- Errors carry an `Error` detail with the API problem code; `rpc.FromProblem` and `rpc.ToProblem`
  convert both ways, so the app sees the same `code` whichever service refused.
