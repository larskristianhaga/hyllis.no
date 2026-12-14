package lookup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// fakePlatekompaniet serves both the storeConfig GraphQL call (/graphql) and
// the Algolia search (/search/<app>/<index>). Each storeConfig call hands
// out the next key in keys; search accepts only validKey.
type fakePlatekompaniet struct {
	keys        []string
	validKey    string
	searchBody  string
	configCalls atomic.Int32
	t           *testing.T
}

func (f *fakePlatekompaniet) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/graphql":
		n := int(f.configCalls.Add(1)) - 1
		key := f.keys[min(n, len(f.keys)-1)]
		_, _ = w.Write([]byte(`{"data":{"storeConfig":{"algoliasearch_app_id":"APP1","algoliasearch_api_key":"` + key +
			`","algoliasearch_instantsearch":{"index_name":"plate_products"}}}}`))
	case "/search/APP1/plate_products":
		if r.Header.Get("X-Algolia-Application-Id") != "APP1" {
			f.t.Errorf("app id header = %q, want APP1", r.Header.Get("X-Algolia-Application-Id"))
		}
		if r.Header.Get("X-Algolia-API-Key") != f.validKey {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Invalid API key"}`))
			return
		}
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Query == "" {
			f.t.Errorf("search query is empty")
		}
		_, _ = w.Write([]byte(f.searchBody))
	default:
		f.t.Errorf("unexpected path %q", r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func withFakePlatekompaniet(t *testing.T, f *fakePlatekompaniet) {
	t.Helper()
	f.t = t
	srv := httptest.NewServer(f)
	origGraphQL, origSearch := platekompanietGraphQLURL, platekompanietSearchURL
	platekompanietGraphQLURL = srv.URL + "/graphql"
	platekompanietSearchURL = func(appID, index string) string { return srv.URL + "/search/" + appID + "/" + index }
	t.Cleanup(func() {
		platekompanietGraphQLURL, platekompanietSearchURL = origGraphQL, origSearch
		srv.Close()
	})
}

const platekompanietHitBody = `{"hits":[{
	"name": "Bokelskere",
	"isbn": "9788205576285",
	"bestillingsnummer": 9788205576285,
	"author": ["Emily Henry"],
	"book_languages": "Bokmål",
	"release_date": "2023-03-21 00:00:00",
	"image_url": "https://example.com/cover.jpg"
}]}`

func TestPlatekompanietProvider_Lookup_Hit(t *testing.T) {
	f := &fakePlatekompaniet{keys: []string{"k1"}, validKey: "k1", searchBody: platekompanietHitBody}
	withFakePlatekompaniet(t, f)

	p := NewPlatekompanietProvider()
	b, err := p.Lookup(context.Background(), "9788205576285")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if b.Title != "Bokelskere" || b.Author != "Emily Henry" || b.Year != 2023 ||
		b.Language != "Bokmål" || b.CoverURL != "https://example.com/cover.jpg" {
		t.Fatalf("Lookup returned %+v, unexpected fields", b)
	}

	// The config is fetched once and reused.
	if _, err := p.Lookup(context.Background(), "9788205576285"); err != nil {
		t.Fatalf("second Lookup: %v", err)
	}
	if got := f.configCalls.Load(); got != 1 {
		t.Fatalf("storeConfig fetched %d times, want 1", got)
	}
}

func TestPlatekompanietProvider_Lookup_NumericISBN(t *testing.T) {
	f := &fakePlatekompaniet{keys: []string{"k1"}, validKey: "k1",
		searchBody: `{"hits":[{"name":"Bokelskere","isbn":9788205576285}]}`}
	withFakePlatekompaniet(t, f)

	b, err := NewPlatekompanietProvider().Lookup(context.Background(), "9788205576285")
	if err != nil || b.Title != "Bokelskere" {
		t.Fatalf("Lookup = %+v, %v; want Bokelskere", b, err)
	}
}

// TestPlatekompanietProvider_Lookup_RejectsFuzzyHit covers Algolia's fuzzy
// search returning the closest product for an ISBN it doesn't know.
func TestPlatekompanietProvider_Lookup_RejectsFuzzyHit(t *testing.T) {
	f := &fakePlatekompaniet{keys: []string{"k1"}, validKey: "k1",
		searchBody: `{"hits":[{"name":"Some Other Book","isbn":"9780008400002"}]}`}
	withFakePlatekompaniet(t, f)

	_, err := NewPlatekompanietProvider().Lookup(context.Background(), "9780000000002")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup = %v, want ErrNotFound", err)
	}
}

func TestPlatekompanietProvider_Lookup_Miss(t *testing.T) {
	f := &fakePlatekompaniet{keys: []string{"k1"}, validKey: "k1", searchBody: `{"hits":[]}`}
	withFakePlatekompaniet(t, f)

	_, err := NewPlatekompanietProvider().Lookup(context.Background(), "9780000000002")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup = %v, want ErrNotFound", err)
	}
}

// TestPlatekompanietProvider_Lookup_RefreshesRotatedKey covers Platekompaniet
// rotating its Algolia key: the first key is rejected, so the provider must
// fetch the config again and retry once.
func TestPlatekompanietProvider_Lookup_RefreshesRotatedKey(t *testing.T) {
	f := &fakePlatekompaniet{keys: []string{"old", "new"}, validKey: "new", searchBody: platekompanietHitBody}
	withFakePlatekompaniet(t, f)

	b, err := NewPlatekompanietProvider().Lookup(context.Background(), "9788205576285")
	if err != nil || b.Title != "Bokelskere" {
		t.Fatalf("Lookup = %+v, %v; want Bokelskere", b, err)
	}
	if got := f.configCalls.Load(); got != 2 {
		t.Fatalf("storeConfig fetched %d times, want 2", got)
	}
}

func TestPlatekompanietProvider_Lookup_KeyStillRejected(t *testing.T) {
	f := &fakePlatekompaniet{keys: []string{"old"}, validKey: "new", searchBody: platekompanietHitBody}
	withFakePlatekompaniet(t, f)

	_, err := NewPlatekompanietProvider().Lookup(context.Background(), "9788205576285")
	if err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup = %v, want a non-NotFound error", err)
	}
}
