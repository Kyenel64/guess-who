package cards

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Cache persists topic -> candidates and name -> image lookups in one JSON
// file, so a repeated topic needs no LLM call and no image lookups.
type Cache struct {
	mu     sync.Mutex
	saveMu sync.Mutex // serializes file writes
	path   string
	data   cacheFile
}

type cacheFile struct {
	Topics map[string]*TopicEntry `json:"topics"`
	Images map[string]*ImageEntry `json:"images"`
}

type TopicEntry struct {
	Topic      string      `json:"topic"`
	Candidates []Candidate `json:"candidates"`
	UpdatedAt  time.Time   `json:"updatedAt"`
}

type ImageEntry struct {
	Image *Image `json:"image,omitempty"`
	// NotFound is set when every finder answered without error and none
	// had a usable picture.
	NotFound  bool      `json:"notFound,omitempty"`
	Rejected  []string  `json:"rejected,omitempty"` // URLs the vision check refused
	CheckedAt time.Time `json:"checkedAt"`
}

// notFoundTTL limits how long a "no image" result is trusted.
const notFoundTTL = 7 * 24 * time.Hour

// OpenCache loads path if it exists. An empty path gives a memory-only cache.
func OpenCache(path string) (*Cache, error) {
	c := &Cache{path: path, data: cacheFile{Topics: map[string]*TopicEntry{}, Images: map[string]*ImageEntry{}}}
	if path == "" {
		return c, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &c.data); err != nil {
		return nil, err
	}
	if c.data.Topics == nil {
		c.data.Topics = map[string]*TopicEntry{}
	}
	if c.data.Images == nil {
		c.data.Images = map[string]*ImageEntry{}
	}
	return c, nil
}

func (c *Cache) Topic(topic string) []Candidate {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.data.Topics[Normalize(topic)]; e != nil {
		return append([]Candidate(nil), e.Candidates...)
	}
	return nil
}

// AddTopic merges new candidates into the topic's pool.
func (c *Cache) AddTopic(topic string, cands []Candidate) {
	if c == nil || len(cands) == 0 {
		return
	}
	c.mu.Lock()
	key := Normalize(topic)
	e := c.data.Topics[key]
	if e == nil {
		e = &TopicEntry{Topic: topic}
		c.data.Topics[key] = e
	}
	seen := map[string]bool{}
	for _, x := range e.Candidates {
		seen[Normalize(x.Name)] = true
	}
	for _, x := range cands {
		if k := Normalize(x.Name); !seen[k] {
			seen[k] = true
			e.Candidates = append(e.Candidates, x)
		}
	}
	e.UpdatedAt = time.Now()
	c.mu.Unlock()
	c.save()
}

// Image returns the cached lookup for a name, or nil when unknown/stale.
func (c *Cache) Image(name string) *ImageEntry {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.data.Images[Normalize(name)]
	if e == nil {
		return nil
	}
	if e.NotFound && time.Since(e.CheckedAt) > notFoundTTL {
		return nil
	}
	cp := *e
	return &cp
}

func (c *Cache) PutImage(name string, e ImageEntry) {
	if c == nil {
		return
	}
	e.CheckedAt = time.Now()
	c.mu.Lock()
	c.data.Images[Normalize(name)] = &e
	c.mu.Unlock()
	c.save()
}

func (c *Cache) save() {
	if c.path == "" {
		return
	}
	c.saveMu.Lock()
	defer c.saveMu.Unlock()
	c.mu.Lock()
	b, err := json.MarshalIndent(c.data, "", " ")
	c.mu.Unlock()
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(c.path), 0o755)
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err == nil {
		_ = os.Rename(tmp, c.path)
	}
}
