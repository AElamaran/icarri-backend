// Package uploadstest provides an in-memory object store for tests of code that uses uploads.
package uploadstest

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Objects is an in-memory object store; tests Put files as if the app had uploaded them.
type Objects struct {
	mu      sync.Mutex
	objects map[string][]byte
	signed  map[string]string // URL → key
}

// NewObjects returns an empty store.
func NewObjects() *Objects {
	return &Objects{objects: map[string][]byte{}, signed: map[string]string{}}
}

// PresignPut returns a fake URL for the key.
func (o *Objects) PresignPut(_ context.Context, key, contentType string, _ time.Duration) (string, map[string]string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	url := "http://objects.test/" + key
	o.signed[url] = key
	return url, map[string]string{"Content-Type": contentType}, nil
}

// PutURL stores data at a URL returned by PresignPut, like the app's PUT.
func (o *Objects) PutURL(url string, data []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	key, ok := o.signed[url]
	if !ok {
		return errors.New("uploadstest: unknown URL")
	}
	o.objects[key] = data
	return nil
}

// Read returns a stored object.
func (o *Objects) Read(_ context.Context, key string, max int64) ([]byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	b, ok := o.objects[key]
	if !ok {
		return nil, errors.New("uploadstest: no such object")
	}
	if int64(len(b)) > max {
		return nil, errors.New("uploadstest: too large")
	}
	return b, nil
}

// PresignGet returns a fake download URL for a key.
func (o *Objects) PresignGet(_ context.Context, key string, _ time.Duration) (string, error) {
	return "http://objects.test/" + key + "?signed=1", nil
}

// JPEG is a minimal valid JPEG header that content sniffing recognises.
var JPEG = []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10, 'J', 'F', 'I', 'F', 0, 1}

// PDF is a minimal PDF header.
var PDF = []byte("%PDF-1.7\n%test\n")
