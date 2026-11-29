// Package audit records who did what in platform.audit_log: every staff write, and reads of
// personal documents. An entry joins the caller's transaction, so the action and its record
// commit together. The actor, request id and trace id come from the request (db.Pool.InTx sets
// them); the roles from the signed-in principal.
package audit

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Entry is one audited action. Before and After are small summaries without personal data.
type Entry struct {
	Action     string // kyc.document.approve, driver.suspend, payout.approve, ...
	TargetType string // DRIVER, VEHICLE, DRIVER_DOCUMENT, FILE, ... (the contract's subject_type)
	TargetID   string
	Reason     *string
	Before     any
	After      any
}

// Recorder writes audit entries.
type Recorder interface {
	Record(ctx context.Context, e Entry) error
}

// Log writes to platform.audit_log.
type Log struct{ pool *pgxpool.Pool }

// New returns the audit log of a database.
func New(pool *pgxpool.Pool) *Log { return &Log{pool: pool} }

func jsonOrNil(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	return json.Marshal(v)
}

// Record writes an entry; run it in the transaction of the action it records.
func (l *Log) Record(ctx context.Context, e Entry) error {
	before, err := jsonOrNil(e.Before)
	if err != nil {
		return err
	}
	after, err := jsonOrNil(e.After)
	if err != nil {
		return err
	}
	roles := []string{}
	if p, ok := reqctx.PrincipalFrom(ctx); ok && p.Roles != nil {
		roles = p.Roles
	}
	_, err = db.Q(ctx, l.pool).Exec(ctx, `
		INSERT INTO platform.audit_log (actor_roles, action, target_type, target_id, reason, before_data, after_data)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, roles, e.Action, e.TargetType, e.TargetID, e.Reason, before, after)
	return err
}

// Memory keeps entries in process (tests).
type Memory struct {
	mu      sync.Mutex
	Entries []Recorded
}

// Recorded is an entry with who made it, when, and its place in the log.
type Recorded struct {
	Entry
	ID        int64
	At        time.Time
	ActorID   string
	ActorKind string
	RequestID string
}

// Record keeps the entry with the request's actor and request id.
func (m *Memory) Record(ctx context.Context, e Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := Recorded{Entry: e, ID: int64(len(m.Entries) + 1), At: time.Now(), ActorKind: actorKind(ctx), RequestID: reqctx.RequestID(ctx)}
	if p, ok := reqctx.PrincipalFrom(ctx); ok {
		r.ActorID = p.UserID.String()
	}
	m.Entries = append(m.Entries, r)
	return nil
}

// Find returns the entries with the action (tests).
func (m *Memory) Find(action string) []Recorded {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Recorded
	for _, e := range m.Entries {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}
