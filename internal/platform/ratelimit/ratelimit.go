// Package ratelimit counts events in fixed time windows: sign-in codes per phone and per IP, wrong
// codes, and later any endpoint that can be abused. Keys must never contain personal data; use a
// blind index or a user id.
package ratelimit

import (
	"context"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Counter counts hits per key in a window that starts at the first hit.
type Counter interface {
	// Hit adds one and returns the count in the current window and when the window ends.
	Hit(ctx context.Context, key string, window time.Duration) (count int, retryAfter time.Duration, err error)
	// Count returns the count without adding one.
	Count(ctx context.Context, key string) (count int, retryAfter time.Duration, err error)
}

// Redis is a Counter shared by every Core API instance.
type Redis struct{ client *redis.Client }

// NewRedis returns a Counter backed by Redis.
func NewRedis(c *redis.Client) *Redis { return &Redis{client: c} }

// hitScript increments and starts the window on the first hit, atomically.
var hitScript = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then redis.call('PEXPIRE', KEYS[1], ARGV[1]) end
return {n, redis.call('PTTL', KEYS[1])}`)

func (r *Redis) Hit(ctx context.Context, key string, window time.Duration) (int, time.Duration, error) {
	res, err := hitScript.Run(ctx, r.client, []string{"rl:" + key}, window.Milliseconds()).Int64Slice()
	if err != nil {
		return 0, 0, err
	}
	return int(res[0]), time.Duration(res[1]) * time.Millisecond, nil
}

func (r *Redis) Count(ctx context.Context, key string) (int, time.Duration, error) {
	pipe := r.client.Pipeline()
	get := pipe.Get(ctx, "rl:"+key)
	ttl := pipe.PTTL(ctx, "rl:"+key)
	if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
		return 0, 0, err
	}
	n, err := get.Int()
	if err == redis.Nil {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	return n, ttl.Val(), nil
}

// Memory is an in-process Counter for tests and single-instance tools.
type Memory struct {
	mu  sync.Mutex
	m   map[string]*window
	Now func() time.Time
}

type window struct {
	n   int
	end time.Time
}

// NewMemory returns an empty in-process Counter.
func NewMemory() *Memory { return &Memory{m: map[string]*window{}, Now: time.Now} }

func (m *Memory) Hit(_ context.Context, key string, d time.Duration) (int, time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.Now()
	w := m.m[key]
	if w == nil || !now.Before(w.end) {
		w = &window{end: now.Add(d)}
		m.m[key] = w
	}
	w.n++
	return w.n, w.end.Sub(now), nil
}

func (m *Memory) Count(_ context.Context, key string) (int, time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.Now()
	w := m.m[key]
	if w == nil || !now.Before(w.end) {
		return 0, 0, nil
	}
	return w.n, w.end.Sub(now), nil
}
