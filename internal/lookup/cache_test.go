package lookup

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/larskristianhaga/hyllis.no/internal/book"
)

// newTestRedisCache starts an in-process fake Redis server (no real network
// or Docker needed) and returns a RedisCache backed by it.
func newTestRedisCache(t *testing.T) *RedisCache {
	t.Helper()
	cache, _ := newTestRedisCacheWithServer(t)
	return cache
}

func newTestRedisCacheWithServer(t *testing.T) (*RedisCache, *miniredis.Miniredis) {
	t.Helper()
	srv := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: srv.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return NewRedisCache(client), srv
}

func TestRedisCache_SetThenGet(t *testing.T) {
	cache := newTestRedisCache(t)
	ctx := context.Background()

	want := &book.Book{ISBN: "9780143127550", Title: "The Hobbit", Author: "J.R.R. Tolkien", Source: "google_books"}
	if err := cache.Set(ctx, want.ISBN, want, 0); err != nil {
		t.Fatalf("Set: %v", err)
	}

	got, err := cache.Get(ctx, want.ISBN)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Title != want.Title || got.Author != want.Author || got.Source != want.Source {
		t.Fatalf("Get returned %+v, want %+v", got, want)
	}
}

func TestRedisCache_Get_Miss(t *testing.T) {
	cache := newTestRedisCache(t)

	_, err := cache.Get(context.Background(), "0000000000000")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get = %v, want ErrNotFound", err)
	}
}

func TestNoopCache(t *testing.T) {
	var cache NoopCache
	ctx := context.Background()

	if err := cache.Set(ctx, "123", &book.Book{Title: "x"}, 0); err != nil {
		t.Fatalf("Set: %v", err)
	}
	_, err := cache.Get(ctx, "123")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get = %v, want ErrNotFound", err)
	}
}

func TestRedisCache_Miss_ThenSetClearsIt(t *testing.T) {
	cache, srv := newTestRedisCacheWithServer(t)
	ctx := context.Background()

	if err := cache.SetMiss(ctx, "9780000000002", time.Hour); err != nil {
		t.Fatalf("SetMiss: %v", err)
	}
	if _, err := cache.Get(ctx, "9780000000002"); !errors.Is(err, ErrCachedMiss) {
		t.Fatalf("Get = %v, want ErrCachedMiss", err)
	}
	if ttl := srv.TTL("isbn:v3:miss:9780000000002"); ttl != time.Hour {
		t.Fatalf("miss TTL = %v, want 1h", ttl)
	}

	if err := cache.Set(ctx, "9780000000002", &book.Book{Title: "Ny bok"}, 0); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if b, err := cache.Get(ctx, "9780000000002"); err != nil || b.Title != "Ny bok" {
		t.Fatalf("Get = %+v, %v; want the book", b, err)
	}
	if srv.Exists("isbn:v3:miss:9780000000002") {
		t.Fatal("Set did not clear the miss marker")
	}
}

func TestRedisCache_Set_TTL(t *testing.T) {
	cache, srv := newTestRedisCacheWithServer(t)
	ctx := context.Background()

	_ = cache.Set(ctx, "1", &book.Book{Title: "a"}, 0)
	_ = cache.Set(ctx, "2", &book.Book{Title: "b"}, 24*time.Hour)
	if ttl := srv.TTL("isbn:v3:1"); ttl != 0 {
		t.Fatalf("TTL for permanent entry = %v, want none", ttl)
	}
	if ttl := srv.TTL("isbn:v3:2"); ttl != 24*time.Hour {
		t.Fatalf("TTL for partial entry = %v, want 24h", ttl)
	}
}
