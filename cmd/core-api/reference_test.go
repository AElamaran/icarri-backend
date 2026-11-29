package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestReferenceData walks super-admin edits of places and vehicle types over HTTP: only
// role.grant may edit, a place can't be put inside itself, and what is taken out of service
// disappears from the apps' lists.
func TestReferenceData(t *testing.T) {
	a := newApp(t)
	super, _ := a.staff(t, "+94771260691", "Sam Super", "SUPER_ADMIN")
	admin, _ := a.staff(t, "+94771260692", "Ama Admin", "ADMIN")

	if code, _ := a.call(t, http.MethodGet, "/v1/admin/places", admin, nil); code != 403 {
		t.Fatalf("admin without role.grant: %d", code)
	}
	code, places := a.call(t, http.MethodGet, "/v1/admin/places?query=colombo", super, nil)
	if code != 200 || len(places["items"].([]any)) != 2 {
		t.Fatalf("places: %d %v", code, places)
	}

	peradeniya := map[string]any{"name": "Peradeniya", "kind": "TOWN", "slug": "peradeniya", "parent_id": 41, "lat": 7.2667, "lng": 80.5958}
	code, p := a.call(t, http.MethodPost, "/v1/admin/places", super, peradeniya)
	if code != 201 || p["parent_name"] != "Kandy" || p["is_active"] != true || p["slug"] != "peradeniya" {
		t.Fatalf("create: %d %v", code, p)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/admin/places", super, peradeniya); code != 409 {
		t.Fatalf("same slug: %d %v", code, body)
	}
	id := fmt.Sprint(p["id"])
	path := "/v1/admin/places/" + id

	// Kandy can't move inside Peradeniya, which is inside Kandy.
	if code, body := a.call(t, http.MethodPatch, "/v1/admin/places/41", super, map[string]any{"parent_id": p["id"]}); code != 409 {
		t.Fatalf("a loop: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodPatch, path, super, map[string]any{"lat": 7.27}); code != 422 {
		t.Fatalf("lat alone: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodPatch, path, super, map[string]any{"name_si": "පේරාදෙණිය", "parent_id": nil}); code != 200 ||
		body["name_si"] != "පේරාදෙණිය" || body["parent_id"] != nil || body["name"] != "Peradeniya" {
		t.Fatalf("edit: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/ref/places?query=pera", "", nil); code != 200 || len(body["items"].([]any)) != 1 {
		t.Fatalf("search finds it: %d %v", code, body)
	}
	a.call(t, http.MethodPatch, path, super, map[string]any{"is_active": false})
	if code, body := a.call(t, http.MethodGet, "/v1/ref/places?query=pera", "", nil); code != 200 || len(body["items"].([]any)) != 0 {
		t.Fatalf("an inactive place is hidden: %d %v", code, body)
	}
	if code, _ := a.call(t, http.MethodPatch, "/v1/admin/places/9999", super, map[string]any{"popularity_rank": 3}); code != 404 {
		t.Fatalf("unknown place: %d", code)
	}

	// Vehicle types: capacities stay consistent; an inactive type leaves the apps' list.
	code, types := a.call(t, http.MethodGet, "/v1/admin/vehicle-types", super, nil)
	if code != 200 || len(types["items"].([]any)) != 5 {
		t.Fatalf("vehicle types: %d %v", code, types)
	}
	if code, body := a.call(t, http.MethodPatch, "/v1/admin/vehicle-types/VAN", super, map[string]any{"default_capacity": 20}); code != 422 {
		t.Fatalf("default above max: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodPatch, "/v1/admin/vehicle-types/BUS", super, map[string]any{"is_active": false, "sort_order": 9}); code != 200 ||
		body["is_active"] != false || body["sort_order"] != float64(9) || body["seat_selection"] != true {
		t.Fatalf("deactivate: %d %v", code, body)
	}
	if code, body := a.call(t, http.MethodGet, "/v1/ref/vehicle-types", "", nil); code != 200 || len(body["items"].([]any)) != 4 {
		t.Fatalf("apps' list: %d %v", code, body)
	}
	if n := len(a.audit.Find("place.update")); n != 2 { // the refused edits are not recorded
		t.Fatalf("place edits audited: %d", n)
	}
}

// TestAuditLog checks the merged audit view: Core API and Payments entries in one newest-first
// list, filters, names, and pages that neither skip nor repeat.
func TestAuditLog(t *testing.T) {
	a := newApp(t)
	super, superID := a.staff(t, "+94771260791", "Sam Super", "SUPER_ADMIN")
	finance, financeID := a.staff(t, "+94771260792", "Fara One", "FINANCE")
	support, _ := a.staff(t, "+94771260793", "Sita Support", "SUPPORT")

	// Core entries (places) and Payments entries (commission rules), interleaved in time.
	for i := range 3 {
		a.call(t, http.MethodPost, "/v1/admin/places", super, map[string]any{"name": fmt.Sprintf("Town %d", i), "kind": "TOWN",
			"slug": fmt.Sprintf("town-%d", i), "lat": 7.0, "lng": 80.0})
		from := time.Now().Add(time.Duration(24*(i+1)) * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
		if code, body := a.call(t, http.MethodPost, "/v1/admin/commission-rules", finance, map[string]any{
			"service_type": "PARCEL", "rate_bps": 1000 + i, "effective_from": from}); code != 201 {
			t.Fatalf("schedule: %d %v", code, body)
		}
	}

	if code, _ := a.call(t, http.MethodGet, "/v1/admin/audit-log", support, nil); code != 403 {
		t.Fatalf("support without audit.view: %d", code)
	}
	code, log := a.call(t, http.MethodGet, "/v1/admin/audit-log", finance, nil)
	if code != 200 || len(log["items"].([]any)) != 6 {
		t.Fatalf("audit log: %d %v", code, log)
	}
	// Newest first (entries can share an instant on a coarse clock), from both databases.
	var schedule map[string]any
	last := ""
	for _, it := range log["items"].([]any) {
		e := it.(map[string]any)
		if at := e["occurred_at"].(string); last != "" && at > last {
			t.Fatalf("not newest first: %s after %s", at, last)
		} else {
			last = at
		}
		if e["action"] == "commission_rule.schedule" && schedule == nil {
			schedule = e
		}
	}
	if schedule == nil || schedule["subject_type"] != "COMMISSION_RULE" {
		t.Fatalf("no Payments entry: %v", log)
	}
	if actor := schedule["actor"].(map[string]any); actor["kind"] != "STAFF" || actor["user_id"] != financeID || actor["display_name"] != "Fara One" {
		t.Fatalf("actor: %v", actor)
	}

	for q, want := range map[string]int{
		"subject_type=PLACE": 3, "actor_user_id=" + superID: 3, "action=commission_rule.schedule": 3,
		"from=" + time.Now().Add(time.Hour).UTC().Format(time.RFC3339): 0,
	} {
		if code, body := a.call(t, http.MethodGet, "/v1/admin/audit-log?"+q, super, nil); code != 200 || len(body["items"].([]any)) != want {
			t.Fatalf("%s: %d %v", q, code, body)
		}
	}
	now := time.Now().UTC()
	bad := "/v1/admin/audit-log?from=" + now.Format(time.RFC3339) + "&to=" + now.Add(-time.Hour).Format(time.RFC3339)
	if code, _ := a.call(t, http.MethodGet, bad, super, nil); code != 422 {
		t.Fatalf("to before from: %d", code)
	}

	// One entry per page: all six, newest first, each once.
	seen, cursor := map[string]bool{}, ""
	last = ""
	for page := 0; page < 10; page++ {
		path := "/v1/admin/audit-log?limit=1"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		_, body := a.call(t, http.MethodGet, path, super, nil)
		for _, it := range body["items"].([]any) {
			e := it.(map[string]any)
			at := e["occurred_at"].(string)
			if seen[e["id"].(string)] || (last != "" && strings.Compare(at, last) > 0) {
				t.Fatalf("page %d repeats or goes back in time: %v", page, e)
			}
			seen[e["id"].(string)], last = true, at
		}
		next, _ := body["next_cursor"].(string)
		if next == "" {
			break
		}
		cursor = next
	}
	if len(seen) != 6 {
		t.Fatalf("pages covered %d entries", len(seen))
	}
}
