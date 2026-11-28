// Package uploads lets apps send files (driver and vehicle documents) straight to the private
// bucket without passing them through the API, and lets modules take ownership of a finished
// upload safely:
//
//  1. Issue: the app asks for an upload; it gets a ticket id and a signed PUT URL valid for 10
//     minutes. The ticket (owner, purpose, declared type and size) is kept in Redis.
//  2. The app PUTs the file to the URL.
//  3. Claim: a module registers the file. The ticket must belong to the same user and purpose and
//     is used once. The object is read back: its size must match, its real type is detected from
//     the bytes (not trusted from the app), and its SHA-256 is computed for the file record.
package uploads

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/ratelimit"
)

// Purposes.
const (
	PurposeDriverDocument  = "DRIVER_DOCUMENT"
	PurposeVehicleDocument = "VEHICLE_DOCUMENT"
)

// MaxSize is the largest file accepted (10 MB, as the file tables allow).
const MaxSize = 10 << 20

// TicketTTL is how long an upload URL and its ticket live.
const TicketTTL = 10 * time.Minute

// MaxPerHour is how many upload URLs one user may ask for in an hour.
const MaxPerHour = 60

var allowedTypes = map[string]bool{"image/jpeg": true, "image/png": true, "application/pdf": true}

// Objects is the object storage the service needs (objectstore.Store).
type Objects interface {
	PresignPut(ctx context.Context, key, contentType string, ttl time.Duration) (string, map[string]string, error)
	Read(ctx context.Context, key string, max int64) ([]byte, error)
}

// Tickets keeps tickets until they are claimed or expire (Redis; in memory for tests).
type Tickets interface {
	Put(ctx context.Context, id string, value []byte, ttl time.Duration) error
	Take(ctx context.Context, id string) ([]byte, error) // nil when missing or expired; deletes it
}

// Service issues and claims uploads.
type Service struct {
	objects Objects
	tickets Tickets
	limits  ratelimit.Counter
	now     func() time.Time
}

// New returns the service.
func New(objects Objects, tickets Tickets, limits ratelimit.Counter) *Service {
	return &Service{objects: objects, tickets: tickets, limits: limits, now: time.Now}
}

type ticket struct {
	UserID      uuid.UUID `json:"user_id"`
	Purpose     string    `json:"purpose"`
	ContentType string    `json:"content_type"`
	Size        int64     `json:"size"`
	Key         string    `json:"key"`
}

// Upload is what the app needs to send the file.
type Upload struct {
	ID        uuid.UUID
	URL       string
	Headers   map[string]string
	ExpiresAt time.Time
}

// Issue creates an upload ticket and its signed URL.
func (s *Service) Issue(ctx context.Context, userID uuid.UUID, purpose, contentType string, size int64) (Upload, error) {
	if !allowedTypes[contentType] {
		return Upload{}, problem.Validation(problem.FieldError{Field: "content_type", Code: "enum", Message: "Upload a JPEG, PNG or PDF file."})
	}
	if size < 1 || size > MaxSize {
		return Upload{}, problem.Validation(problem.FieldError{Field: "size_bytes", Code: "maximum", Message: "Files can be up to 10 MB."})
	}
	n, retry, err := s.limits.Hit(ctx, "uploads:"+userID.String(), time.Hour)
	if err != nil {
		return Upload{}, problem.ServiceUnavailable("Uploads are briefly unavailable. Please try again.").WithCause(err)
	}
	if n > MaxPerHour {
		return Upload{}, problem.RateLimited(retry)
	}
	id := uuid.New()
	key := "uploads/" + userID.String() + "/" + id.String()
	url, headers, err := s.objects.PresignPut(ctx, key, contentType, TicketTTL)
	if err != nil {
		return Upload{}, problem.ServiceUnavailable("Uploads are briefly unavailable. Please try again.").WithCause(err)
	}
	raw, _ := json.Marshal(ticket{UserID: userID, Purpose: purpose, ContentType: contentType, Size: size, Key: key})
	if err := s.tickets.Put(ctx, id.String(), raw, TicketTTL); err != nil {
		return Upload{}, problem.ServiceUnavailable("Uploads are briefly unavailable. Please try again.").WithCause(err)
	}
	return Upload{ID: id, URL: url, Headers: headers, ExpiresAt: s.now().Add(TicketTTL)}, nil
}

// File is a verified upload, ready to be recorded.
type File struct {
	Key         string
	ContentType string
	Size        int
	SHA256      []byte
}

// ErrUnknown means the ticket doesn't exist, expired, was used, or belongs to someone else.
var ErrUnknown = errors.New("uploads: unknown upload")

// Claim verifies a finished upload and takes ownership of it (single use).
func (s *Service) Claim(ctx context.Context, userID, uploadID uuid.UUID, purpose string) (File, error) {
	raw, err := s.tickets.Take(ctx, uploadID.String())
	if err != nil {
		return File{}, problem.ServiceUnavailable("Please try again in a moment.").WithCause(err)
	}
	var t ticket
	if raw == nil || json.Unmarshal(raw, &t) != nil || t.UserID != userID || t.Purpose != purpose {
		return File{}, ErrUnknown
	}
	b, err := s.objects.Read(ctx, t.Key, MaxSize)
	if err != nil {
		return File{}, problem.Validation(problem.FieldError{Field: "upload_ids", Code: "missing", Message: "The file wasn't uploaded. Please upload it again."}).WithCause(err)
	}
	if int64(len(b)) != t.Size {
		return File{}, problem.Validation(problem.FieldError{Field: "upload_ids", Code: "size", Message: "The uploaded file doesn't match. Please upload it again."})
	}
	detected := http.DetectContentType(b)
	if detected != t.ContentType {
		return File{}, problem.Validation(problem.FieldError{Field: "upload_ids", Code: "content_type", Message: "The file type doesn't match its contents. Upload a JPEG, PNG or PDF file."})
	}
	sum := sha256.Sum256(b)
	return File{Key: t.Key, ContentType: detected, Size: len(b), SHA256: sum[:]}, nil
}
