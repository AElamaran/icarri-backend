# ONB: Driver onboarding and vehicles

- **Status:** Built (Core API: profile and fleet modules)
- **Area:** driver
- **Prototype screens:** not drawn; reached from Profile → Account → Driver / Owner, or sign-in as Driver / Owner
- **Modules:** profile, fleet

## Goal

A new driver uploads their identity documents and registers a vehicle, then submits everything for
staff review. Only approved drivers with approved vehicles can go online or post trips.

## Endpoints

| Method | Path | Purpose |
|---|---|---|
| GET | /v1/driver/onboarding | Status and checklist of what is missing |
| POST | /v1/driver/uploads | Get a short-lived upload URL for a file |
| POST | /v1/driver/onboarding/documents | Register an uploaded driver document (NIC, licence) |
| POST | /v1/driver/onboarding/submit | Submit for review |
| GET / POST | /v1/driver/vehicles | My vehicles / add one |
| GET | /v1/driver/vehicles/{vehicleId} | One vehicle with its documents and review status |
| POST | /v1/driver/vehicles/{vehicleId}/documents | Register an uploaded vehicle document |
| POST | /v1/driver/vehicles/{vehicleId}/submit | Submit a vehicle for review |

These endpoints need the DRIVER role but **not** approval, so onboarding works before approval.

## Rules

- **Uploads:** the app asks for an upload URL (`purpose`, `content_type`, `size_bytes`), sends the file
  directly to storage with `PUT`, then registers it with the returned `upload_id`. JPEG, PNG or PDF, up
  to 10 MB; the URL lasts 10 minutes. Locally, MinIO stands in for Cloudflare R2. Files are private;
  staff see them through short-lived links.
- **Driver documents:** NIC and driving licence (required), with document number (stored encrypted,
  shown as a hint) and, for the licence, the expiry date. One NIC or licence number can't belong to two
  accounts (409 `conflict`). A new upload of the same type supersedes the old one.
- **Vehicles:** type, make, model, year, colour, plate number, passenger capacity (up to the type's
  maximum). The plate is normalised (`WP CAB-1234` → `WPCAB1234`) and must be unique among active
  vehicles. Vans and buses get a seat layout (a default one for their capacity). Vehicle documents:
  registration, revenue licence and insurance (the last two with expiry dates).
- **Uploads are checked when registered:** the upload must be the caller's and for the same purpose,
  is used once, and the file's real type (from its bytes) and size must match what was declared. Up to
  60 upload URLs per user per hour (429 after that).
- **Submit** checks the checklist and moves the driver (or vehicle) to `PENDING_REVIEW`. Submitting again
  while waiting for review changes nothing. Staff approve or
  reject with a reason ([ADM](../admin/operations.md)). A rejected driver or vehicle can fix and resubmit.
- The checklist lists each required item as `MISSING`, `PENDING`, `APPROVED`, `REJECTED` (with reason) or `EXPIRED`.
  A vehicle counts once it is submitted (`PENDING_REVIEW`); a draft shows as `MISSING` with its id in
  `reference_id`, so the app can open it. With several vehicles, the best one counts (approved, then
  waiting for review, then rejected, then draft). An approved licence past its expiry date shows `EXPIRED`.

## Acceptance criteria

- **ONB-01** Given a new driver, then onboarding shows status `ONBOARDING` and NIC, driving licence and one vehicle as `MISSING`.
- **ONB-02** Given an upload request for a 12 MB file, or a `.exe`, then 422 `validation_failed`.
- **ONB-03** Given a completed upload, when registering it as the NIC with a number, then the checklist shows NIC `PENDING` and the response shows only the number's hint.
- **ONB-04** Given an NIC number already used by another account, then 409 `conflict`.
- **ONB-05** Given a van with capacity 15, then the vehicle has a 15-seat layout; capacity 90 returns 422 `validation_failed`.
- **ONB-06** Given a plate already registered on another active vehicle, then 409 `conflict`.
- **ONB-07** Given missing items, when submitting, then 409 `onboarding_incomplete` listing what is missing; when complete, then status `PENDING_REVIEW`.
- **ONB-08** Given a rejected driver, when they upload a new document and resubmit, then status is `PENDING_REVIEW` again.
- **ONB-09** Given an upload id that belongs to another user, when registering it, then 404 `not_found`.

## Data

`profile.driver_profiles`, `driver_documents`, `driver_document_files`, `driver_status_history`,
`fleet.vehicles`, `vehicle_drivers`, `vehicle_documents`, `vehicle_files`, `seat_layouts`,
`seat_layout_seats`, `ref.document_types`. No schema change.

## Out of scope

Automatic document checks (OCR), business operators with several drivers (schema ready, screens later).
