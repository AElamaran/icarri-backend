// Package tracking is the Core API module for trip location history. It
// stores the location samples the Realtime service publishes and serves the
// trip route afterwards (receipts, disputes, safety reviews).
//
// Database: tracking schema (location_samples, partitioned by month). The
// Core API role may only SELECT and INSERT here; samples are never updated.
//
// Live positions during a trip go through the Realtime service and Redis, not
// through this module.
package tracking
