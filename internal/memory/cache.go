// This file is the short-lived memory cache. When memories are suggested with a
// user message, their full text is kept here for that conversation so the agent
// can open one at once with the memory tool's read action. The cache is capped in entries and
// bytes, keeps the newest and most relevant memories, and forgets a memory the
// moment it is edited, archived or deleted. It lives in process memory only.
package memory

import (
	"container/list"
	"sync"
)

// Cache limits.
const (
	// CacheEntries is the most memories held per conversation.
	CacheEntries = 10
	// cacheBytes is the most text held per conversation.
	cacheBytes = 32 << 10
	// cacheConversations is how many conversations keep a cache; the least
	// recently used one is dropped first.
	cacheConversations = 64
)

// entry is one cached memory.
type entry struct {
	m     Memory
	score float32
	seq   uint64
}

// convCache is one conversation's entries.
type convCache struct {
	id      string
	entries map[int64]*entry
}

// cache holds the per-conversation caches. It is safe for concurrent use.
type cache struct {
	mu    sync.Mutex
	order *list.List // most recently used first; values are *convCache
	byID  map[string]*list.Element
	seq   uint64
	gen   uint64 // bumped by every evict, so a slow suggestion cannot cache a memory that changed meanwhile
}

// generation returns the current change counter.
func (c *cache) generation() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen
}

// newCache returns an empty cache.
func newCache() *cache {
	return &cache{order: list.New(), byID: map[string]*list.Element{}}
}

// conv returns (creating if needed) a conversation's cache and marks it used.
func (c *cache) conv(id string) *convCache {
	if el, ok := c.byID[id]; ok {
		c.order.MoveToFront(el)
		return el.Value.(*convCache)
	}
	cc := &convCache{id: id, entries: map[int64]*entry{}}
	c.byID[id] = c.order.PushFront(cc)
	for c.order.Len() > cacheConversations {
		last := c.order.Back()
		delete(c.byID, last.Value.(*convCache).id)
		c.order.Remove(last)
	}
	return cc
}

// put adds memories to a conversation's cache, then trims it: the lowest score
// goes first, and among equals the oldest. gen is the counter read before the
// memories were loaded; if any memory changed since, nothing is cached.
func (c *cache) put(conv string, ms []Memory, scores []float32, gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return
	}
	cc := c.conv(conv)
	for i, m := range ms {
		c.seq++
		cc.entries[m.ID] = &entry{m: m, score: scores[i], seq: c.seq}
	}
	for len(cc.entries) > CacheEntries || cc.size() > cacheBytes {
		var worst *entry
		for _, e := range cc.entries {
			if worst == nil || e.score < worst.score || (e.score == worst.score && e.seq < worst.seq) {
				worst = e
			}
		}
		delete(cc.entries, worst.m.ID)
	}
}

// size is the cached text in bytes.
func (cc *convCache) size() int {
	n := 0
	for _, e := range cc.entries {
		n += len(e.m.text())
	}
	return n
}

// get returns a cached memory for a conversation.
func (c *cache) get(conv string, id int64) (Memory, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.byID[conv]; ok {
		if e, ok := el.Value.(*convCache).entries[id]; ok {
			return e.m, true
		}
	}
	return Memory{}, false
}

// has says whether a memory is already cached (so already suggested) here.
func (c *cache) has(conv string, id int64) bool {
	_, ok := c.get(conv, id)
	return ok
}

// evict removes a memory from every conversation.
func (c *cache) evict(id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	for _, el := range c.byID {
		delete(el.Value.(*convCache).entries, id)
	}
}

// Cached returns a memory from a conversation's cache, if it is there and has
// not ended since it was cached.
func (s *Service) Cached(conv string, id int64) (Memory, bool) {
	m, ok := s.cache.get(conv, id)
	if ok && m.ExpiresAt != nil && !m.ExpiresAt.After(s.now()) {
		s.cache.evict(id)
		return Memory{}, false
	}
	return m, ok
}
