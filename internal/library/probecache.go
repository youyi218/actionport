package library

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"dji-preview/internal/ff"
)

// CachedProber remembers probe results on disk, keyed by path, size and
// modification time, so rescanning a card is instant.
type CachedProber struct {
	Inner Prober
	File  string

	mu      sync.Mutex
	entries map[string]ff.ProbeResult
	dirty   bool
}

// cacheVersion prefixes keys; bumping it makes every file be probed again
// when ProbeResult gains fields. v2 added the video stream.
const cacheVersion = "v2|"

// NewCachedProber loads the cache file if present, dropping entries written
// by an older version.
func NewCachedProber(inner Prober, file string) *CachedProber {
	c := &CachedProber{Inner: inner, File: file, entries: map[string]ff.ProbeResult{}}
	if b, err := os.ReadFile(file); err == nil {
		_ = json.Unmarshal(b, &c.entries)
	}
	for k := range c.entries {
		if !strings.HasPrefix(k, cacheVersion) {
			delete(c.entries, k)
			c.dirty = true
		}
	}
	return c
}

func cacheKey(path string) (string, bool) {
	st, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("%s%s|%d|%d", cacheVersion, path, st.Size(), st.ModTime().UnixNano()), true
}

// Probe returns a cached result or asks Inner.
func (c *CachedProber) Probe(ctx context.Context, path string) (ff.ProbeResult, error) {
	key, ok := cacheKey(path)
	if ok {
		c.mu.Lock()
		r, hit := c.entries[key]
		c.mu.Unlock()
		if hit {
			return r, nil
		}
	}
	r, err := c.Inner.Probe(ctx, path)
	if err == nil && ok {
		c.mu.Lock()
		c.entries[key] = r
		c.dirty = true
		c.mu.Unlock()
	}
	return r, err
}

// Save writes the cache if it changed.
func (c *CachedProber) Save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.dirty {
		return nil
	}
	b, err := json.Marshal(c.entries)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.File), 0o755); err != nil {
		return err
	}
	tmp := c.File + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	c.dirty = false
	return os.Rename(tmp, c.File)
}
