// Package servicetest provides an in-memory reviews repository for tests. Like the database, it
// allows one rating per booking and rater.
package servicetest

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/reviews/internal/repository"
)

// Repository is an in-memory reviews repository.
type Repository struct {
	mu      sync.Mutex
	ratings []repository.Rating
}

// NewRepository returns an empty repository.
func NewRepository() *Repository { return &Repository{} }

func (r *Repository) CreateRating(_ context.Context, n repository.Rating) (repository.Rating, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, x := range r.ratings {
		if x.BookingID == n.BookingID && x.RaterID == n.RaterID {
			return repository.Rating{}, repository.ErrDuplicate
		}
	}
	n.ID, n.CreatedAt = uuid.New(), time.Now()
	r.ratings = append(r.ratings, n)
	return n, nil
}

func (r *Repository) Rating(_ context.Context, bookingID, raterID uuid.UUID) (repository.Rating, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, x := range r.ratings {
		if x.BookingID == bookingID && x.RaterID == raterID {
			return x, nil
		}
	}
	return repository.Rating{}, repository.ErrNotFound
}

func (r *Repository) Average(_ context.Context, ratee uuid.UUID, role string) (*float64, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sum, n := 0, 0
	for _, x := range r.ratings {
		if x.RateeID == ratee && x.RateeRole == role {
			sum, n = sum+x.Stars, n+1
		}
	}
	if n == 0 {
		return nil, 0, nil
	}
	avg := math.Round(float64(sum)/float64(n)*100) / 100
	return &avg, n, nil
}

func (r *Repository) Emit(context.Context, string, uuid.UUID, string, any) error { return nil }

func (r *Repository) Anonymise(_ context.Context, userID uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.ratings {
		if r.ratings[i].RaterID == userID {
			r.ratings[i].Comment = nil
		}
	}
	return nil
}
