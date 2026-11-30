package outbox

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Retention of relayed rows (docs/database/README.md).
const (
	KeepPublished = 7 * 24 * time.Hour
	KeepProcessed = 14 * 24 * time.Hour
)

// PGStore is the Core API's outbox on PostgreSQL. The relay's job lock makes it the only reader,
// so Pending takes no row locks.
type PGStore struct{ pool *pgxpool.Pool }

// NewPGStore returns a store on the pool.
func NewPGStore(pool *pgxpool.Pool) *PGStore { return &PGStore{pool: pool} }

// Pending implements Store.
func (s *PGStore) Pending(ctx context.Context, maxAttempts, limit int) ([]Event, error) {
	rows, err := db.Q(ctx, s.pool).Query(ctx, `
		SELECT id, module, aggregate_type, aggregate_id, event_type, payload, occurred_at
		  FROM platform.outbox_events
		 WHERE published_at IS NULL AND publish_attempts < $1
		 ORDER BY occurred_at, id
		 LIMIT $2`, maxAttempts, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Event, error) {
		var e Event
		err := row.Scan(&e.ID, &e.Module, &e.AggregateType, &e.AggregateID, &e.Type, &e.Payload, &e.OccurredAt)
		return e, err
	})
}

// Claim implements Store.
func (s *PGStore) Claim(ctx context.Context, consumer string, eventID uuid.UUID) (bool, error) {
	tag, err := db.Q(ctx, s.pool).Exec(ctx, `
		INSERT INTO platform.processed_events (consumer, event_id) VALUES ($1, $2)
		ON CONFLICT (consumer, event_id) DO NOTHING`, consumer, eventID)
	return tag.RowsAffected() == 1, err
}

// MarkPublished implements Store.
func (s *PGStore) MarkPublished(ctx context.Context, eventID uuid.UUID) error {
	_, err := db.Q(ctx, s.pool).Exec(ctx, `
		UPDATE platform.outbox_events SET published_at = now() WHERE id = $1 AND published_at IS NULL`, eventID)
	return err
}

// MarkFailed implements Store.
func (s *PGStore) MarkFailed(ctx context.Context, eventID uuid.UUID, reason string) error {
	_, err := db.Q(ctx, s.pool).Exec(ctx, `
		UPDATE platform.outbox_events SET publish_attempts = publish_attempts + 1, last_error = $2 WHERE id = $1`, eventID, reason)
	return err
}

// Purge deletes published events and processed-event records past their retention, in batches,
// and reports how many rows went.
func (s *PGStore) Purge(ctx context.Context, now time.Time, batch int) (int64, error) {
	q := db.Q(ctx, s.pool)
	a, err := q.Exec(ctx, `
		DELETE FROM platform.outbox_events WHERE id IN (
			SELECT id FROM platform.outbox_events WHERE published_at < $1 LIMIT $2)`, now.Add(-KeepPublished), batch)
	if err != nil {
		return 0, err
	}
	b, err := q.Exec(ctx, `
		DELETE FROM platform.processed_events WHERE (consumer, event_id) IN (
			SELECT consumer, event_id FROM platform.processed_events WHERE processed_at < $1 LIMIT $2)`, now.Add(-KeepProcessed), batch)
	return a.RowsAffected() + b.RowsAffected(), err
}

// Memory is an in-memory outbox shared by the in-memory module repositories (tests). Modules add
// events with Add; the relay reads them through Store.
type Memory struct {
	mu        sync.Mutex
	events    []*memEvent
	processed map[string]bool
	tentative map[uuid.UUID][]string // claims of the event being delivered, kept when it is published
}

type memEvent struct {
	Event
	published bool
	attempts  int
	lastError string
}

// Add stores an event as a module's Emit would.
func (m *Memory) Add(module, aggregateType string, aggregateID uuid.UUID, eventType string, payload []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, &memEvent{Event: Event{ID: uuid.New(), Module: module, AggregateType: aggregateType,
		AggregateID: aggregateID, Type: eventType, Payload: slices.Clone(payload), OccurredAt: time.Now()}})
}

// Unpublished returns the types of the events not yet published, oldest first.
func (m *Memory) Unpublished() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, e := range m.events {
		if !e.published {
			out = append(out, e.Type)
		}
	}
	return out
}

// Pending implements Store.
func (m *Memory) Pending(_ context.Context, maxAttempts, limit int) ([]Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Event
	for _, e := range m.events {
		if !e.published && e.attempts < maxAttempts && len(out) < limit {
			out = append(out, e.Event)
		}
	}
	return out, nil
}

// Claim implements Store. A claim counts once the event is published; a failed delivery drops it,
// as the database's rolled-back transaction would.
func (m *Memory) Claim(_ context.Context, consumer string, eventID uuid.UUID) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.processed == nil {
		m.processed, m.tentative = map[string]bool{}, map[uuid.UUID][]string{}
	}
	if m.processed[consumer+"|"+eventID.String()] || slices.Contains(m.tentative[eventID], consumer) {
		return false, nil
	}
	m.tentative[eventID] = append(m.tentative[eventID], consumer)
	return true, nil
}

func (m *Memory) find(id uuid.UUID) *memEvent {
	for _, e := range m.events {
		if e.ID == id {
			return e
		}
	}
	return nil
}

// MarkPublished implements Store.
func (m *Memory) MarkPublished(_ context.Context, eventID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.find(eventID); e != nil {
		e.published = true
	}
	for _, c := range m.tentative[eventID] {
		m.processed[c+"|"+eventID.String()] = true
	}
	delete(m.tentative, eventID)
	return nil
}

// MarkFailed implements Store.
func (m *Memory) MarkFailed(_ context.Context, eventID uuid.UUID, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.find(eventID); e != nil {
		e.attempts++
		e.lastError = reason
	}
	delete(m.tentative, eventID)
	return nil
}

// Attempts returns an event's failed attempts and last error (tests).
func (m *Memory) Attempts(eventID uuid.UUID) (int, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.find(eventID); e != nil {
		return e.attempts, e.lastError
	}
	return 0, ""
}
