// Package profile is the Core API module for people: the shared user profile,
// the customer profile, the driver profile and its approval workflow (KYC
// documents and status history), saved addresses and emergency contacts.
//
// Database: profile schema (user_profiles, customer_profiles,
// driver_profiles, driver_status_history, driver_documents,
// driver_document_files, saved_addresses, emergency_contacts).
//
// HTTP: /v1/me (the Profile screen in both modes), /v1/driver/onboarding/*,
// and /v1/admin/drivers/* for approval.
//
// Rules: onboarding (/v1/driver/onboarding/*, /v1/driver/uploads) works before
// approval; other driver endpoints need an approved driver profile. Document
// files live in R2 (MinIO locally); the database keeps only the object key and
// checksum. Document numbers are stored encrypted with a blind index and hint.
package profile
