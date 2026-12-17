// This file tests the worker's repeated-call check for alternating loops.
package runner

import "testing"

// TestRecordCall checks that a call seen threshold times in a short window is flagged.
func TestRecordCall(t *testing.T) {
	var recent []string
	var repeated bool
	for i, key := range []string{"a", "b", "a", "b", "a"} {
		recent, repeated = recordCall(recent, key, 3)
		if repeated != (i == 4) {
			t.Fatalf("call %d: repeated=%v", i, repeated)
		}
	}
}
