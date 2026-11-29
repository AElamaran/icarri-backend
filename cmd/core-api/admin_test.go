package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
)

// staff signs a staff member in to the admin portal with the role, as the portal does; it
// returns the staff token and the staff member's id.
func (a *app) staff(t *testing.T, phone, name, role string) (string, string) {
	t.Helper()
	_, session := a.call(t, http.MethodPost, "/v1/auth/otp/verify", "", verifyBody(phone, "CUSTOMER"))
	id := session["me"].(map[string]any)["id"].(string)
	_ = a.idRepo.GrantRole(t.Context(), uuid.MustParse(id), role)
	a.call(t, http.MethodPatch, "/v1/me", session["access_token"].(string), map[string]string{"full_name": name})
	code, s := a.call(t, http.MethodPost, "/v1/admin/auth/otp/verify", "", map[string]string{"phone": phone, "code": "1234"})
	if code != 200 {
		t.Fatalf("%s sign-in: %d %v", role, code, s)
	}
	return s["access_token"].(string), id
}

// submittedDriver takes a new driver through onboarding over HTTP (NIC, licence and a car with its
// three documents) to PENDING_REVIEW; it returns the token, the driver's id and the vehicle's id.
func (a *app) submittedDriver(t *testing.T, phone, name, nic, plate string) (string, string, string) {
	t.Helper()
	token := a.newDriver(t, phone, name)
	_, me := a.call(t, http.MethodGet, "/v1/me", token, nil)
	nextYear := time.Now().AddDate(1, 0, 0).Format(time.DateOnly)
	a.addLicence(t, token, nextYear)
	if code, body := a.call(t, http.MethodPost, "/v1/driver/onboarding/documents", token, map[string]any{
		"document_type": "NIC", "document_number": nic,
		"upload_ids": []string{a.upload(t, token, "DRIVER_DOCUMENT"), a.upload(t, token, "DRIVER_DOCUMENT")},
	}); code != 201 {
		t.Fatalf("NIC: %d %v", code, body)
	}
	code, car := a.call(t, http.MethodPost, "/v1/driver/vehicles", token, map[string]any{
		"vehicle_type": "CAR", "make": "Toyota", "model": "Axio", "plate_no": plate, "passenger_capacity": 4})
	if code != 201 {
		t.Fatalf("car: %d %v", code, car)
	}
	vid := car["id"].(string)
	for _, doc := range []map[string]any{
		{"document_type": "VEHICLE_REGISTRATION", "document_number": "REG-" + plate},
		{"document_type": "REVENUE_LICENCE", "document_number": "RL-" + plate, "expires_on": nextYear},
		{"document_type": "INSURANCE", "document_number": "INS-" + plate, "expires_on": nextYear},
	} {
		doc["upload_ids"] = []string{a.upload(t, token, "VEHICLE_DOCUMENT")}
		if code, body := a.call(t, http.MethodPost, "/v1/driver/vehicles/"+vid+"/documents", token, doc); code != 201 {
			t.Fatalf("%s: %d %v", doc["document_type"], code, body)
		}
	}
	if code, body := a.call(t, http.MethodPost, "/v1/driver/vehicles/"+vid+"/submit", token, nil); code != 200 {
		t.Fatalf("vehicle submit: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/driver/onboarding/submit", token, nil); code != 200 || body["driver_status"] != "PENDING_REVIEW" {
		t.Fatalf("submit: %d %v", code, body)
	}
	return token, me["id"].(string), vid
}

func (a *app) addLicence(t *testing.T, token, expires string) {
	t.Helper()
	if code, body := a.call(t, http.MethodPost, "/v1/driver/onboarding/documents", token, map[string]any{
		"document_type": "DRIVING_LICENCE", "document_number": "B7654321", "expires_on": expires,
		"upload_ids": []string{a.upload(t, token, "DRIVER_DOCUMENT")},
	}); code != 201 {
		t.Fatalf("licence: %d %v", code, body)
	}
}

// documentsByType indexes a driver's or vehicle's documents by type, keeping the newest live one.
func documentsByType(body map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, it := range body["documents"].([]any) {
		d := it.(map[string]any)
		if _, seen := out[d["document_type"].(string)]; !seen && d["status"] != "SUPERSEDED" {
			out[d["document_type"].(string)] = d
		}
	}
	return out
}

// TestDriverReview walks staff review over HTTP: the queue, a driver's documents and files,
// approving and rejecting documents, drivers and vehicles, then suspending and reinstating, each
// written to the audit log (ADM-03 to ADM-06).
func TestDriverReview(t *testing.T) {
	a := newApp(t)
	driver, driverID, vid := a.submittedDriver(t, "+94771230601", "Kasun Perera", "199011112222", "WP CAB-4411")
	support, _ := a.staff(t, "+94771230691", "Sita Support", "SUPPORT")
	admin, adminID := a.staff(t, "+94771230692", "Ama Admin", "ADMIN")
	reason := map[string]string{"reason": "Licence photo is blurred"}

	// ADM-03: support agents don't review documents.
	if code, body := a.call(t, http.MethodPost, "/v1/admin/drivers/"+driverID+"/approve", support, nil); code != 403 || body["code"] != "forbidden" {
		t.Fatalf("ADM-03 support approves: %d %v", code, body)
	}
	if code, _ := a.call(t, http.MethodGet, "/v1/admin/drivers", support, nil); code != 403 {
		t.Fatalf("ADM-03 support lists: %d", code)
	}
	// Driver tokens never work on the admin endpoints.
	if code, _ := a.call(t, http.MethodGet, "/v1/admin/drivers", driver, nil); code != 401 {
		t.Fatalf("driver token on admin: %d", code)
	}

	// The queue shows the driver waiting; search finds them by exact phone or by name.
	code, queue := a.call(t, http.MethodGet, "/v1/admin/drivers", admin, nil)
	if code != 200 || len(queue["items"].([]any)) != 1 {
		t.Fatalf("queue: %d %v", code, queue)
	}
	if d := queue["items"].([]any)[0].(map[string]any); d["user_id"] != driverID || d["status"] != "PENDING_REVIEW" ||
		d["phone_hint"] == "" || d["submitted_at"] == nil {
		t.Fatalf("queue item: %v", d)
	}
	for _, q := range []string{"%2B94771230601", "kasun"} {
		if code, body := a.call(t, http.MethodGet, "/v1/admin/drivers?status=PENDING_REVIEW&query="+q, admin, nil); code != 200 || len(body["items"].([]any)) != 1 {
			t.Fatalf("search %s: %d %v", q, code, body)
		}
	}
	if code, body := a.call(t, http.MethodGet, "/v1/admin/drivers?query=%2B94771239999", admin, nil); code != 200 || len(body["items"].([]any)) != 0 {
		t.Fatalf("search unknown phone: %d %v", code, body)
	}

	// The driver with their documents, files and vehicle.
	code, detail := a.call(t, http.MethodGet, "/v1/admin/drivers/"+driverID, admin, nil)
	docs := documentsByType(detail)
	if code != 200 || len(docs) != 2 || len(docs["NIC"]["files"].([]any)) != 2 || len(detail["vehicles"].([]any)) != 1 {
		t.Fatalf("driver: %d %v", code, detail)
	}
	if v := detail["vehicles"].([]any)[0].(map[string]any); v["id"] != vid || v["owner_name"] != "Kasun Perera" || len(v["documents"].([]any)) != 3 {
		t.Fatalf("driver's vehicle: %v", v)
	}

	// A short-lived link to a file, never cached, and the download is audited.
	file := docs["NIC"]["files"].([]any)[0].(map[string]any)["file_id"].(string)
	req := httptest.NewRequest(http.MethodGet, "/v1/admin/files/"+file+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+admin)
	rec := httptest.NewRecorder()
	a.e.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || len(a.audit.Find("kyc.file.download")) != 1 {
		t.Fatalf("download: %d %s %s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body)
	}
	if code, _ := a.call(t, http.MethodGet, "/v1/admin/files/"+uuid.NewString()+"/download", admin, nil); code != 404 {
		t.Fatalf("unknown file: %d", code)
	}

	// ADM-04: an approved NIC but a pending licence isn't enough.
	if code, body := a.call(t, http.MethodPost, "/v1/admin/driver-documents/"+docs["NIC"]["id"].(string)+"/approve", admin, nil); code != 200 || body["status"] != "APPROVED" {
		t.Fatalf("approve NIC: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/admin/drivers/"+driverID+"/approve", admin, nil); code != 409 || body["code"] != "documents_not_approved" {
		t.Fatalf("ADM-04: %d %v", code, body)
	}

	// ADM-06: rejections need a reason.
	licence := docs["DRIVING_LICENCE"]["id"].(string)
	for _, path := range []string{"/v1/admin/driver-documents/" + licence + "/reject", "/v1/admin/drivers/" + driverID + "/reject"} {
		if code, body := a.call(t, http.MethodPost, path, admin, map[string]string{}); code != 422 || body["code"] != "validation_failed" {
			t.Fatalf("ADM-06 %s: %d %v", path, code, body)
		}
	}
	if code, body := a.call(t, http.MethodPost, "/v1/admin/driver-documents/"+licence+"/reject", admin, reason); code != 200 ||
		body["status"] != "REJECTED" || body["rejection_reason"] != reason["reason"] || body["reviewed_at"] == nil {
		t.Fatalf("reject licence: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/admin/driver-documents/"+licence+"/approve", admin, nil); code != 409 {
		t.Fatalf("approve a rejected document: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/admin/drivers/"+driverID+"/reject", admin, reason); code != 200 ||
		body["status"] != "REJECTED" || body["rejection_reason"] != reason["reason"] {
		t.Fatalf("reject driver: %d %v", code, body)
	}

	// The driver sees why, sends a new licence and submits again.
	if code, ob := a.call(t, http.MethodGet, "/v1/driver/onboarding", driver, nil); code != 200 || ob["driver_status"] != "REJECTED" || ob["can_submit"] != false {
		t.Fatalf("rejected onboarding: %d %v", code, ob)
	}
	a.addLicence(t, driver, time.Now().AddDate(2, 0, 0).Format(time.DateOnly))
	if code, body := a.call(t, http.MethodPost, "/v1/driver/onboarding/submit", driver, nil); code != 200 || body["driver_status"] != "PENDING_REVIEW" {
		t.Fatalf("resubmit: %d %v", code, body)
	}

	// ADM-05: with every document approved, the driver is approved and it is audited.
	_, detail = a.call(t, http.MethodGet, "/v1/admin/drivers/"+driverID, admin, nil)
	newLicence := documentsByType(detail)["DRIVING_LICENCE"]
	if newLicence["status"] != "PENDING" || newLicence["id"] == licence {
		t.Fatalf("new licence: %v", newLicence)
	}
	a.call(t, http.MethodPost, "/v1/admin/driver-documents/"+newLicence["id"].(string)+"/approve", admin, nil)
	code, approved := a.call(t, http.MethodPost, "/v1/admin/drivers/"+driverID+"/approve", admin, nil)
	if code != 200 || approved["status"] != "APPROVED" || approved["approved_at"] == nil || approved["rejection_reason"] != nil {
		t.Fatalf("ADM-05 approve: %d %v", code, approved)
	}
	if e := a.audit.Find("driver.approve"); len(e) != 1 || e[0].ActorID != adminID || e[0].RequestID == "" || e[0].TargetID != driverID {
		t.Fatalf("ADM-05 audit: %+v", e)
	}
	if e := a.audit.Find("driver.reject"); len(e) != 1 || e[0].Reason == nil || *e[0].Reason != reason["reason"] {
		t.Fatalf("reject audit: %+v", e)
	}

	// The vehicle: in the queue, refused until its documents are approved, then approved.
	if code, body := a.call(t, http.MethodGet, "/v1/admin/vehicles", admin, nil); code != 200 || len(body["items"].([]any)) != 1 {
		t.Fatalf("vehicle queue: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/admin/vehicles/"+vid+"/approve", admin, nil); code != 409 || body["code"] != "documents_not_approved" {
		t.Fatalf("vehicle without documents: %d %v", code, body)
	}
	code, vehicle := a.call(t, http.MethodGet, "/v1/admin/vehicles/"+vid, admin, nil)
	if code != 200 || vehicle["status"] != "PENDING_REVIEW" {
		t.Fatalf("vehicle: %d %v", code, vehicle)
	}
	for _, d := range documentsByType(vehicle) {
		if code, body := a.call(t, http.MethodPost, "/v1/admin/vehicle-documents/"+d["id"].(string)+"/approve", admin, nil); code != 200 || body["status"] != "APPROVED" {
			t.Fatalf("vehicle document: %d %v", code, body)
		}
	}
	if code, body := a.call(t, http.MethodPost, "/v1/admin/vehicles/"+vid+"/approve", admin, nil); code != 200 || body["status"] != "APPROVED" {
		t.Fatalf("approve vehicle: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/admin/vehicles", admin, nil); code != 200 || len(body["items"].([]any)) != 0 {
		t.Fatalf("vehicle queue after approval: %d %v", code, body)
	}

	// Approved, the driver goes online with the car.
	online := map[string]any{"online": true, "vehicle_id": vid, "location": map[string]float64{"lat": 6.9271, "lng": 79.8612}}
	if code, body := a.call(t, http.MethodPut, "/v1/driver/shift", driver, online); code != 200 || body["online"] != true {
		t.Fatalf("online: %d %v", code, body)
	}

	// Suspending needs a reason, takes the driver offline and closes the driver endpoints.
	if code, _ := a.call(t, http.MethodPost, "/v1/admin/drivers/"+driverID+"/suspend", admin, map[string]string{}); code != 422 {
		t.Fatalf("suspend without reason: %d", code)
	}
	code, suspended := a.call(t, http.MethodPost, "/v1/admin/drivers/"+driverID+"/suspend", admin, map[string]string{"reason": "Repeated late cancellations"})
	if code != 200 || suspended["status"] != "SUSPENDED" || suspended["suspended_reason"] != "Repeated late cancellations" {
		t.Fatalf("suspend: %d %v", code, suspended)
	}
	if code, _ := a.call(t, http.MethodGet, "/v1/driver/shift", driver, nil); code != 403 {
		t.Fatalf("suspended driver's shift: %d", code)
	}

	// Reinstated, the driver is back but offline; the first approval is kept.
	code, back := a.call(t, http.MethodPost, "/v1/admin/drivers/"+driverID+"/reinstate", admin, map[string]string{"reason": "Appeal accepted"})
	if code != 200 || back["status"] != "APPROVED" || back["approved_at"] != approved["approved_at"] || back["suspended_reason"] != nil {
		t.Fatalf("reinstate: %d %v", code, back)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/driver/shift", driver, nil); code != 200 || body["online"] != false {
		t.Fatalf("shift after reinstatement: %d %v", code, body)
	}
	for _, action := range []string{"driver.suspend", "driver.reinstate", "vehicle.approve", "kyc.document.approve", "kyc.document.reject", "vehicle.document.approve"} {
		if len(a.audit.Find(action)) == 0 {
			t.Errorf("no audit entry for %s", action)
		}
	}
	if code, _ := a.call(t, http.MethodPost, "/v1/admin/drivers/"+driverID+"/reinstate", admin, map[string]string{"reason": "Again"}); code != 409 {
		t.Fatalf("reinstate an approved driver: %d", code)
	}
}
