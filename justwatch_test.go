package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

//go:fix inline
func intPtr(v int) *int { return new(v) }

//go:fix inline
func strPtr(v string) *string { return new(v) }

func TestNormalizeName(t *testing.T) {
	cases := map[string]string{
		"Dune":               "dune",
		"Dune: Part Two":     "dune part two",
		"  Spaced   Out  ":   "spaced out",
		"Amélie":             "amélie",
		"Spider-Man":         "spider man",
		"Frank Herbert's...": "frank herbert s",
	}
	for in, want := range cases {
		if got := normalizeName(in); got != want {
			t.Errorf("normalizeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPickNode(t *testing.T) {
	nodes := []jwNode{
		{
			ObjectID:   166964,
			ObjectType: "MOVIE",
			Content:    jwContent{Title: "Dune", OriginalReleaseYear: new(1984), FullPath: "/se/film/dune"},
		},
		{
			ObjectID:   305113,
			ObjectType: "MOVIE",
			Content:    jwContent{Title: "Dune", OriginalReleaseYear: new(2021), FullPath: "/se/film/dune-2021"},
		},
		{
			ObjectID:   4117,
			ObjectType: "SHOW",
			Content:    jwContent{Title: "Frank Herbert's Children of Dune", OriginalReleaseYear: new(2003), FullPath: "/se/tv-serie/frank-herberts-children-of-dune"},
		},
	}
	got := pickNode(nodes, hTitle{Kind: "movie", Name: "Dune", Year: new(2021)})
	if got == nil || got.ObjectID != 305113 {
		t.Fatalf("movie 2021 got %+v", got)
	}
	got = pickNode(nodes, hTitle{Kind: "movie", Name: "Dune", Year: new(1984)})
	if got == nil || got.ObjectID != 166964 {
		t.Fatalf("movie 1984 got %+v", got)
	}
	got = pickNode(nodes, hTitle{Kind: "show", Name: "Dune", Year: new(2003)})
	if got == nil || got.ObjectID != 4117 {
		t.Fatalf("show got %+v", got)
	}
	if got := pickNode(nodes, hTitle{Kind: "movie", Name: "Dune", Year: new(1999)}); got == nil || got.ObjectID != 166964 {
		t.Fatalf("year mismatch name fallback got %+v", got)
	}
	if got := pickNode(nodes, hTitle{Kind: "movie", Name: "Something Else", Year: new(1999)}); got != nil {
		t.Fatalf("unrelated title matched %+v", got)
	}
}

func TestAggregateOffers(t *testing.T) {
	offers := []jwOffer{
		{MonetizationType: "FLATRATE", Package: &jwPackage{ClearName: "HBO Max"}},
		{MonetizationType: "FLATRATE", Package: &jwPackage{ClearName: "HBO Max"}},
		{MonetizationType: "RENT", RetailPrice: new("SEK 49"), Package: &jwPackage{ClearName: "Blockbuster"}},
		{MonetizationType: "RENT", RetailPrice: new("SEK 39"), Package: &jwPackage{ClearName: "Apple TV Store"}},
		{MonetizationType: "RENT", RetailPrice: new("SEK 59"), Package: &jwPackage{ClearName: "Blockbuster"}},
		{MonetizationType: "BUY", RetailPrice: new("SEK 59"), Package: &jwPackage{ClearName: "Apple TV Store"}},
		{MonetizationType: "BUY", Package: nil},
		{MonetizationType: "SOMETHING_ELSE", Package: &jwPackage{ClearName: "Nope"}},
	}
	got := aggregateOffers(offers)
	if len(got) != 4 {
		t.Fatalf("got %d offers: %+v", len(got), got)
	}
	if got[0].Provider != "HBO Max" || got[0].Kind != "stream" || got[0].Price != "" {
		t.Fatalf("first offer %+v", got[0])
	}
	if got[1].Provider != "Apple TV Store" || got[1].Kind != "rent" || got[1].Price != "SEK 39" {
		t.Fatalf("second offer %+v", got[1])
	}
	if got[2].Provider != "Blockbuster" || got[2].Price != "SEK 49" {
		t.Fatalf("third offer %+v", got[2])
	}
	if got[3].Kind != "buy" || got[3].Price != "SEK 59" {
		t.Fatalf("last offer %+v", got[3])
	}
}

func TestBuildCard(t *testing.T) {
	entry := cacheEntry{
		Found: true,
		URL:   "https://www.justwatch.com/se/film/dune-2021",
		Offers: []cachedOffer{
			{Provider: "HBO Max", Kind: "stream", Label: "Stream"},
			{Provider: "Apple TV Store", Kind: "rent", Label: "Rent", Price: "SEK 39"},
			{Provider: "Apple TV Store", Kind: "buy", Label: "Buy", Price: "SEK 59"},
		},
	}
	cfg := config{country: "SE", showStream: true, showRent: true, showBuy: true}
	c := buildCard(cfg, entry)
	if c == nil || c.Title != "Where to watch" || len(c.Rows) != 2 {
		t.Fatalf("card %+v", c)
	}
	if c.Rows[0].Text != "HBO Max" || c.Rows[0].Sub != "Stream" {
		t.Fatalf("stream row %+v", c.Rows[0])
	}
	if c.Rows[1].Text != "Apple TV Store" || c.Rows[1].Sub != "Rent SEK 39 · Buy SEK 59" || c.Rows[1].Link != entry.URL {
		t.Fatalf("provider row %+v", c.Rows[1])
	}

	cfg.showStream = false
	cfg.showBuy = false
	c = buildCard(cfg, entry)
	if len(c.Rows) != 1 || c.Rows[0].Text != "Apple TV Store" || c.Rows[0].Sub != "Rent SEK 39" {
		t.Fatalf("filtered card %+v", c)
	}

	cfg.showRent = false
	c = buildCard(cfg, entry)
	if len(c.Rows) != 1 || c.Rows[0].Text != "No matching offers" {
		t.Fatalf("all filtered card %+v", c)
	}

	c = buildCard(cfg, cacheEntry{Found: true, URL: entry.URL})
	if len(c.Rows) != 1 || c.Rows[0].Text != "Not available in SE" {
		t.Fatalf("no offers card %+v", c)
	}

	if c := buildCard(cfg, cacheEntry{Found: false}); c != nil {
		t.Fatalf("not found should be nil, got %+v", c)
	}

	many := cacheEntry{Found: true, URL: entry.URL}
	for i := range 30 {
		many.Offers = append(many.Offers, cachedOffer{Provider: fmt.Sprintf("Provider %02d", i), Kind: "stream", Label: "Stream"})
	}
	c = buildCard(config{country: "SE", showStream: true}, many)
	if len(c.Rows) != maxCardRows || c.Rows[maxCardRows-1].Text != "More on JustWatch" {
		t.Fatalf("truncated card rows %d last %+v", len(c.Rows), c.Rows[len(c.Rows)-1])
	}
}

func TestReadConfig(t *testing.T) {
	t.Setenv("HOLYARRS_PLUGIN_SETTING_COUNTRY", "se")
	t.Setenv("HOLYARRS_PLUGIN_SETTING_SHOW_STREAM", "true")
	t.Setenv("HOLYARRS_PLUGIN_SETTING_SHOW_RENT", "false")
	t.Setenv("HOLYARRS_PLUGIN_SETTING_SHOW_BUY", "")
	cfg := readConfig()
	if cfg.country != "SE" || !cfg.showStream || cfg.showRent || !cfg.showBuy {
		t.Fatalf("config %+v", cfg)
	}
	t.Setenv("HOLYARRS_PLUGIN_SETTING_COUNTRY", "SWE")
	cfg = readConfig()
	if cfg.country != "US" {
		t.Fatalf("invalid country should fall back to US, got %q", cfg.country)
	}
	t.Setenv("HOLYARRS_PLUGIN_SETTING_COUNTRY", "")
	cfg = readConfig()
	if cfg.country != "US" {
		t.Fatalf("empty country should fall back to US, got %q", cfg.country)
	}
}

func TestSectionFlowAndCache(t *testing.T) {
	const watchTitle = `{"id":12,"kind":"movie","name":"Dune","year":2021,"other_names":["Dune"],"ids":{"tmdb":"438631"}}`
	const jwAnswer = `{"data":{"popularTitles":{"edges":[{"node":{"objectId":305113,"objectType":"MOVIE","content":{"title":"Dune","originalReleaseYear":2021,"fullPath":"/se/film/dune-2021"},"offers":[{"monetizationType":"FLATRATE","retailPrice":null,"package":{"clearName":"HBO Max"}},{"monetizationType":"RENT","retailPrice":"SEK 39","package":{"clearName":"Apple TV Store"}},{"monetizationType":"BUY","retailPrice":"SEK 59","package":{"clearName":"Apple TV Store"}}]}}]}}}`

	var mu sync.Mutex
	var answers []map[string]any
	holySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "bad token", http.StatusForbidden)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/titles/12":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, watchTitle)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/plugin-hooks/sections":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			answers = append(answers, body)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer holySrv.Close()

	jwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in jwRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if in.Variables["country"] != "SE" || in.Variables["search"] != "Dune" {
			http.Error(w, "unexpected variables", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, jwAnswer)
	}))

	cfg := config{target: holySrv.URL, token: "tok", country: "SE", showStream: true, showRent: true, showBuy: true}
	dataDir := t.TempDir()
	cache := loadCache(filepath.Join(dataDir, "cache.json"))
	a := newApp(cfg, cache)
	a.jwEndpoint = jwSrv.URL
	a.jw = jwSrv.Client()

	job := &hookJob{ID: "j1", Op: "section", Payload: json.RawMessage(`{"title_id":12}`)}
	c, err := a.sectionCard(context.Background(), job)
	if err != nil {
		t.Fatalf("sectionCard: %v", err)
	}
	if c == nil || len(c.Rows) != 2 {
		t.Fatalf("card %+v", c)
	}
	if c.Rows[0].Text != "HBO Max" || c.Rows[0].Link != "https://www.justwatch.com/se/film/dune-2021" {
		t.Fatalf("row 0 %+v", c.Rows[0])
	}
	if c.Rows[1].Text != "Apple TV Store" || c.Rows[1].Sub != "Rent SEK 39 · Buy SEK 59" {
		t.Fatalf("row 1 %+v", c.Rows[1])
	}
	if err := a.answer(context.Background(), job.ID, c); err != nil {
		t.Fatalf("answer: %v", err)
	}
	mu.Lock()
	if len(answers) != 1 || answers[0]["job"] != "j1" {
		t.Fatalf("answers %+v", answers)
	}
	data, _ := answers[0]["data"].(map[string]any)
	if data == nil || data["title"] != "Where to watch" {
		t.Fatalf("answer data %+v", answers[0]["data"])
	}
	mu.Unlock()

	// The cache file was written; a fresh app with the same data folder serves
	// the cached result without touching JustWatch.
	if _, err := os.Stat(filepath.Join(dataDir, "cache.json")); err != nil {
		t.Fatalf("cache file: %v", err)
	}
	cache2 := loadCache(filepath.Join(dataDir, "cache.json"))
	if len(cache2.entries) != 1 {
		t.Fatalf("cache entries %+v", cache2.entries)
	}

	// Stop JustWatch and load the cache fresh: the same job still answers.
	jwSrv.Close()
	a2 := newApp(cfg, cache2)
	a2.jwEndpoint = jwSrv.URL
	c2, err := a2.sectionCard(context.Background(), job)
	if err != nil {
		t.Fatalf("cached sectionCard: %v", err)
	}
	if c2 == nil || len(c2.Rows) != 2 {
		t.Fatalf("cached card %+v", c2)
	}

	// A stale entry is used when JustWatch fails, rather than returning nothing.
	cache2.entries[cacheKey("SE", hTitle{ID: 12, Kind: "movie", Name: "Dune", Year: new(2021), IDs: map[string]string{"tmdb": "438631"}})] = cacheEntry{
		FetchedAt: time.Now().Add(-48 * time.Hour),
		Found:     true,
		URL:       "https://www.justwatch.com/se/film/dune-2021",
		Offers:    []cachedOffer{{Provider: "Old Provider", Kind: "stream", Label: "Stream"}},
	}
	c3, err := a2.sectionCard(context.Background(), job)
	if err != nil {
		t.Fatalf("stale fallback: %v", err)
	}
	if c3 == nil || !strings.Contains(c3.Rows[0].Text, "Old Provider") {
		t.Fatalf("stale card %+v", c3)
	}
}
