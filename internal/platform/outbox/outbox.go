// Package outbox relays transactional outbox events to their consumers (ADR 0008). Modules write
// events in the same transaction as their change (platform.outbox_events); the relay, a background
// job, hands each unpublished event to every consumer in its own transaction, where the consumer
// claims it in platform.processed_events and writes its result, so an event is applied once per
// consumer. When Pub/Sub arrives the relay publishes instead and consumers subscribe.
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Event is one outbox event. Payloads carry ids only, never personal data.
type Event struct {
	ID            uuid.UUID
	Module        string
	AggregateType string
	AggregateID   uuid.UUID
	Type          string // booking.confirmed
	Payload       json.RawMessage
	OccurredAt    time.Time
}

// Decode reads the payload into v.
func (e Event) Decode(v any) error {
	if err := json.Unmarshal(e.Payload, v); err != nil {
		return fmt.Errorf("outbox: %s %s: %w", e.Type, e.ID, err)
	}
	return nil
}

// Consumer handles events. Handle runs in the relay's transaction (reach it through db.Q) and must
// ignore event types it doesn't know.
type Consumer interface {
	Name() string // such as activity.feed_projector; the de-duplication key
	Handle(ctx context.Context, e Event) error
}

// Store is where the relay reads and marks events.
type Store interface {
	// Pending returns unpublished events with fewer than maxAttempts failures, oldest first.
	Pending(ctx context.Context, maxAttempts, limit int) ([]Event, error)
	// Claim records that the consumer handled the event; false when it already had.
	Claim(ctx context.Context, consumer string, eventID uuid.UUID) (bool, error)
	MarkPublished(ctx context.Context, eventID uuid.UUID) error
	// MarkFailed counts a failed attempt with a short reason (no personal data).
	MarkFailed(ctx context.Context, eventID uuid.UUID, reason string) error
}

// MaxAttempts is how often an event is tried before it is left for investigation.
const MaxAttempts = 10

// Relay hands events to consumers.
type Relay struct {
	tx        db.Transactor
	store     Store
	consumers []Consumer
	log       *slog.Logger
	batch     int
}

// NewRelay returns a relay over the store.
func NewRelay(tx db.Transactor, store Store, log *slog.Logger, consumers ...Consumer) *Relay {
	return &Relay{tx: tx, store: store, consumers: consumers, log: log, batch: 200}
}

// Run relays one batch of events: each in its own transaction, so one failing event doesn't hold
// up the others (JOB-02).
func (r *Relay) Run(ctx context.Context) error {
	events, err := r.store.Pending(ctx, MaxAttempts, r.batch)
	if err != nil {
		return err
	}
	for _, e := range events {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.tx.InTx(ctx, func(ctx context.Context) error { return r.deliver(ctx, e) }); err != nil {
			r.fail(ctx, e, err)
		}
	}
	return nil
}

func (r *Relay) deliver(ctx context.Context, e Event) error {
	for _, c := range r.consumers {
		first, err := r.store.Claim(ctx, c.Name(), e.ID)
		if err != nil {
			return err
		}
		if !first {
			continue
		}
		if err := c.Handle(ctx, e); err != nil {
			return &consumerError{consumer: c.Name(), err: err}
		}
	}
	return r.store.MarkPublished(ctx, e.ID)
}

type consumerError struct {
	consumer string
	err      error
}

func (e *consumerError) Error() string { return e.consumer + ": " + e.err.Error() }
func (e *consumerError) Unwrap() error { return e.err }

func (r *Relay) fail(ctx context.Context, e Event, err error) {
	reason := "relay failed"
	var ce *consumerError
	if errors.As(err, &ce) {
		reason = ce.consumer + " failed" // the error text may quote data; it goes to the log only
	}
	r.log.ErrorContext(ctx, "outbox event not delivered", "event_id", e.ID, "event_type", e.Type, "error", err)
	if err := r.tx.InTx(ctx, func(ctx context.Context) error { return r.store.MarkFailed(ctx, e.ID, reason) }); err != nil {
		r.log.ErrorContext(ctx, "outbox failure not recorded", "event_id", e.ID, "error", err)
	}
}
