package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/chat/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
)

// TestRepositoryAgainstPostgres runs every chat query on a real database as msr_core_app, with
// the participant foreign key and the client_message_id key the service relies on.
func TestRepositoryAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	in := func(fn func(ctx context.Context) error) error { return tx.InTx(ctx, fn) }
	booking, customer, driver, stranger := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	members := []repository.Member{{UserID: customer, Role: "CUSTOMER"}, {UserID: driver, Role: "DRIVER"}}

	var id uuid.UUID
	if err := in(func(ctx context.Context) error {
		var err error
		id, err = repo.Open(ctx, "BOOKING", booking, members)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var again uuid.UUID
	if err := in(func(ctx context.Context) error {
		var err error
		again, err = repo.Open(ctx, "BOOKING", booking, members)
		return err
	}); err != nil || again != id {
		t.Fatalf("open twice: %v %v", again, err)
	}
	if ids, err := repo.ConversationIDs(ctx, "BOOKING", []uuid.UUID{booking, uuid.New()}); err != nil || len(ids) != 1 || ids[booking] != id {
		t.Fatalf("conversation ids: %v %v", ids, err)
	}
	if _, err := repo.Membership(ctx, id, stranger); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("stranger: %v", err)
	}

	send := func(sender uuid.UUID, body string, clientID uuid.UUID) (repository.Message, error) {
		var m repository.Message
		err := in(func(ctx context.Context) error {
			var err error
			m, err = repo.AddMessage(ctx, repository.NewMessage{ConversationID: id, SenderID: sender, Body: body, ClientMessageID: clientID})
			return err
		})
		return m, err
	}
	cid := uuid.New()
	first, err := send(customer, "I'll be at the main gate.", cid)
	if err != nil || first.ID == 0 || first.Kind != "TEXT" || *first.SenderID != customer {
		t.Fatalf("send: %+v %v", first, err)
	}
	if _, err := send(customer, "I'll be at the main gate.", cid); !errors.Is(err, repository.ErrDuplicate) {
		t.Fatalf("resend: %v", err)
	}
	if prev, err := repo.MessageByClientID(ctx, id, cid); err != nil || prev.ID != first.ID {
		t.Fatalf("by client id: %+v %v", prev, err)
	}
	if _, err := send(stranger, "Not my chat", uuid.New()); err == nil {
		t.Fatal("a stranger posted")
	}
	reply, err := send(driver, "White van.", uuid.New())
	if err != nil {
		t.Fatal(err)
	}

	list, err := repo.Conversations(ctx, customer, nil, 10)
	if err != nil || len(list) != 1 || list[0].Unread != 1 || list[0].Last == nil || list[0].Last.ID != reply.ID ||
		list[0].MyRole != "CUSTOMER" || list[0].OtherID == nil || *list[0].OtherID != driver {
		t.Fatalf("conversations: %+v %v", list, err)
	}
	if more, err := repo.Conversations(ctx, customer, &repository.Cursor{At: list[0].ActiveAt, ID: list[0].ID}, 10); err != nil || len(more) != 0 {
		t.Fatalf("after the cursor: %+v %v", more, err)
	}
	newer, err := repo.Messages(ctx, id, repository.Page{AfterID: &first.ID, Limit: 10})
	if err != nil || len(newer) != 1 || newer[0].ID != reply.ID {
		t.Fatalf("after: %+v %v", newer, err)
	}
	older, err := repo.Messages(ctx, id, repository.Page{BeforeID: &reply.ID, Limit: 10})
	if err != nil || len(older) != 1 || older[0].ID != first.ID {
		t.Fatalf("before: %+v %v", older, err)
	}

	mark := func(upTo int64) (bool, error) {
		var found bool
		err := in(func(ctx context.Context) error {
			var err error
			found, err = repo.MarkRead(ctx, id, customer, upTo)
			return err
		})
		return found, err
	}
	if found, err := mark(reply.ID); err != nil || !found {
		t.Fatalf("mark read: %v %v", found, err)
	}
	if found, err := mark(first.ID); err != nil || !found {
		t.Fatalf("mark an earlier one: %v %v", found, err)
	}
	if m, err := repo.Membership(ctx, id, customer); err != nil || m.LastRead == nil || *m.LastRead != reply.ID {
		t.Fatalf("the read position never moves back: %+v %v", m, err)
	}
	if found, err := mark(reply.ID + 1000); err != nil || found {
		t.Fatalf("an unknown message: %v %v", found, err)
	}

	closes := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Microsecond)
	later := closes.Add(time.Hour)
	for _, at := range []time.Time{closes, later} {
		if err := in(func(ctx context.Context) error { return repo.SetClosesAt(ctx, "BOOKING", []uuid.UUID{booking}, at) }); err != nil {
			t.Fatal(err)
		}
	}
	if m, err := repo.Membership(ctx, id, driver); err != nil || m.ClosesAt == nil || !m.ClosesAt.Equal(closes) || m.Status != "OPEN" {
		t.Fatalf("the first closing time stays: %+v %v", m, err)
	}

	// The chat.close job: past its closing time a conversation closes; old messages go.
	ended := uuid.New()
	var endedID uuid.UUID
	if err := in(func(ctx context.Context) error {
		var err error
		if endedID, err = repo.Open(ctx, "BOOKING", ended, members); err != nil {
			return err
		}
		return repo.SetClosesAt(ctx, "BOOKING", []uuid.UUID{ended}, time.Now().Add(-time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	if err := in(func(ctx context.Context) error {
		n, err := repo.CloseDue(ctx, time.Now(), 1000)
		if n < 1 {
			t.Errorf("closed %d", n)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if m, _ := repo.Membership(ctx, endedID, customer); m.Status != "CLOSED" {
		t.Fatalf("ended: %+v", m)
	}
	if m, _ := repo.Membership(ctx, id, customer); m.Status != "OPEN" {
		t.Fatalf("closing tomorrow: %+v", m)
	}
	if err := in(func(ctx context.Context) error {
		n, err := repo.PurgeMessages(ctx, time.Now().Add(time.Hour), 100000)
		if n < 2 {
			t.Errorf("purged %d", n)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestAnonymiseMessagesAgainstPostgres: a deleted user's messages lose their text.
func TestAnonymiseMessagesAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	customer, driver := uuid.New(), uuid.New()
	var id uuid.UUID
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		if id, err = repo.Open(ctx, "BOOKING", uuid.New(), []repository.Member{{UserID: customer, Role: "CUSTOMER"}, {UserID: driver, Role: "DRIVER"}}); err != nil {
			return err
		}
		if _, err = repo.AddMessage(ctx, repository.NewMessage{ConversationID: id, SenderID: customer, Body: "I'm at 12 Flower Road.", ClientMessageID: uuid.New()}); err != nil {
			return err
		}
		if _, err = repo.AddMessage(ctx, repository.NewMessage{ConversationID: id, SenderID: driver, Body: "On my way.", ClientMessageID: uuid.New()}); err != nil {
			return err
		}
		return repo.Anonymise(ctx, customer)
	}); err != nil {
		t.Fatal(err)
	}
	msgs, err := repo.Messages(ctx, id, repository.Page{Limit: 10})
	if err != nil || len(msgs) != 2 || msgs[1].Body != "This message was removed." || !msgs[1].Redacted || msgs[0].Body != "On my way." {
		t.Fatalf("messages: %+v %v", msgs, err)
	}
}
