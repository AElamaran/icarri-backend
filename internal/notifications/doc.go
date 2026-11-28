// Package notifications is the Notifications service. It consumes events from
// Pub/Sub and sends push (FCM), SMS (a local gateway, with a backup) and email
// (SES), following each user's preferences and quiet hours.
//
// Database: the notify schema in the core database, reached only with the
// msr_notify_app role (preferences, push_endpoints, templates, notifications,
// deliveries).
//
// API: mostly event driven; msr.notify.v1 for the few synchronous calls, such
// as sending an OTP.
//
// Rules: message bodies are rendered from templates. Never log a rendered
// body, a phone number or a push token. This package must not import any Core
// API module or another service.
package notifications
