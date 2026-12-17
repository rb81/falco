// This file tests how the stored-result chunk size follows the model window.
package app

import "testing"

// TestChunkTokens checks that small windows shrink chunks, large windows keep
// the saved size, and chunks never drop below the minimum.
func TestChunkTokens(t *testing.T) {
	for _, c := range []struct{ setting, window, want int }{
		{2000, 8192, 1024},
		{2000, 1_000_000, 2000},
		{2000, 400, 100},
	} {
		if got := chunkTokens(c.setting, c.window); got != c.want {
			t.Errorf("chunkTokens(%d, %d) = %d, want %d", c.setting, c.window, got, c.want)
		}
	}
}
