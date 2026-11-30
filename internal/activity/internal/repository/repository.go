// Package repository is the activity module's database access: the Recent Activity read model.
// Only the activity module can import it. Every query is parameterised (ADR 0007).
package repository

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Repository implements the activity service's storage on PostgreSQL.
type Repository struct{ pool *pgxpool.Pool }

// New returns a Repository.
func New(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

// Item is one line of Recent Activity.
type Item struct {
	ID          uuid.UUID
	Type        string
	TitleKey    string
	TitleParams map[string]string
	SubjectType string
	SubjectID   uuid.UUID
	Action      *string
	OccurredAt  time.Time
}

// Cursor is the position after the last item of a page.
type Cursor struct {
	At time.Time
	ID uuid.UUID
}

// Items returns the user's items newest first, after the cursor (nil for the first page).
func (r *Repository) Items(ctx context.Context, userID uuid.UUID, after *Cursor, limit int) ([]Item, error) {
	var at *time.Time
	var id *uuid.UUID
	if after != nil {
		at, id = &after.At, &after.ID
	}
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT id, item_type, title_key, title_params, subject_type, subject_id, action_kind, occurred_at
		  FROM activity.feed_items
		 WHERE user_id = $1 AND dismissed_at IS NULL
		   AND ($2::timestamptz IS NULL OR (occurred_at, id) < ($2, $3::uuid))
		 ORDER BY occurred_at DESC, id DESC
		 LIMIT $4`, userID, at, id, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Item, error) {
		var it Item
		return it, r.Scan(&it.ID, &it.Type, &it.TitleKey, &it.TitleParams, &it.SubjectType, &it.SubjectID, &it.Action, &it.OccurredAt)
	})
}

// AddItem adds an item built from an outbox event; the same event adds at most one item per user.
func (r *Repository) AddItem(ctx context.Context, userID, sourceEventID uuid.UUID, it Item) error {
	params, err := json.Marshal(it.TitleParams)
	if err != nil {
		return err
	}
	_, err = db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO activity.feed_items (user_id, source_event_id, item_type, title_key, title_params, subject_type, subject_id, action_kind, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (user_id, source_event_id) DO NOTHING`,
		userID, sourceEventID, it.Type, it.TitleKey, params, it.SubjectType, it.SubjectID, it.Action, it.OccurredAt)
	return err
}

// Anonymise deletes the user's Recent Activity (derived data).
func (r *Repository) Anonymise(ctx context.Context, userID uuid.UUID) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `DELETE FROM activity.feed_items WHERE user_id = $1`, userID)
	return err
}
