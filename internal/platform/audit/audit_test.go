package audit_test

import (
	"context"
	"testing"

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
		return audit.New(pool).Record(ctx, audit.Entry{Action: "driver.reject", TargetType: "driver", TargetID: target, Reason: &reason,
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
}

// TestMemoryRecordsTheActor checks the in-memory recorder tests use.
func TestMemoryRecordsTheActor(t *testing.T) {
	staff := uuid.New()
	ctx := reqctx.WithRequestID(reqctx.WithPrincipal(context.Background(), reqctx.Principal{UserID: staff}), "req-1")
	m := &audit.Memory{}
	if err := m.Record(ctx, audit.Entry{Action: "user.suspend", TargetType: "user", TargetID: "u1"}); err != nil {
		t.Fatal(err)
	}
	if e := m.Find("user.suspend"); len(e) != 1 || e[0].ActorID != staff.String() || e[0].RequestID != "req-1" || len(m.Find("other")) != 0 {
		t.Fatalf("entries: %+v", m.Entries)
	}
}
