package cover

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/larskristianhaga/hyllis.no/internal/api"
)

// missValue marks a remembered 404. It is stored under its own key rather
// than as an empty image so a miss can expire on a different schedule from
// a hit (see missTTL/hitTTL).
const missValue = "1"

func missKey(key string) string { return key + ":miss" }

// RedisStore caches covers in Redis, beside the ISBN lookup cache. An
// entry is the media type, a newline, then the raw image bytes — Redis
// values are binary-safe, so the bytes need no further encoding.
type RedisStore struct {
	client redis.UniversalClient
}

// NewRedisStore builds a RedisStore around an already-connected client.
func NewRedisStore(client redis.UniversalClient) *RedisStore {
	return &RedisStore{client: client}
}

// Get returns the cached image, ErrNotFound for a remembered miss, or an
// error when the cover isn't cached (or Redis is unhappy).
func (s *RedisStore) Get(ctx context.Context, key string) (*api.Image, error) {
	vals, err := s.client.MGet(ctx, key, missKey(key)).Result()
	if err != nil {
		return nil, fmt.Errorf("cover: redis get: %w", err)
	}
	if raw, ok := vals[0].(string); ok {
		for i := 0; i < len(raw); i++ {
			if raw[i] == '\n' {
				return &api.Image{ContentType: raw[:i], Data: []byte(raw[i+1:])}, nil
			}
		}
		return nil, fmt.Errorf("cover: malformed cache entry")
	}
	if vals[1] != nil {
		return nil, ErrNotFound
	}
	return nil, fmt.Errorf("cover: not cached")
}

// Set stores img for ttl and clears any miss marker.
func (s *RedisStore) Set(ctx context.Context, key string, img *api.Image, ttl time.Duration) error {
	raw := make([]byte, 0, len(img.ContentType)+1+len(img.Data))
	raw = append(raw, img.ContentType...)
	raw = append(raw, '\n')
	raw = append(raw, img.Data...)

	_, err := s.client.Pipelined(ctx, func(p redis.Pipeliner) error {
		p.Set(ctx, key, raw, ttl)
		p.Del(ctx, missKey(key))
		return nil
	})
	if err != nil {
		return fmt.Errorf("cover: redis set: %w", err)
	}
	return nil
}

// SetMiss remembers for ttl that there is no image at that URL.
func (s *RedisStore) SetMiss(ctx context.Context, key string, ttl time.Duration) error {
	if err := s.client.Set(ctx, missKey(key), missValue, ttl).Err(); err != nil {
		return fmt.Errorf("cover: redis set miss: %w", err)
	}
	return nil
}

// NoopStore caches nothing. Used when REDIS_URL isn't configured, so
// covers still load locally — every request just goes to the provider.
type NoopStore struct{}

func (NoopStore) Get(context.Context, string) (*api.Image, error) {
	return nil, fmt.Errorf("cover: no cache configured")
}
func (NoopStore) Set(context.Context, string, *api.Image, time.Duration) error { return nil }
func (NoopStore) SetMiss(context.Context, string, time.Duration) error         { return nil }

var (
	_ Store = (*RedisStore)(nil)
	_ Store = NoopStore{}
)
