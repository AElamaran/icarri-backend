// Package servicetest provides an in-memory Recent Activity store for tests.
package servicetest

import (
	"context"
	"sort"
	"sync"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/activity/internal/repository"
)

// Repository is an in-memory feed.
type Repository struct {
	mu      sync.Mutex
	items   map[uuid.UUID][]repository.Item
	sources map[string]bool // user|event, as the database's unique key
}

// NewRepository returns an empty feed.
func NewRepository() *Repository { return &Repository{items: map[uuid.UUID][]repository.Item{}} }

// Add puts an item in a user's feed, as the event projection would (tests).
func (r *Repository) Add(userID uuid.UUID, it repository.Item) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if it.ID == uuid.Nil {
		it.ID = uuid.New()
	}
	r.items[userID] = append(r.items[userID], it)
}

// Item is one line of Recent Activity.
type Item = repository.Item

func (r *Repository) Items(_ context.Context, userID uuid.UUID, after *repository.Cursor, limit int) ([]repository.Item, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	all := append([]repository.Item(nil), r.items[userID]...)
	sort.Slice(all, func(i, j int) bool {
		if !all[i].OccurredAt.Equal(all[j].OccurredAt) {
			return all[i].OccurredAt.After(all[j].OccurredAt)
		}
		return all[i].ID.String() > all[j].ID.String()
	})
	var out []repository.Item
	for _, it := range all {
		if after != nil && !(it.OccurredAt.Before(after.At) || (it.OccurredAt.Equal(after.At) && it.ID.String() < after.ID.String())) {
			continue
		}
		if len(out) < limit {
			out = append(out, it)
		}
	}
	return out, nil
}

func (r *Repository) AddItem(_ context.Context, userID, sourceEventID uuid.UUID, it repository.Item) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sources == nil {
		r.sources = map[string]bool{}
	}
	k := userID.String() + "|" + sourceEventID.String()
	if r.sources[k] {
		return nil
	}
	r.sources[k] = true
	it.ID = uuid.New()
	r.items[userID] = append(r.items[userID], it)
	return nil
}

func (r *Repository) Anonymise(_ context.Context, userID uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.items, userID)
	return nil
}
