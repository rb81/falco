// Tests for in-app notifications and the conversation list states: a finished
// reply creates a notification, the chat needs attention until it is seen, and
// notifications can be marked read and deleted.
package app

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestNotificationsAndAttention runs one chat and checks the reply
// notification, the "attention" list state, and every notification action.
func TestNotificationsAndAttention(t *testing.T) {
	var calls atomic.Int64
	provider := fakeProvider(t, &calls)
	defer provider.Close()
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	configure(t, c, provider.URL)

	id := chat(t, c, "please look something up")
	waitFor(t, c, id, "All done")

	type list struct {
		Notifications []struct {
			ID   int64  `json:"id"`
			Kind string `json:"kind"`
			Read bool   `json:"read"`
		} `json:"notifications"`
		Unread int `json:"unread"`
	}
	read := func() list {
		var l list
		if err := json.Unmarshal([]byte(c.must(http.StatusOK, "GET", "/api/notifications", nil)), &l); err != nil {
			t.Fatal(err)
		}
		return l
	}
	// The reply notification is written when the run finishes, which can be a
	// moment after the text appears.
	var l list
	for i := 0; i < 100; i++ {
		if l = read(); l.Unread > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if l.Unread == 0 || l.Notifications[0].Kind != "reply" {
		t.Fatalf("want an unread reply notification, got %+v", l)
	}

	if got := c.must(http.StatusOK, "GET", "/api/conversations", nil); !strings.Contains(got, `"display":"attention"`) {
		t.Fatalf("chat should need attention: %s", got)
	}
	c.must(http.StatusOK, "POST", "/api/conversations/"+id+"/seen", nil)
	if got := c.must(http.StatusOK, "GET", "/api/conversations", nil); !strings.Contains(got, `"display":"idle"`) {
		t.Fatalf("seen chat should be idle: %s", got)
	}
	if l = read(); l.Notifications[0].Kind != "reply" || !l.Notifications[0].Read {
		t.Fatalf("viewing the chat should read its reply notification: %+v", l)
	}

	// A finished task cannot be resumed; only limit-hit or interrupted ones can.
	if ws := workerList(t, c); len(ws) > 0 {
		c.must(http.StatusConflict, "POST", "/api/workers/"+ws[0].ID+"/resume", nil)
		c.must(http.StatusOK, "GET", "/api/workers/"+ws[0].ID+"/usage", nil)
	}

	c.must(http.StatusOK, "POST", "/api/notifications/read-all", nil)
	c.must(http.StatusOK, "DELETE", "/api/notifications/"+strconv.FormatInt(l.Notifications[0].ID, 10), nil)
	if l = read(); len(l.Notifications) != 1 || l.Notifications[0].Kind == "reply" {
		t.Fatalf("notification should be deleted: %+v", l)
	}
	c.must(http.StatusOK, "DELETE", "/api/notifications", nil)
	if l = read(); len(l.Notifications) != 0 {
		t.Fatalf("delete all should empty the bell: %+v", l)
	}
}
