package controlplane

import (
	"sync"
	"time"
)

// entry is one cached answer: a value or an error, when it was asked, and how long it counts as fresh.
type entry[T any] struct {
	val   T
	err   error
	at    time.Time
	fresh time.Duration
}

// cache is a map with a cap. When it is full, a new entry first pushes out the entries older than staleMax, then,
// if it is still full, the oldest one. It is safe for concurrent use.
//
// A cache made with tags also keeps a second index (the change feed, #1548): each entry is filed under the tags its
// answer gives (a mailbox's or a tenant's store id, a domain), so dropTag finds every entry of a mailbox without
// knowing its keys, which for logins hold a password's HMAC.
type cache[T any] struct {
	mu   sync.Mutex
	m    map[string]entry[T]
	max  int
	tags func(key string, e entry[T]) []string
	idx  map[string]map[string]struct{} // tag -> keys
	of   map[string][]string            // key -> its tags
}

func newCache[T any](max int) *cache[T] {
	return &cache[T]{m: map[string]entry[T]{}, max: max}
}

// newTaggedCache is a cache with the second index; tags gives an entry's tags.
func newTaggedCache[T any](max int, tags func(key string, e entry[T]) []string) *cache[T] {
	return &cache[T]{m: map[string]entry[T]{}, max: max, tags: tags, idx: map[string]map[string]struct{}{}, of: map[string][]string{}}
}

func (c *cache[T]) get(key string) (entry[T], bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	return e, ok
}

func (c *cache[T]) put(key string, e entry[T]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.m[key]; !ok && len(c.m) >= c.max {
		var oldest string
		for k, v := range c.m {
			if e.at.Sub(v.at) >= staleMax {
				c.remove(k)
				continue
			}
			if oldest == "" || v.at.Before(c.m[oldest].at) {
				oldest = k
			}
		}
		if len(c.m) >= c.max && oldest != "" {
			c.remove(oldest)
		}
	}
	c.unindex(key)
	c.m[key] = e
	if c.tags != nil {
		tags := c.tags(key, e)
		c.of[key] = tags
		for _, t := range tags {
			keys := c.idx[t]
			if keys == nil {
				keys = map[string]struct{}{}
				c.idx[t] = keys
			}
			keys[key] = struct{}{}
		}
	}
}

func (c *cache[T]) drop(key string) {
	c.mu.Lock()
	c.remove(key)
	c.mu.Unlock()
}

// dropTag removes every entry filed under the tag and says how many went.
func (c *cache[T]) dropTag(tag string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	keys := c.idx[tag]
	n := 0
	for k := range keys {
		c.remove(k)
		n++
	}
	return n
}

// dropAll removes every entry (the change feed's reset).
func (c *cache[T]) dropAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m = map[string]entry[T]{}
	if c.tags != nil {
		c.idx = map[string]map[string]struct{}{}
		c.of = map[string][]string{}
	}
}

// remove deletes key and its index entries; the caller holds mu.
func (c *cache[T]) remove(key string) {
	delete(c.m, key)
	c.unindex(key)
}

func (c *cache[T]) unindex(key string) {
	if c.tags == nil {
		return
	}
	for _, t := range c.of[key] {
		if keys := c.idx[t]; keys != nil {
			delete(keys, key)
			if len(keys) == 0 {
				delete(c.idx, t)
			}
		}
	}
	delete(c.of, key)
}

func (c *cache[T]) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}
