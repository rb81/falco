// This file tests the autopilot API through the running app: it starts off,
// takes optional budgets, rejects bad ones, and Stop turns it off.
package app

import (
	"net/http"
	"testing"
)

// apJSON is the part of an autopilot reply the tests read.
type apJSON struct {
	Enabled   bool    `json:"enabled"`
	MaxTokens int64   `json:"max_tokens"`
	MaxHours  float64 `json:"max_hours"`
	Reason    string  `json:"reason"`
}

func TestAutopilotAPI(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	var conv struct {
		ID string `json:"id"`
	}
	decode(t, c.must(http.StatusCreated, "POST", "/api/conversations", map[string]string{}), &conv)
	path := "/api/conversations/" + conv.ID + "/autopilot"

	var got apJSON
	decode(t, c.must(http.StatusOK, "GET", path, nil), &got)
	if got.Enabled {
		t.Fatalf("autopilot must start off: %+v", got)
	}
	decode(t, c.must(http.StatusOK, "PUT", path, map[string]any{"enabled": true, "max_tokens": 5000, "max_hours": 2.5}), &got)
	if !got.Enabled || got.MaxTokens != 5000 || got.MaxHours != 2.5 {
		t.Fatalf("enabled with budgets: %+v", got)
	}
	c.must(http.StatusBadRequest, "PUT", path, map[string]any{"enabled": true, "max_tokens": -1})
	c.must(http.StatusBadRequest, "PUT", path, map[string]any{"enabled": true, "max_hours": 100000})
	c.must(http.StatusNotFound, "GET", "/api/conversations/"+"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"+"/autopilot", nil)

	c.must(http.StatusOK, "POST", "/api/conversations/"+conv.ID+"/stop", map[string]any{})
	decode(t, c.must(http.StatusOK, "GET", path, nil), &got)
	if got.Enabled || got.Reason == "" {
		t.Fatalf("Stop must turn autopilot off and say why: %+v", got)
	}
	decode(t, c.must(http.StatusOK, "PUT", path, map[string]any{"enabled": true}), &got)
	decode(t, c.must(http.StatusOK, "PUT", path, map[string]any{"enabled": false}), &got)
	if got.Enabled {
		t.Fatalf("turned off: %+v", got)
	}
}
