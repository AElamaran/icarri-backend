package db

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

func TestSettingsFromRequest(t *testing.T) {
	uid := uuid.New()
	ctx := reqctx.WithRequestID(context.Background(), "req-1")
	ctx = reqctx.WithTraceID(ctx, "trace-1")
	ctx = reqctx.WithPrincipal(ctx, reqctx.Principal{UserID: uid, Audience: reqctx.AudienceApp})
	ctx = reqctx.WithActorKind(ctx, "DRIVER")
	ctx = reqctx.WithReason(ctx, "Vehicle breakdown.")

	got := SettingsFrom(ctx)
	want := Settings{ActorUserID: uid.String(), ActorKind: "DRIVER", RequestID: "req-1", TraceID: "trace-1", ChangeReason: "Vehicle breakdown."}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestSettingsActorKindDefaults(t *testing.T) {
	if k := SettingsFrom(context.Background()).ActorKind; k != "SYSTEM" {
		t.Errorf("no principal: %s", k)
	}
	staff := reqctx.WithPrincipal(context.Background(), reqctx.Principal{UserID: uuid.New(), Audience: reqctx.AudienceAdmin})
	if k := SettingsFrom(staff).ActorKind; k != "STAFF" {
		t.Errorf("staff: %s", k)
	}
	user := reqctx.WithPrincipal(context.Background(), reqctx.Principal{UserID: uuid.New(), Audience: reqctx.AudienceApp})
	if k := SettingsFrom(user).ActorKind; k != "CUSTOMER" {
		t.Errorf("user: %s", k)
	}
}

func TestConstraintError(t *testing.T) {
	err := fmt.Errorf("insert: %w", &pgconn.PgError{Code: CodeUniqueViolation, ConstraintName: "bookings_idempotency_key"})
	if name, ok := ConstraintError(err, CodeUniqueViolation); !ok || name != "bookings_idempotency_key" {
		t.Fatalf("got %q %v", name, ok)
	}
	if _, ok := ConstraintError(err, CodeExclusionViolation); ok {
		t.Fatal("wrong code matched")
	}
	if _, ok := ConstraintError(fmt.Errorf("plain"), CodeUniqueViolation); ok {
		t.Fatal("non-pg error matched")
	}
}
