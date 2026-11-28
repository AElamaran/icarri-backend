// Package objectstore talks to the private S3-compatible bucket that holds documents and photos:
// MinIO locally, Cloudflare R2 in the cloud. Apps never get bucket credentials; they get short-lived
// signed URLs for one object.
package objectstore

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// Config locates the bucket.
type Config struct {
	Endpoint       string // host:port the server reaches, e.g. localhost:9000
	PublicEndpoint string // host:port the apps reach (signed URLs are signed for this host)
	AccessKey      string
	SecretKey      string
	Bucket         string
	Region         string
	UseSSL         bool
}

// Store reads and signs objects in one bucket.
type Store struct {
	client *minio.Client // server-side calls
	signer *minio.Client // signs URLs for the public host; makes no network calls
	bucket string
}

// New connects to the bucket.
func New(cfg Config) (*Store, error) {
	opts := func(endpoint string) (*minio.Client, error) {
		return minio.New(endpoint, &minio.Options{
			Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
			Secure: cfg.UseSSL,
			Region: cfg.Region, // a fixed region stops presigning from looking it up over the network
		})
	}
	client, err := opts(cfg.Endpoint)
	if err != nil {
		return nil, fmt.Errorf("objectstore: %w", err)
	}
	public := cfg.PublicEndpoint
	if public == "" {
		public = cfg.Endpoint
	}
	signer, err := opts(public)
	if err != nil {
		return nil, fmt.Errorf("objectstore: %w", err)
	}
	return &Store{client: client, signer: signer, bucket: cfg.Bucket}, nil
}

// PresignPut returns a URL that accepts one PUT of the object until ttl passes, and the headers
// the app must send with it.
func (s *Store) PresignPut(ctx context.Context, key, contentType string, ttl time.Duration) (string, map[string]string, error) {
	u, err := s.signer.PresignHeader(ctx, "PUT", s.bucket, key, ttl, nil, map[string][]string{"Content-Type": {contentType}})
	if err != nil {
		return "", nil, err
	}
	return u.String(), map[string]string{"Content-Type": contentType}, nil
}

// PresignGet returns a short-lived download URL (staff review screens).
func (s *Store) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	u, err := s.signer.PresignedGetObject(ctx, s.bucket, key, ttl, url.Values{})
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

// ErrTooLarge means the object is bigger than the caller allows.
var ErrTooLarge = fmt.Errorf("objectstore: object too large")

// Read returns the object's bytes, refusing objects larger than max.
func (s *Store) Read(ctx context.Context, key string, max int64) ([]byte, error) {
	obj, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	defer obj.Close()
	b, err := io.ReadAll(io.LimitReader(obj, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, ErrTooLarge
	}
	return b, nil
}

// Ping checks the bucket exists (readiness).
func (s *Store) Ping(ctx context.Context) error {
	ok, err := s.client.BucketExists(ctx, s.bucket)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("objectstore: bucket %s does not exist", s.bucket)
	}
	return nil
}
