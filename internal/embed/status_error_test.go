// This test checks how search status handles an unreadable database.
package embed

import (
	"context"
	"testing"
)

// TestMeaningStatusReportsReadFailure avoids claiming embeddings are off.
func TestMeaningStatusReportsReadFailure(t *testing.T) {
	s, _, _ := fixture(t)
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	if got := s.MeaningStatus(context.Background()); got.State != MeaningUnavailable {
		t.Fatalf("status on read failure: %+v", got)
	}
}
