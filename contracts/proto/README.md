# Protobuf — service to service

Internal contracts between the Core API and the three services, served with connect-go
(gRPC-compatible) over private Cloud Run ingress with service-identity auth. Apps never call these.

Planned packages:

| Package | Server | Called by | Examples |
|---|---|---|---|
| `msr.payments.v1` | Payments & Wallet | Core API | `HoldFunds`, `CaptureHold`, `ReleaseHold`, `GetWallet`, `ListLedgerEntries` |
| `msr.notify.v1` | Notifications | Core API | `SendOtp` (most traffic goes through Pub/Sub instead) |
| `msr.realtime.v1` | Realtime & Tracking | Core API | `PublishTripEvent`, `GetLiveLocation` |

Rules:

- Never change or reuse a field number. Remove a field by marking it `reserved`.
- Every request that changes state carries an `idempotency_key`.
- A breaking change gets a new package version (`v2`). `buf breaking` runs in CI once these files exist.
