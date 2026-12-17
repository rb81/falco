// This file tests the bulk chat endpoints through the running app: moving many
// chats into or out of a workspace and deleting many chats, each all or nothing,
// with the same login and request-marker rules as the single-chat endpoints.
package app

import (
	"net/http"
	"strings"
	"testing"
)

// TestBulkConversations covers bulk move and bulk delete: authentication, bad
// and oversized lists, atomic failure on an unknown chat or workspace, and the
// successful cases.
func TestBulkConversations(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	marker := map[string]string{"X-Falco-Request": "1", "Origin": c.origin, "Content-Type": "application/json"}
	for _, path := range []string{"/api/conversations/bulk/move", "/api/conversations/bulk/delete"} {
		if res, _ := c.raw("POST", path, marker, `{"ids":[]}`); res.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s anonymous: %d", path, res.StatusCode)
		}
	}
	c.login(true)
	if res, _ := c.raw("POST", "/api/conversations/bulk/delete", marker, `{"ids":["`+strings.Repeat("a", 32)+`"]}`); res.StatusCode != http.StatusForbidden {
		t.Errorf("bulk delete without CSRF token: %d", res.StatusCode)
	}

	var ws wsJSON
	decode(t, c.must(http.StatusCreated, "POST", "/api/workspaces", map[string]string{"name": "Home"}), &ws)
	newChat := func() string {
		var out struct{ ID string }
		decode(t, c.must(http.StatusCreated, "POST", "/api/conversations", nil), &out)
		return out.ID
	}
	a, b, d := newChat(), newChat(), newChat()
	missing := strings.Repeat("c", 32)

	// Bad lists: empty, malformed id, more than 200.
	tooMany := make([]string, 201)
	for i := range tooMany {
		tooMany[i] = a
	}
	for _, ids := range [][]string{nil, {}, {"nope"}, tooMany} {
		c.must(http.StatusBadRequest, "POST", "/api/conversations/bulk/move", map[string]any{"ids": ids, "workspace_id": ws.ID})
		c.must(http.StatusBadRequest, "POST", "/api/conversations/bulk/delete", map[string]any{"ids": ids})
	}
	c.must(http.StatusBadRequest, "POST", "/api/conversations/bulk/move", map[string]any{"ids": []string{a}})
	c.must(http.StatusBadRequest, "POST", "/api/conversations/bulk/move", map[string]any{"ids": []string{a}, "workspace_id": 5})

	// Move: an unknown chat or workspace changes nothing.
	c.must(http.StatusNotFound, "POST", "/api/conversations/bulk/move", map[string]any{"ids": []string{a, missing}, "workspace_id": ws.ID})
	c.must(http.StatusNotFound, "POST", "/api/conversations/bulk/move", map[string]any{"ids": []string{a}, "workspace_id": strings.Repeat("b", 32)})
	if got := convWorkspaces(t, c); got[a] != "" || got[b] != "" || got[d] != "" {
		t.Fatalf("failed moves changed something: %v", got)
	}
	// Move in, repeats are ignored, then out again with null and with "".
	c.must(http.StatusOK, "POST", "/api/conversations/bulk/move", map[string]any{"ids": []string{a, b, a}, "workspace_id": ws.ID})
	if got := convWorkspaces(t, c); got[a] != ws.ID || got[b] != ws.ID || got[d] != "" {
		t.Fatalf("after move in: %v", got)
	}
	c.must(http.StatusOK, "POST", "/api/conversations/bulk/move", map[string]any{"ids": []string{a}, "workspace_id": nil})
	c.must(http.StatusOK, "POST", "/api/conversations/bulk/move", map[string]any{"ids": []string{b}, "workspace_id": ""})
	if got := convWorkspaces(t, c); got[a] != "" || got[b] != "" {
		t.Fatalf("after move out: %v", got)
	}

	// Delete: an unknown chat deletes nothing; otherwise all go.
	c.must(http.StatusNotFound, "POST", "/api/conversations/bulk/delete", map[string]any{"ids": []string{a, missing}})
	if got := convWorkspaces(t, c); len(got) != 3 {
		t.Fatalf("failed delete removed chats: %v", got)
	}
	c.must(http.StatusOK, "POST", "/api/conversations/bulk/delete", map[string]any{"ids": []string{a, b}})
	got := convWorkspaces(t, c)
	if _, ok := got[a]; ok || len(got) != 1 {
		t.Fatalf("after delete: %v", got)
	}
	if _, ok := got[d]; !ok {
		t.Fatalf("the chat that was not named is gone: %v", got)
	}
	c.must(http.StatusNotFound, "GET", "/api/conversations/"+a+"/messages", nil)
	c.must(http.StatusOK, "PUT", "/api/conversations/"+d+"/workspace", map[string]any{"workspace_id": ws.ID})
}
