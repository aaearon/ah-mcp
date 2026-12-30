package tools

import (
	"fmt"
	"sync"
	"time"
)

const (
	CacheTTLSearch  = 5 * time.Minute
	CacheTTLProduct = 10 * time.Minute
	// Bonus offers are stable within a week and expensive to fetch: one request per
	// category, about 25 of them.
	CacheTTLBonus = 30 * time.Minute
)

type cacheEntry struct {
	data      []byte
	expiresAt time.Time
}

// Cache is a simple in-memory TTL cache storing serialised JSON bytes.
type Cache struct {
	mu      sync.Mutex
	entries map[string]cacheEntry
}

// GlobalCache is the shared cache instance used by all tool handlers.
var GlobalCache = &Cache{entries: make(map[string]cacheEntry)}

// Get returns cached bytes for key. Returns nil, false on miss or expiry.
func (c *Cache) Get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || time.Now().After(e.expiresAt) {
		delete(c.entries, key)
		return nil, false
	}
	return e.data, true
}

// Set stores data under key with the given TTL.
func (c *Cache) Set(key string, data []byte, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = cacheEntry{data: data, expiresAt: time.Now().Add(ttl)}
}

// Invalidate removes all entries whose key starts with prefix.
func (c *Cache) Invalidate(prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.entries {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			delete(c.entries, k)
		}
	}
}

// Cache key helpers.

func SearchCacheKey(query string, limit int, bonus bool) string {
	return fmt.Sprintf("search:%s:%d:%t", query, limit, bonus)
}

func ProductCacheKey(id int, nutrition bool) string {
	return fmt.Sprintf("product:%d:%t", id, nutrition)
}

// BonusCacheKey holds the start date, so that a new week never shows the old one.
func BonusCacheKey(periodStart string) string {
	return "bonus_offers:" + periodStart
}
