package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/icarri/icarri-backend/internal/platform/uploads/uploadstest"
)

// newDriver signs a new driver in and saves their name, as the app does; it returns the access token.
func (a *app) newDriver(t *testing.T, phone, name string) string {
	t.Helper()
	code, session := a.call(t, http.MethodPost, "/v1/auth/otp/verify", "", verifyBody(phone, "DRIVER"))
	if code != 200 {
		t.Fatalf("driver sign-in: %d %v", code, session)
	}
	access := session["access_token"].(string)
	if code, me := a.call(t, http.MethodPatch, "/v1/me", access, map[string]string{"full_name": name}); code != 200 {
		t.Fatalf("save name: %d %v", code, me)
	}
	return access
}

// upload asks for an upload URL and PUTs a JPEG to it, as the app does; it returns the upload id.
func (a *app) upload(t *testing.T, token, purpose string) string {
	t.Helper()
	code, up := a.call(t, http.MethodPost, "/v1/driver/uploads", token,
		map[string]any{"purpose": purpose, "content_type": "image/jpeg", "size_bytes": len(uploadstest.JPEG)})
	if code != 201 || up["method"] != "PUT" {
		t.Fatalf("upload URL: %d %v", code, up)
	}
	if err := a.objects.PutURL(up["upload_url"].(string), uploadstest.JPEG); err != nil {
		t.Fatal(err)
	}
	return up["upload_id"].(string)
}

func checklist(body map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, it := range body["checklist"].([]any) {
		item := it.(map[string]any)
		out[item["key"].(string)] = item
	}
	return out
}

// TestDriverOnboardingFlow walks a new driver from sign-in to review over HTTP, as the mobile
// app does, and checks every response against the contract (ONB-01 to ONB-07, ONB-09).
func TestDriverOnboardingFlow(t *testing.T) {
	a := newApp(t)
	driver := a.newDriver(t, "+94771230501", "Kasun Perera")
	nextYear := time.Now().AddDate(1, 0, 0).Format(time.DateOnly)

	// ONB-01: everything is missing at first.
	code, ob := a.call(t, http.MethodGet, "/v1/driver/onboarding", driver, nil)
	items := checklist(ob)
	if code != 200 || ob["driver_status"] != "ONBOARDING" || ob["can_submit"] != false ||
		items["NIC"]["state"] != "MISSING" || items["DRIVING_LICENCE"]["state"] != "MISSING" || items["VEHICLE"]["state"] != "MISSING" {
		t.Fatalf("onboarding: %d %v", code, ob)
	}
	// ONB-07: submitting now lists what is missing.
	if code, body := a.call(t, http.MethodPost, "/v1/driver/onboarding/submit", driver, nil); code != 409 || body["code"] != "onboarding_incomplete" || len(body["errors"].([]any)) != 3 {
		t.Fatalf("early submit: %d %v", code, body)
	}

	// ONB-02: a 12 MB file or an .exe is refused.
	for _, in := range []map[string]any{
		{"purpose": "DRIVER_DOCUMENT", "content_type": "image/jpeg", "size_bytes": 12 << 20},
		{"purpose": "DRIVER_DOCUMENT", "content_type": "application/x-msdownload", "size_bytes": 1000},
	} {
		if code, body := a.call(t, http.MethodPost, "/v1/driver/uploads", driver, in); code != 422 || body["code"] != "validation_failed" {
			t.Fatalf("upload %v: %d %v", in, code, body)
		}
	}

	// ONB-03: the NIC is registered; only its hint comes back.
	code, nic := a.call(t, http.MethodPost, "/v1/driver/onboarding/documents", driver, map[string]any{
		"document_type": "NIC", "document_number": "1990 1234 5678",
		"upload_ids": []string{a.upload(t, driver, "DRIVER_DOCUMENT"), a.upload(t, driver, "DRIVER_DOCUMENT")},
	})
	if code != 201 || nic["status"] != "PENDING" || nic["number_hint"] != "••••5678" {
		t.Fatalf("NIC: %d %v", code, nic)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/driver/onboarding/documents", driver, map[string]any{
		"document_type": "DRIVING_LICENCE", "document_number": "B1234567", "upload_ids": []string{a.upload(t, driver, "DRIVER_DOCUMENT")},
	}); code != 422 {
		t.Fatalf("licence without expiry: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/driver/onboarding/documents", driver, map[string]any{
		"document_type": "DRIVING_LICENCE", "document_number": "B1234567", "expires_on": nextYear,
		"upload_ids": []string{a.upload(t, driver, "DRIVER_DOCUMENT")},
	}); code != 201 || body["expires_on"] != nextYear {
		t.Fatalf("licence: %d %v", code, body)
	}

	// ONB-05: a 15-seat van gets a 15-seat layout; 90 seats is refused.
	van := map[string]any{"vehicle_type": "VAN", "make": "Toyota", "model": "HiAce", "model_year": 2019, "colour": "White",
		"plate_no": "WP CAB-7788", "passenger_capacity": 15}
	code, vehicle := a.call(t, http.MethodPost, "/v1/driver/vehicles", driver, van)
	if code != 201 || vehicle["status"] != "DRAFT" || vehicle["display_name"] != "Toyota HiAce" ||
		vehicle["seat_layout"].(map[string]any)["seat_count"] != float64(15) {
		t.Fatalf("vehicle: %d %v", code, vehicle)
	}
	vid := vehicle["id"].(string)
	big := map[string]any{"vehicle_type": "VAN", "make": "Toyota", "model": "HiAce", "plate_no": "WP CAB-9000", "passenger_capacity": 90}
	if code, body := a.call(t, http.MethodPost, "/v1/driver/vehicles", driver, big); code != 422 || body["code"] != "validation_failed" {
		t.Fatalf("90 seats: %d %v", code, body)
	}

	// A draft vehicle is not enough: the checklist points at it.
	_, ob = a.call(t, http.MethodGet, "/v1/driver/onboarding", driver, nil)
	if v := checklist(ob)["VEHICLE"]; v["state"] != "MISSING" || v["reference_id"] != vid {
		t.Fatalf("draft vehicle: %v", v)
	}

	for _, doc := range []map[string]any{
		{"document_type": "VEHICLE_REGISTRATION", "document_number": "CAB7788REG"},
		{"document_type": "REVENUE_LICENCE", "document_number": "RL-55120", "expires_on": nextYear},
		{"document_type": "INSURANCE", "document_number": "INS-778812", "expires_on": nextYear},
	} {
		doc["upload_ids"] = []string{a.upload(t, driver, "VEHICLE_DOCUMENT")}
		if code, body := a.call(t, http.MethodPost, "/v1/driver/vehicles/"+vid+"/documents", driver, doc); code != 201 || body["status"] != "PENDING" {
			t.Fatalf("%s: %d %v", doc["document_type"], code, body)
		}
	}
	if code, body := a.call(t, http.MethodPost, "/v1/driver/vehicles/"+vid+"/submit", driver, nil); code != 200 || body["status"] != "PENDING_REVIEW" {
		t.Fatalf("vehicle submit: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/driver/vehicles", driver, nil); code != 200 || len(body["items"].([]any)) != 1 {
		t.Fatalf("vehicles: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/driver/vehicles/"+vid, driver, nil); code != 200 || len(body["documents"].([]any)) != 3 {
		t.Fatalf("vehicle: %d %v", code, body)
	}

	// ONB-07: complete, so the driver goes to review.
	code, ob = a.call(t, http.MethodPost, "/v1/driver/onboarding/submit", driver, nil)
	if code != 200 || ob["driver_status"] != "PENDING_REVIEW" || ob["can_submit"] != false || checklist(ob)["VEHICLE"]["state"] != "PENDING" {
		t.Fatalf("submit: %d %v", code, ob)
	}

	// Another driver can't reuse the NIC (ONB-04), the plate (ONB-06) or someone else's upload (ONB-09).
	other := a.newDriver(t, "+94771230502", "Nuwan Silva")
	if code, body := a.call(t, http.MethodPost, "/v1/driver/onboarding/documents", other, map[string]any{
		"document_type": "NIC", "document_number": "199012345678", "upload_ids": []string{a.upload(t, other, "DRIVER_DOCUMENT")},
	}); code != 409 || body["code"] != "conflict" {
		t.Fatalf("same NIC: %d %v", code, body)
	}
	van["plate_no"] = "wp cab 7788"
	if code, body := a.call(t, http.MethodPost, "/v1/driver/vehicles", other, van); code != 409 || body["code"] != "conflict" {
		t.Fatalf("same plate: %d %v", code, body)
	}
	stolen := a.upload(t, driver, "DRIVER_DOCUMENT")
	if code, body := a.call(t, http.MethodPost, "/v1/driver/onboarding/documents", other, map[string]any{
		"document_type": "NIC", "document_number": "199155555555", "upload_ids": []string{stolen},
	}); code != 404 || body["code"] != "not_found" {
		t.Fatalf("someone else's upload: %d %v", code, body)
	}
	if code, _ := a.call(t, http.MethodGet, "/v1/driver/vehicles/"+vid, other, nil); code != 404 {
		t.Fatalf("someone else's vehicle: %d", code)
	}
}

// Customers can't reach onboarding: it is a driver endpoint.
func TestOnboardingNeedsTheDriverRole(t *testing.T) {
	a := newApp(t)
	_, session := a.call(t, http.MethodPost, "/v1/auth/otp/verify", "", verifyBody("+94771230503", "CUSTOMER"))
	access := session["access_token"].(string)
	a.call(t, http.MethodPatch, "/v1/me", access, map[string]string{"full_name": "Amali Jayasuriya"})
	if code, body := a.call(t, http.MethodGet, "/v1/driver/onboarding", access, nil); code != 403 || body["code"] != "forbidden" {
		t.Fatalf("customer: %d %v", code, body)
	}
}
