// Package identity is the Core API module for sign-in and access: phone OTP,
// sessions and refresh-token rotation, devices, roles and permissions,
// consent records and data-subject requests.
//
// Database: identity schema (users, roles, permissions, role_permissions,
// user_roles, external_identities, devices, sessions, refresh_tokens,
// otp_requests, legal_document_versions, consent_records,
// data_subject_requests).
//
// HTTP: /v1/auth/* (public, rate limited) and the role and session parts of
// /v1/me. It also provides the middleware every other module uses to decide
// who may call /v1/customer/*, /v1/driver/* and /v1/admin/*. The server checks
// role and driver approval on every request; the app never decides.
//
// Rules: phone numbers are stored only as *_enc, *_bidx and *_hint. Never log
// an OTP, a token or a phone number.
package identity
