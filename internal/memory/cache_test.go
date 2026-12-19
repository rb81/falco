// Tests for the conversation cache's change counter: a memory that changed
// while a suggestion was being worked out must not be cached afterwards.
package memory

import "testing"

// TestStaleSuggestionIsNotCached checks put does nothing after an evict.
func TestStaleSuggestionIsNotCached(t *testing.T) {
	c := newCache()
	gen := c.generation()
	c.evict(1) // the memory was archived while the suggestion was being scored
	c.put("conv", []Memory{{ID: 1}}, []float32{0.9}, gen)
	if c.has("conv", 1) {
		t.Fatal("a stale memory was cached")
	}
	c.put("conv", []Memory{{ID: 2}}, []float32{0.9}, c.generation())
	if !c.has("conv", 2) {
		t.Fatal("a fresh memory was not cached")
	}
}
