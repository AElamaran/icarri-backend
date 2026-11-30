package repository_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/activity/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
)

// TestRepositoryAgainstPostgres pages Recent Activity on a real database as msr_core_app.
func TestRepositoryAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	ctx := context.Background()
	user := uuid.New()
	start := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	for i := range 3 {
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity.feed_items (user_id, source_event_id, item_type, title_key, title_params, subject_type, subject_id, action_kind, occurred_at)
			VALUES ($1, $2, 'BOOKING_CONFIRMED', 'activity.booking_confirmed', '{"from": "Colombo", "to": "Kandy"}', 'BOOKING', $3, 'TRACK', $4)`,
			user, uuid.New(), uuid.New(), start.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	first, err := repo.Items(ctx, user, nil, 2)
	if err != nil || len(first) != 2 || !first[0].OccurredAt.After(first[1].OccurredAt) || first[0].TitleParams["to"] != "Kandy" ||
		first[0].Action == nil || *first[0].Action != "TRACK" {
		t.Fatalf("first page: %+v %v", first, err)
	}
	rest, err := repo.Items(ctx, user, &repository.Cursor{At: first[1].OccurredAt, ID: first[1].ID}, 2)
	if err != nil || len(rest) != 1 || !rest[0].OccurredAt.Equal(start) {
		t.Fatalf("second page: %+v %v", rest, err)
	}
	if none, _ := repo.Items(ctx, uuid.New(), nil, 10); len(none) != 0 {
		t.Fatalf("someone else's feed: %+v", none)
	}

	// The projector adds an item per user and event, once.
	reader, event := uuid.New(), uuid.New()
	track := "TRACK"
	item := repository.Item{Type: "BOOKING_CONFIRMED", TitleKey: "activity.booking_confirmed", TitleParams: map[string]string{"from": "Colombo"},
		SubjectType: "BOOKING", SubjectID: uuid.New(), Action: &track, OccurredAt: start}
	for i := 0; i < 2; i++ {
		if err := repo.AddItem(ctx, reader, event, item); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := repo.Items(ctx, reader, nil, 10); err != nil || len(got) != 1 || got[0].TitleParams["from"] != "Colombo" || *got[0].Action != "TRACK" {
		t.Fatalf("added once: %+v %v", got, err)
	}
}
