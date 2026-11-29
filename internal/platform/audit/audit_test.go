package audit_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// TestLogAgainstPostgres writes an entry as msr_core_app inside a request's transaction and reads
// back who, what, why and the request id, which the database fills in from the request settings.
func TestLogAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	staff, target := uuid.New(), uuid.NewString()
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{UserID: staff, Audience: reqctx.AudienceAdmin, Roles: []string{"ADMIN"}})
	ctx = reqctx.WithActorKind(reqctx.WithRequestID(ctx, "req-audit-1"), "STAFF")
	reason := "Licence photo is blurred"
	err := db.Pool{Pool: pool}.InTx(ctx, func(ctx context.Context) error {
		return audit.New(pool).Record(ctx, audit.Entry{Action: "driver.reject", TargetType: "DRIVER", TargetID: target, Reason: &reason,
			Before: map[string]string{"status": "PENDING_REVIEW"}, After: map[string]string{"status": "REJECTED"}})
	})
	if err != nil {
		t.Fatal(err)
	}
	var actor uuid.UUID
	var kind, requestID, gotReason, before string
	var roles []string
	err = pool.QueryRow(context.Background(), `
		SELECT actor_user_id, actor_kind, actor_roles, request_id, reason, before_data->>'status'
		  FROM platform.audit_log WHERE action = 'driver.reject' AND target_id = $1`, target).Scan(&actor, &kind, &roles, &requestID, &gotReason, &before)
	if err != nil || actor != staff || kind != "STAFF" || len(roles) != 1 || roles[0] != "ADMIN" || requestID != "req-audit-1" ||
		gotReason != reason || before != "PENDING_REVIEW" {
		t.Fatalf("entry: %v %s %v %s %s %s %v", actor, kind, roles, requestID, gotReason, before, err)
	}

	// Read: filters, newest first, and the cursor forms the merged admin view uses.
	log := audit.New(pool)
	err = db.Pool{Pool: pool}.InTx(ctx, func(ctx context.Context) error {
		for _, action := range []string{"place.create", "place.update"} {
			if err := log.Record(ctx, audit.Entry{Action: action, TargetType: "PLACE", TargetID: "7"}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	place, driverType := "PLACE", "DRIVER"
	all, err := log.Read(ctx, audit.Filter{ActorID: &staff}, nil, 10)
	if err != nil || len(all) != 3 || all[0].ID < all[1].ID || all[0].ActorKind != "STAFF" || *all[0].RequestID != "req-audit-1" {
		t.Fatalf("all: %+v %v", all, err)
	}
	if places, _ := log.Read(ctx, audit.Filter{TargetType: &place}, nil, 10); len(places) != 2 {
		t.Fatalf("places: %+v", places)
	}
	if drivers, _ := log.Read(ctx, audit.Filter{TargetType: &driverType, TargetID: &target}, nil, 10); len(drivers) != 1 || drivers[0].Reason == nil {
		t.Fatalf("driver: %+v", drivers)
	}
	// The two place entries share their transaction's instant (now()); the driver entry is earlier.
	// An id bound pages within the instant, an inclusive cursor takes all of it, a strict one none of it.
	at := all[0].OccurredAt
	for name, c := range map[string]struct {
		cursor audit.Cursor
		want   int
	}{
		"after the newest":   {audit.Cursor{At: at, ID: all[0].ID}, 2},
		"the whole instant":  {audit.Cursor{At: at, AtInclusive: true}, 3},
		"before the instant": {audit.Cursor{At: at}, 1},
	} {
		if got, err := log.Read(ctx, audit.Filter{ActorID: &staff}, &c.cursor, 10); err != nil || len(got) != c.want {
			t.Fatalf("%s: %d %v", name, len(got), err)
		}
	}
	later := at.Add(time.Second)
	if got, _ := log.Read(ctx, audit.Filter{ActorID: &staff, From: &later}, nil, 10); len(got) != 0 {
		t.Fatalf("from later: %+v", got)
	}
}

// TestMemoryRecordsTheActor checks the in-memory recorder tests use.
func TestMemoryRecordsTheActor(t *testing.T) {
	staff := uuid.New()
	ctx := reqctx.WithRequestID(reqctx.WithPrincipal(context.Background(), reqctx.Principal{UserID: staff}), "req-1")
	m := &audit.Memory{}
	if err := m.Record(ctx, audit.Entry{Action: "user.suspend", TargetType: "USER", TargetID: "u1"}); err != nil {
		t.Fatal(err)
	}
	if e := m.Find("user.suspend"); len(e) != 1 || e[0].ActorID != staff.String() || e[0].RequestID != "req-1" || len(m.Find("other")) != 0 {
		t.Fatalf("entries: %+v", m.Entries)
	}
}
