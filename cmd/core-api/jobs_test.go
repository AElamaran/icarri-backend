package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

// activityTypes returns the user's Recent Activity item types with their actions, newest first.
func (a *app) activityTypes(t *testing.T, token string) map[string]any {
	t.Helper()
	code, body := a.call(t, http.MethodGet, "/v1/me/activity", token, nil)
	if code != 200 {
		t.Fatalf("activity: %d %v", code, body)
	}
	out := map[string]any{}
	for _, it := range body["items"].([]any) {
		item := it.(map[string]any)
		out[item["type"].(string)] = item
	}
	return out
}

// TestRecentActivityFromEvents: the relay turns booking and trip events into Recent Activity for
// both sides, once each (JOB-01, JOB-07).
func TestRecentActivityFromEvents(t *testing.T) {
	a := newApp(t)
	r := a.bookedRide(t, 71)
	if items := a.activityTypes(t, r.customer); len(items) != 0 {
		t.Fatalf("before the relay: %v", items)
	}
	a.runJob(t, "outbox.relay")
	a.runJob(t, "outbox.relay") // nothing new the second time
	customer := a.activityTypes(t, r.customer)
	booked, ok := customer["BOOKING_CONFIRMED"].(map[string]any)
	if !ok || len(customer) != 1 || booked["action"] != "TRACK" || booked["title_key"] != "activity.booking_confirmed" ||
		booked["subject"].(map[string]any)["id"] != r.bookingID || booked["title_params"].(map[string]any)["seats"] == "" {
		t.Fatalf("JOB-01 customer: %v", customer)
	}
	driver := a.activityTypes(t, r.driver)
	seat, ok := driver["SEAT_BOOKED"].(map[string]any)
	if !ok || len(driver) != 1 || seat["subject"].(map[string]any)["id"] != r.tripID || seat["title_params"].(map[string]any)["name"] != "Ishan F." {
		t.Fatalf("JOB-01 driver: %v", driver)
	}
	if _, home := a.call(t, http.MethodGet, "/v1/customer/home", r.customer, nil); len(home["recent_activity"].([]any)) != 1 {
		t.Fatalf("Home shows it: %v", home["recent_activity"])
	}

	a.complete(t, r)
	a.runJob(t, "outbox.relay")
	if done, ok := a.activityTypes(t, r.customer)["RIDE_COMPLETED"].(map[string]any); !ok || done["action"] != "RATE" {
		t.Fatalf("JOB-07 customer: %v", a.activityTypes(t, r.customer))
	}
	trip, ok := a.activityTypes(t, r.driver)["TRIP_COMPLETED"].(map[string]any)
	if !ok || trip["title_params"].(map[string]any)["passengers"] != "1" {
		t.Fatalf("JOB-07 driver: %v", a.activityTypes(t, r.driver))
	}
	if left := a.events.Unpublished(); len(left) != 0 {
		t.Fatalf("unpublished events: %v", left)
	}

	// A driver's cancel tells every passenger.
	r2 := a.bookedRide(t, 72)
	a.call(t, http.MethodPost, "/v1/driver/trips/"+r2.tripID+"/cancel", r2.driver, map[string]string{"reason": "Van broke down"})
	a.runJob(t, "outbox.relay")
	if _, ok := a.activityTypes(t, r2.customer)["TRIP_CANCELLED"]; !ok {
		t.Fatalf("cancelled: %v", a.activityTypes(t, r2.customer))
	}
}

// TestDispatchSweep: without anyone polling, a request past its 10 minutes ends and a silent
// shift closes (JOB-04, JOB-05).
func TestDispatchSweep(t *testing.T) {
	a := newApp(t)
	driver := a.onlineCarDriver(t, "+94771271001", "Sunil Perera", "WP CAR-1001", 6.9271, 79.8612)
	_, shift := a.call(t, http.MethodGet, "/v1/driver/shift", driver, nil)
	shiftID := uuid.MustParse(shift["shift_id"].(string))

	customer, _ := a.newCustomer(t, "+94771271002", "Ishara Dias")
	ride := map[string]any{"vehicle_type": "CAR", "pickup": map[string]any{"label": "Colombo 03", "lat": 6.9271, "lng": 79.8612},
		"dropoff": map[string]any{"label": "Negombo", "lat": 7.2083, "lng": 79.8358}, "payment_method": "CASH"}
	code, req := a.callWith(t, http.MethodPost, "/v1/customer/ride-requests", customer, ride, idem())
	if code != 201 {
		t.Fatalf("request: %d %v", code, req)
	}
	requestID := uuid.MustParse(req["id"].(string))
	a.dispatch.Expire(requestID)
	a.dispatch.SetLastSeen(shiftID, time.Now().Add(-4*time.Minute))
	a.runJob(t, "dispatch.sweep")

	if got := a.dispatch.ClosedReason(shiftID); got != "HEARTBEAT_TIMEOUT" {
		t.Fatalf("JOB-05 shift: %q", got)
	}
	a.runJob(t, "outbox.relay")
	item, ok := a.activityTypes(t, customer)["NO_DRIVER_FOUND"].(map[string]any)
	if !ok || item["subject"].(map[string]any)["id"] != requestID.String() || item["action"] != nil {
		t.Fatalf("JOB-04 activity: %v", a.activityTypes(t, customer))
	}
	if _, body := a.call(t, http.MethodGet, "/v1/customer/ride-requests/"+requestID.String(), customer, nil); body["status"] != "NO_DRIVER_FOUND" {
		t.Fatalf("JOB-04 request: %v", body["status"])
	}
}

// TestChatCloseJob: a conversation past its closing time is CLOSED by the job (JOB-06).
func TestChatCloseJob(t *testing.T) {
	a := newApp(t)
	r := a.bookedRide(t, 73)
	_, list := a.call(t, http.MethodGet, "/v1/me/conversations", r.customer, nil)
	id := uuid.MustParse(list["items"].([]any)[0].(map[string]any)["id"].(string))
	a.runJob(t, "chat.close")
	if status, _ := a.chat.Status(id); status != "OPEN" {
		t.Fatalf("still open: %s", status)
	}
	a.chat.CloseAt(id, time.Now().Add(-time.Minute))
	a.runJob(t, "chat.close")
	if status, at := a.chat.Status(id); status != "CLOSED" || at == nil {
		t.Fatalf("JOB-06: %s %v", status, at)
	}
}
