package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"time"
)

type cacheEntry struct {
	FetchedAt time.Time     `json:"fetched_at"`
	Found     bool          `json:"found"`
	URL       string        `json:"url,omitempty"`
	Offers    []cachedOffer `json:"offers,omitempty"`
}

type cachedOffer struct {
	Provider string `json:"provider"`
	Kind     string `json:"kind"` // stream, rent, buy
	Label    string `json:"label"`
	Price    string `json:"price,omitempty"`
}

type offerCache struct {
	path    string
	entries map[string]cacheEntry
}

type cacheFile struct {
	Entries map[string]cacheEntry `json:"entries"`
}

func loadCache(path string) *offerCache {
	c := &offerCache{path: path, entries: map[string]cacheEntry{}}
	if path == "" {
		return c
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("read cache: %v", err)
		}
		return c
	}
	var f cacheFile
	if err := json.Unmarshal(b, &f); err != nil {
		log.Printf("read cache: %v", err)
		return c
	}
	if f.Entries != nil {
		c.entries = f.Entries
	}
	c.prune(30 * 24 * time.Hour)
	return c
}

func (c *offerCache) get(key string) (cacheEntry, bool) {
	e, ok := c.entries[key]
	return e, ok
}

func (c *offerCache) set(key string, e cacheEntry) {
	c.entries[key] = e
}

func (c *offerCache) prune(maxAge time.Duration) {
	cutoff := time.Now().Add(-maxAge)
	for k, e := range c.entries {
		if e.FetchedAt.Before(cutoff) {
			delete(c.entries, k)
		}
	}
}

func (c *offerCache) save() error {
	if c.path == "" {
		return nil
	}
	c.prune(30 * 24 * time.Hour)
	b, err := json.MarshalIndent(cacheFile{Entries: c.entries}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, c.path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
