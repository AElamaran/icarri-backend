// Package realtime is the Realtime & Tracking service: WebSocket connections
// for live trip tracking, driver location updates, live chat delivery and
// in-trip status pushes.
//
// State: Redis holds live positions and connection presence. In the core
// database it uses the msr_realtime_app role, which may only insert chat
// messages and update read receipts. Location history is published as events
// and stored by the tracking module.
//
// API: msr.realtime.v1 for the Core API. Apps connect over WebSockets with a
// short-lived ticket issued by the Core API.
//
// Rules: this package must not import any Core API module or another service.
package realtime
