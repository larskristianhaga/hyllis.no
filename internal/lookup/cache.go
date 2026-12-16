package lookup

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/larskristianhaga/hyllis.no/internal/book"
)

// cacheKeyPrefix namespaces every ISBN cache entry as "isbn:v5:<isbn13>";
// remembered misses live under "isbn:v5:miss:<isbn13>". The version is
// bumped whenever what a cached entry means changes: v2 entries were merged
// from several providers and carry "sources" (unlike v1, "isbn:<isbn13>");
// v3 entries are only permanent when every field is set — a v2 entry could
// be permanent while lacking a cover, so v2 is no longer read. v4 entries
// can carry the binding, back cover and categories, which a permanent v3
// entry would never gain, so v3 is no longer read either. v5 entries can
// carry the colours read off the cover pictures, which a permanent v4
// entry would never gain, so v4 is no longer read either — which also
// means the first lookup of any ISBN after that bump re-asks every
// provider and fetches both pictures afresh.
const (
	cacheKeyPrefix = "isbn:v5:"
	missKeyPrefix  = "isbn:v5:miss:"
)

func cacheKey(isbn string) string { return cacheKeyPrefix + isbn }
func missKey(isbn string) string  { return missKeyPrefix + isbn }

// RedisCache is a Cache backed by Redis. Each resolved Book is stored as
// JSON; a remembered miss is a short-lived marker key.
type RedisCache struct {
	client redis.UniversalClient
}

// NewRedisCache builds a RedisCache around an already-connected client.
func NewRedisCache(client redis.UniversalClient) *RedisCache {
	return &RedisCache{client: client}
}

// Get reads the book and the miss marker in one round trip.
func (c *RedisCache) Get(ctx context.Context, isbn string) (*book.Book, error) {
	vals, err := c.client.MGet(ctx, cacheKey(isbn), missKey(isbn)).Result()
	if err != nil {
		return nil, fmt.Errorf("lookup: redis get: %w", err)
	}
	if raw, ok := vals[0].(string); ok {
		var b book.Book
		if err := json.Unmarshal([]byte(raw), &b); err != nil {
			return nil, fmt.Errorf("lookup: unmarshal cached book: %w", err)
		}
		return &b, nil
	}
	if vals[1] != nil {
		return nil, ErrCachedMiss
	}
	return nil, ErrNotFound
}

// Set stores b for ttl (0 = no expiry) and clears any miss marker.
func (c *RedisCache) Set(ctx context.Context, isbn string, b *book.Book, ttl time.Duration) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return fmt.Errorf("lookup: marshal book for cache: %w", err)
	}
	_, err = c.client.Pipelined(ctx, func(p redis.Pipeliner) error {
		p.Set(ctx, cacheKey(isbn), raw, ttl)
		p.Del(ctx, missKey(isbn))
		return nil
	})
	if err != nil {
		return fmt.Errorf("lookup: redis set: %w", err)
	}
	return nil
}

// SetMiss remembers for ttl that no provider knows isbn.
func (c *RedisCache) SetMiss(ctx context.Context, isbn string, ttl time.Duration) error {
	if err := c.client.Set(ctx, missKey(isbn), "1", ttl).Err(); err != nil {
		return fmt.Errorf("lookup: redis set miss: %w", err)
	}
	return nil
}

// NoopCache never caches anything. It's used when REDIS_URL isn't
// configured (e.g. local development) so lookups still work end to end via
// the providers, just without the caching layer.
type NoopCache struct{}

func (NoopCache) Get(context.Context, string) (*book.Book, error)              { return nil, ErrNotFound }
func (NoopCache) Set(context.Context, string, *book.Book, time.Duration) error { return nil }
func (NoopCache) SetMiss(context.Context, string, time.Duration) error         { return nil }

var (
	_ Cache = (*RedisCache)(nil)
	_ Cache = NoopCache{}
)
