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
type cache[T any] struct {
	mu  sync.Mutex
	m   map[string]entry[T]
	max int
}

func newCache[T any](max int) *cache[T] {
	return &cache[T]{m: map[string]entry[T]{}, max: max}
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
				delete(c.m, k)
				continue
			}
			if oldest == "" || v.at.Before(c.m[oldest].at) {
				oldest = k
			}
		}
		if len(c.m) >= c.max && oldest != "" {
			delete(c.m, oldest)
		}
	}
	c.m[key] = e
}

func (c *cache[T]) drop(key string) {
	c.mu.Lock()
	delete(c.m, key)
	c.mu.Unlock()
}

func (c *cache[T]) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}
