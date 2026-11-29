package main

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// onlineCarDriver signs a driver up with an approved car, as onboarding and staff review would
// leave them, and puts them online at the point (TRIP-01); it returns the token.
func (a *app) onlineCarDriver(t *testing.T, phone, name, plate string, lat, lng float64) string {
	t.Helper()
	token := a.newDriver(t, phone, name)
	_, me := a.call(t, http.MethodGet, "/v1/me", token, nil)
	code, car := a.call(t, http.MethodPost, "/v1/driver/vehicles", token, map[string]any{
		"vehicle_type": "CAR", "make": "Toyota", "model": "Axio", "plate_no": plate, "passenger_capacity": 4})
	if code != 201 {
		t.Fatalf("car: %d %v", code, car)
	}
	a.fleet.Approve(uuid.MustParse(car["id"].(string)))
	a.profiles.ApproveDriver(uuid.MustParse(me["id"].(string)))
	code, shift := a.call(t, http.MethodPut, "/v1/driver/shift", token, map[string]any{
		"online": true, "vehicle_id": car["id"], "location": map[string]float64{"lat": lat, "lng": lng}})
	if code != 200 || shift["online"] != true || shift["vehicle"].(map[string]any)["vehicle_type"] != "CAR" {
		t.Fatalf("TRIP-01 online: %d %v", code, shift)
	}
	return token
}

// TestOnDemandRide walks a ride request over HTTP: a customer asks for a car, nearby online
// drivers see the offer, the first to accept with a quote wins, and the request becomes a booking
// the customer follows like any other (REQ-01, REQ-03 to REQ-05, REQ-08, REQ-10).
func TestOnDemandRide(t *testing.T) {
	a := newApp(t)
	pending := a.newDriver(t, "+94771230801", "Kasun Perera")
	if code, body := a.call(t, http.MethodGet, "/v1/driver/offers", pending, nil); code != 403 || body["code"] != "driver_not_approved" {
		t.Fatalf("REQ-10: %d %v", code, body)
	}

	nimal := a.onlineCarDriver(t, "+94771230802", "Nimal Perera", "WP CAR-1001", 6.9361, 79.8612) // 1 km from the pickup
	sunil := a.onlineCarDriver(t, "+94771230803", "Sunil Silva", "WP CAR-1002", 6.9406, 79.8612)  // 1.5 km
	if code, _ := a.call(t, http.MethodPut, "/v1/driver/shift/location", nimal, map[string]float64{"lat": 6.9361, "lng": 79.8612}); code != 204 {
		t.Fatalf("heartbeat: %d", code)
	}

	customer, _ := a.newCustomer(t, "+94771230804", "Ishara Dias")
	ride := map[string]any{"vehicle_type": "CAR", "pickup": map[string]any{"label": "Colombo 03", "lat": 6.9271, "lng": 79.8612},
		"dropoff": map[string]any{"label": "Negombo", "lat": 7.2083, "lng": 79.8358}, "payment_method": "CASH"}
	code, req := a.callWith(t, http.MethodPost, "/v1/customer/ride-requests", customer, ride, idem())
	if code != 201 || req["status"] != "SEARCHING" || req["driver"] != nil {
		t.Fatalf("REQ-01 request: %d %v", code, req)
	}
	requestID := req["id"].(string)
	if code, body := a.callWith(t, http.MethodPost, "/v1/customer/ride-requests", customer, ride, idem()); code != 409 || body["code"] != "active_request_exists" {
		t.Fatalf("REQ-03: %d %v", code, body)
	}

	offerOf := func(token string) string {
		t.Helper()
		_, offers := a.call(t, http.MethodGet, "/v1/driver/offers", token, nil)
		items := offers["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("offers: %v", offers)
		}
		o := items[0].(map[string]any)
		if o["ride_request"].(map[string]any)["customer"].(map[string]any)["display_name"] != "Ishara D." {
			t.Fatalf("drivers see the customer's first name and initial: %v", o)
		}
		return o["id"].(string)
	}
	nimalOffer, sunilOffer := offerOf(nimal), offerOf(sunil)

	if code, body := a.call(t, http.MethodPost, "/v1/driver/offers/"+nimalOffer+"/accept", nimal, map[string]any{}); code != 422 {
		t.Fatalf("REQ-04 no quote: %d %v", code, body)
	}
	code, trip := a.call(t, http.MethodPost, "/v1/driver/offers/"+nimalOffer+"/accept", nimal, map[string]any{"quoted_fare": lkr(120000)})
	if code != 200 || trip["kind"] != "ON_DEMAND" || len(trip["passengers"].([]any)) != 1 {
		t.Fatalf("REQ-04 accept: %d %v", code, trip)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/driver/offers/"+sunilOffer+"/accept", sunil, map[string]any{"quoted_fare": lkr(110000)}); code != 409 || body["code"] != "offer_unavailable" {
		t.Fatalf("REQ-05 second driver: %d %v", code, body)
	}

	code, got := a.call(t, http.MethodGet, "/v1/customer/ride-requests/"+requestID, customer, nil)
	if code != 200 || got["status"] != "ACCEPTED" || cents(got, "agreed_fare") != 120000 || got["booking_id"] == nil ||
		got["driver"].(map[string]any)["display_name"] != "Nimal Perera" {
		t.Fatalf("accepted request: %d %v", code, got)
	}
	code, booking := a.call(t, http.MethodGet, "/v1/customer/bookings/"+got["booking_id"].(string), customer, nil)
	if code != 200 || booking["status"] != "CONFIRMED" || cents(booking, "fare", "total") != 120000 || booking["trip"].(map[string]any)["kind"] != "ON_DEMAND" {
		t.Fatalf("the customer follows a booking: %d %v", code, booking)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/customer/ride-requests/"+requestID+"/cancel", customer, nil); code != 409 || body["code"] != "invalid_state" {
		t.Fatalf("REQ-08 cancel after acceptance: %d %v", code, body)
	}

	if code, shift := a.call(t, http.MethodPut, "/v1/driver/shift", sunil, map[string]any{"online": false}); code != 200 || shift["online"] != false {
		t.Fatalf("offline: %d %v", code, shift)
	}
	if code, _ := a.call(t, http.MethodPut, "/v1/driver/shift/location", sunil, map[string]float64{"lat": 6.94, "lng": 79.86}); code != 409 {
		t.Fatalf("heartbeat while offline: %d", code)
	}
}
