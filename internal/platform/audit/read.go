package audit

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Stored is an entry as the audit log keeps it.
type Stored struct {
	ID         int64
	OccurredAt time.Time
	ActorID    *uuid.UUID // nil for the system
	ActorKind  string     // CUSTOMER, DRIVER, STAFF or SYSTEM
	Action     string
	TargetType string
	TargetID   string
	Reason     *string
	RequestID  *string
}

// Filter narrows a read; nil fields match everything. From and To bound occurred_at, [From, To).
type Filter struct {
	ActorID                      *uuid.UUID
	Action, TargetType, TargetID *string
	From, To                     *time.Time
}

// Cursor reads entries before a point, newest first: before At, or at At with an id below ID.
// AtInclusive takes every entry at At (used when merging logs of two databases).
type Cursor struct {
	At          time.Time
	ID          int64
	AtInclusive bool
}

// Reader reads audit entries, newest first.
type Reader interface {
	Read(ctx context.Context, f Filter, before *Cursor, limit int) ([]Stored, error)
}

// Store writes and reads audit entries.
type Store interface {
	Recorder
	Reader
}

// Read reads platform.audit_log, newest first.
func (l *Log) Read(ctx context.Context, f Filter, before *Cursor, limit int) ([]Stored, error) {
	var at *time.Time
	var id int64
	inclusive := false
	if before != nil {
		at, id, inclusive = &before.At, before.ID, before.AtInclusive
	}
	rows, err := db.Q(ctx, l.pool).Query(ctx, `
		SELECT id, occurred_at, actor_user_id, actor_kind, action, target_type, target_id, reason, request_id
		  FROM platform.audit_log
		 WHERE ($1::uuid IS NULL OR actor_user_id = $1) AND ($2::text IS NULL OR action = $2)
		   AND ($3::text IS NULL OR target_type = $3) AND ($4::text IS NULL OR target_id = $4)
		   AND ($5::timestamptz IS NULL OR occurred_at >= $5) AND ($6::timestamptz IS NULL OR occurred_at < $6)
		   AND ($7::timestamptz IS NULL OR occurred_at < $7 OR (occurred_at = $7 AND ($8 OR id < $9)))
		 ORDER BY occurred_at DESC, id DESC
		 LIMIT $10`, f.ActorID, f.Action, f.TargetType, f.TargetID, f.From, f.To, at, inclusive, id, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Stored, error) {
		var s Stored
		return s, r.Scan(&s.ID, &s.OccurredAt, &s.ActorID, &s.ActorKind, &s.Action, &s.TargetType, &s.TargetID, &s.Reason, &s.RequestID)
	})
}

func (s Stored) matches(f Filter) bool {
	eq := func(want *string, got string) bool { return want == nil || *want == got }
	return (f.ActorID == nil || s.ActorID != nil && *s.ActorID == *f.ActorID) && eq(f.Action, s.Action) &&
		eq(f.TargetType, s.TargetType) && eq(f.TargetID, s.TargetID) &&
		(f.From == nil || !s.OccurredAt.Before(*f.From)) && (f.To == nil || s.OccurredAt.Before(*f.To))
}

func (c *Cursor) admits(s Stored) bool {
	return c == nil || s.OccurredAt.Before(c.At) || s.OccurredAt.Equal(c.At) && (c.AtInclusive || s.ID < c.ID)
}

// Read reads the kept entries like Log.Read (tests).
func (m *Memory) Read(_ context.Context, f Filter, before *Cursor, limit int) ([]Stored, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Stored
	for i := len(m.Entries) - 1; i >= 0 && len(out) < limit; i-- {
		if s := m.Entries[i].stored(); s.matches(f) && before.admits(s) {
			out = append(out, s)
		}
	}
	slices.SortStableFunc(out, func(a, b Stored) int { return b.OccurredAt.Compare(a.OccurredAt) })
	return out, nil
}

func (r Recorded) stored() Stored {
	s := Stored{ID: r.ID, OccurredAt: r.At, ActorKind: r.ActorKind, Action: r.Action, TargetType: r.TargetType, TargetID: r.TargetID, Reason: r.Reason}
	if id, err := uuid.Parse(r.ActorID); err == nil {
		s.ActorID = &id
	}
	if r.RequestID != "" {
		rid := r.RequestID
		s.RequestID = &rid
	}
	return s
}

// actorKind is the kind the database would default to from the request settings.
func actorKind(ctx context.Context) string {
	if k := reqctx.ActorKind(ctx); k != "" {
		return k
	}
	return "SYSTEM"
}
