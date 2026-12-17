// This file tests the repeated-call check: it must catch calls that alternate,
// not only identical calls in a row.
package orchestrator

import "testing"

// TestRecordCall checks that alternating loops are caught and varied work is not.
func TestRecordCall(t *testing.T) {
	var recent []string
	var repeated bool
	for i, key := range []string{"a", "b", "a", "b", "a"} {
		recent, repeated = recordCall(recent, key, 3)
		if repeated != (i == 4) {
			t.Fatalf("call %d: repeated=%v", i, repeated)
		}
	}
	recent = nil
	for _, key := range []string{"a", "b", "c", "a", "d", "e", "a"} {
		if recent, repeated = recordCall(recent, key, 3); repeated {
			t.Fatalf("varied calls flagged at %q", key)
		}
	}
}
