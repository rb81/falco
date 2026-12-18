// This test verifies that background indexing failures reach the application hub.
package app

import (
	"strings"
	"testing"
	"time"
)

// TestChatIndexerReportsToHub surfaces a failed indexing pass without stopping the app.
func TestChatIndexerReportsToHub(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	if _, err := s.app.DB.Exec(`DROP TABLE chat_index_progress`); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(s.app.Hub.LastError(""), "Chat search indexing failed") {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("indexing failure was not reported to the application")
}
