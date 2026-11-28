// Package fleet is the Core API module for vehicles: registration, vehicle
// documents, which drivers may drive which vehicle, and seat layouts.
//
// Database: fleet schema (vehicles, vehicle_drivers, vehicle_documents,
// vehicle_files, seat_layouts, seat_layout_seats) and ref.vehicle_types.
//
// HTTP: /v1/driver/vehicles/* and /v1/admin/vehicles/*.
package fleet
