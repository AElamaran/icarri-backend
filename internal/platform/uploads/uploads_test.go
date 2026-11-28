package uploads_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/ratelimit"
	"github.com/icarri/icarri-backend/internal/platform/uploads"
	"github.com/icarri/icarri-backend/internal/platform/uploads/uploadstest"
)

func setup() (*uploads.Service, *uploadstest.Objects, *uploads.MemoryTickets) {
	objects := uploadstest.NewObjects()
	tickets := uploads.NewMemoryTickets()
	return uploads.New(objects, tickets, ratelimit.NewMemory()), objects, tickets
}

func TestUploadAndClaim(t *testing.T) {
	svc, objects, _ := setup()
	ctx := context.Background()
	user := uuid.New()

	up, err := svc.Issue(ctx, user, uploads.PurposeDriverDocument, "image/jpeg", int64(len(uploadstest.JPEG)))
	if err != nil || up.Headers["Content-Type"] != "image/jpeg" {
		t.Fatalf("issue: %+v %v", up, err)
	}
	if err := objects.PutURL(up.URL, uploadstest.JPEG); err != nil {
		t.Fatal(err)
	}
	f, err := svc.Claim(ctx, user, up.ID, uploads.PurposeDriverDocument)
	if err != nil || f.ContentType != "image/jpeg" || f.Size != len(uploadstest.JPEG) || len(f.SHA256) != 32 {
		t.Fatalf("claim: %+v %v", f, err)
	}
	// Single use.
	if _, err := svc.Claim(ctx, user, up.ID, uploads.PurposeDriverDocument); !errors.Is(err, uploads.ErrUnknown) {
		t.Fatalf("second claim: %v", err)
	}
}

// ONB-02: only JPEG, PNG or PDF up to 10 MB.
func TestONB02_TypeAndSizeLimits(t *testing.T) {
	svc, _, _ := setup()
	ctx := context.Background()
	for _, c := range []struct {
		ct   string
		size int64
	}{{"application/x-msdownload", 100}, {"image/jpeg", 12 << 20}, {"image/jpeg", 0}} {
		_, err := svc.Issue(ctx, uuid.New(), uploads.PurposeDriverDocument, c.ct, c.size)
		if p, ok := problem.As(err); !ok || p.Status != 422 {
			t.Errorf("%s %d bytes: want 422, got %v", c.ct, c.size, err)
		}
	}
}

// ONB-09: an upload can't be claimed by another user or for another purpose.
func TestONB09_ClaimIsBoundToUserAndPurpose(t *testing.T) {
	svc, objects, _ := setup()
	ctx := context.Background()
	owner := uuid.New()
	up, _ := svc.Issue(ctx, owner, uploads.PurposeDriverDocument, "image/jpeg", int64(len(uploadstest.JPEG)))
	_ = objects.PutURL(up.URL, uploadstest.JPEG)
	if _, err := svc.Claim(ctx, uuid.New(), up.ID, uploads.PurposeDriverDocument); !errors.Is(err, uploads.ErrUnknown) {
		t.Fatalf("another user: %v", err)
	}

	up2, _ := svc.Issue(ctx, owner, uploads.PurposeDriverDocument, "image/jpeg", int64(len(uploadstest.JPEG)))
	_ = objects.PutURL(up2.URL, uploadstest.JPEG)
	if _, err := svc.Claim(ctx, owner, up2.ID, uploads.PurposeVehicleDocument); !errors.Is(err, uploads.ErrUnknown) {
		t.Fatalf("another purpose: %v", err)
	}
}

func TestDeclaredTypeMustMatchTheBytes(t *testing.T) {
	svc, objects, _ := setup()
	ctx := context.Background()
	user := uuid.New()
	up, _ := svc.Issue(ctx, user, uploads.PurposeDriverDocument, "image/png", int64(len(uploadstest.JPEG)))
	_ = objects.PutURL(up.URL, uploadstest.JPEG) // claims PNG, sends JPEG
	_, err := svc.Claim(ctx, user, up.ID, uploads.PurposeDriverDocument)
	if p, ok := problem.As(err); !ok || p.Errors[0].Code != "content_type" {
		t.Fatalf("got %v", err)
	}
}

func TestMissingOrResizedFilesAreRefused(t *testing.T) {
	svc, objects, _ := setup()
	ctx := context.Background()
	user := uuid.New()
	up, _ := svc.Issue(ctx, user, uploads.PurposeDriverDocument, "application/pdf", 999)
	if _, err := svc.Claim(ctx, user, up.ID, uploads.PurposeDriverDocument); err == nil {
		t.Fatal("never uploaded: want an error")
	}
	up, _ = svc.Issue(ctx, user, uploads.PurposeDriverDocument, "application/pdf", 999)
	_ = objects.PutURL(up.URL, uploadstest.PDF)
	if _, err := svc.Claim(ctx, user, up.ID, uploads.PurposeDriverDocument); err == nil {
		t.Fatal("size differs from declared: want an error")
	}
}

func TestTicketsExpire(t *testing.T) {
	objects := uploadstest.NewObjects()
	tickets := uploads.NewMemoryTickets()
	now := time.Now()
	tickets.Now = func() time.Time { return now }
	svc := uploads.New(objects, tickets, ratelimit.NewMemory())
	user := uuid.New()
	up, _ := svc.Issue(context.Background(), user, uploads.PurposeDriverDocument, "image/jpeg", int64(len(uploadstest.JPEG)))
	_ = objects.PutURL(up.URL, uploadstest.JPEG)
	now = now.Add(11 * time.Minute)
	if _, err := svc.Claim(context.Background(), user, up.ID, uploads.PurposeDriverDocument); !errors.Is(err, uploads.ErrUnknown) {
		t.Fatalf("expired ticket: %v", err)
	}
}

func TestUploadURLsAreRateLimited(t *testing.T) {
	svc, _, _ := setup()
	user := uuid.New()
	var err error
	for i := 0; i <= uploads.MaxPerHour && err == nil; i++ {
		_, err = svc.Issue(context.Background(), user, uploads.PurposeDriverDocument, "image/jpeg", 100)
	}
	if p, ok := problem.As(err); !ok || p.Status != 429 {
		t.Fatalf("want 429 after %d uploads, got %v", uploads.MaxPerHour, err)
	}
}
