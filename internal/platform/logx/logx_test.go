package logx

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

func TestRequestIdsAreAddedToEveryRecord(t *testing.T) {
	var buf bytes.Buffer
	log := New(slog.LevelInfo, "json", &buf).With("module", "trips")

	uid := uuid.New()
	ctx := reqctx.WithRequestID(context.Background(), "req-42")
	ctx = reqctx.WithTraceID(ctx, "trace-7")
	ctx = reqctx.WithPrincipal(ctx, reqctx.Principal{UserID: uid})
	log.InfoContext(ctx, "booking confirmed", "booking_id", "b-1")

	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"request_id": "req-42", "trace_id": "trace-7", "user_id": uid.String(), "module": "trips", "booking_id": "b-1"} {
		if rec[k] != want {
			t.Errorf("%s = %v, want %s", k, rec[k], want)
		}
	}
}

func TestNoRequestNoIds(t *testing.T) {
	var buf bytes.Buffer
	New(slog.LevelInfo, "json", &buf).Info("started")
	if bytes.Contains(buf.Bytes(), []byte("request_id")) {
		t.Fatalf("unexpected request_id: %s", buf.String())
	}
}
