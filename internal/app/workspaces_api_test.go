// This file tests the workspaces API through the running app: the rules for
// names and instructions, unknown ids, moving chats, deleting a workspace
// while keeping its chats, and that workspace instructions reach the chat
// agent of a member chat only and never a worker.
package app

import (
	"net/http"
	"strings"
	"testing"
)

// wsJSON is the part of a workspace reply the tests read.
type wsJSON struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Instructions *string `json:"instructions"`
}

// convWorkspaces maps each listed conversation id to its workspace id ("" for none).
func convWorkspaces(t *testing.T, c *client) map[string]string {
	t.Helper()
	var list struct {
		Conversations []struct {
			ID        string  `json:"id"`
			Workspace *string `json:"workspace_id"`
		} `json:"conversations"`
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/conversations", nil), &list)
	out := map[string]string{}
	for _, conv := range list.Conversations {
		out[conv.ID] = ""
		if conv.Workspace != nil {
			out[conv.ID] = *conv.Workspace
		}
	}
	return out
}

// TestWorkspacesAPI walks create, read, update, delete and moving chats.
func TestWorkspacesAPI(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	marker := map[string]string{"X-Falco-Request": "1", "Origin": c.origin, "Content-Type": "application/json"}
	for _, call := range [][2]string{{"GET", "/api/workspaces"}, {"POST", "/api/workspaces"}, {"PUT", "/api/workspaces/" + strings.Repeat("a", 32)},
		{"DELETE", "/api/workspaces/" + strings.Repeat("a", 32)}, {"PUT", "/api/conversations/" + strings.Repeat("a", 32) + "/workspace"}} {
		if res, _ := c.raw(call[0], call[1], marker, "{}"); res.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s anonymous: %d", call[0], call[1], res.StatusCode)
		}
	}
	c.login(true)
	if res, _ := c.raw("POST", "/api/workspaces", marker, `{"name":"X"}`); res.StatusCode != http.StatusForbidden {
		t.Errorf("create without CSRF token: %d", res.StatusCode)
	}

	var ws wsJSON
	decode(t, c.must(http.StatusCreated, "POST", "/api/workspaces", map[string]string{"name": "  Home  ", "instructions": "Be brief."}), &ws)
	if ws.Name != "Home" || ws.Instructions == nil || *ws.Instructions != "Be brief." {
		t.Fatalf("created: %+v", ws)
	}
	// Bad input, duplicates (ignoring case) and unknown ids.
	for _, body := range []map[string]string{{"name": ""}, {"name": "a\nb"}, {"name": strings.Repeat("n", 81)},
		{"name": "ok", "instructions": strings.Repeat("i", 16385)}, {"name": "ok", "instructions": "nul\u0000"}} {
		c.must(http.StatusBadRequest, "POST", "/api/workspaces", body)
	}
	c.must(http.StatusBadRequest, "POST", "/api/workspaces", map[string]any{"name": "ok", "extra": 1})
	c.must(http.StatusConflict, "POST", "/api/workspaces", map[string]string{"name": "hOME"})
	for _, id := range []string{strings.Repeat("a", 32), "bad id", "../x"} {
		c.must(http.StatusNotFound, "GET", "/api/workspaces/"+id, nil)
		c.must(http.StatusNotFound, "PUT", "/api/workspaces/"+id, map[string]string{"name": "z"})
		c.must(http.StatusNotFound, "DELETE", "/api/workspaces/"+id, nil)
	}

	// The list leaves instructions out but reports their size.
	var other wsJSON
	decode(t, c.must(http.StatusCreated, "POST", "/api/workspaces", map[string]string{"name": "Away"}), &other)
	listed := c.must(http.StatusOK, "GET", "/api/workspaces", nil)
	if strings.Contains(listed, "Be brief.") || !strings.Contains(listed, `"instructions_bytes":9`) ||
		strings.Index(listed, "Away") > strings.Index(listed, "Home") {
		t.Fatalf("list: %s", listed)
	}

	// Update: partial changes keep the other field; names stay unique.
	decode(t, c.must(http.StatusOK, "PUT", "/api/workspaces/"+ws.ID, map[string]string{"name": "Home base"}), &ws)
	if ws.Name != "Home base" || *ws.Instructions != "Be brief." {
		t.Fatalf("rename: %+v", ws)
	}
	decode(t, c.must(http.StatusOK, "PUT", "/api/workspaces/"+ws.ID, map[string]string{"instructions": ""}), &ws)
	if ws.Name != "Home base" || *ws.Instructions != "" {
		t.Fatalf("clear instructions: %+v", ws)
	}
	c.must(http.StatusConflict, "PUT", "/api/workspaces/"+ws.ID, map[string]string{"name": "AWAY"})
	c.must(http.StatusBadRequest, "PUT", "/api/workspaces/"+ws.ID, map[string]string{})

	// Chats: new ones can start in a workspace and be moved between them.
	var inWs, plain struct{ ID string }
	decode(t, c.must(http.StatusCreated, "POST", "/api/conversations", map[string]string{"workspace_id": ws.ID}), &inWs)
	decode(t, c.must(http.StatusCreated, "POST", "/api/conversations", nil), &plain)
	c.must(http.StatusNotFound, "POST", "/api/conversations", map[string]string{"workspace_id": strings.Repeat("b", 32)})
	if got := convWorkspaces(t, c); got[inWs.ID] != ws.ID || got[plain.ID] != "" || len(got) != 2 {
		t.Fatalf("after create: %v", got)
	}
	c.must(http.StatusOK, "PUT", "/api/conversations/"+plain.ID+"/workspace", map[string]any{"workspace_id": other.ID})
	c.must(http.StatusNotFound, "PUT", "/api/conversations/"+plain.ID+"/workspace", map[string]any{"workspace_id": strings.Repeat("b", 32)})
	c.must(http.StatusNotFound, "PUT", "/api/conversations/"+strings.Repeat("c", 32)+"/workspace", map[string]any{"workspace_id": ws.ID})
	c.must(http.StatusBadRequest, "PUT", "/api/conversations/"+plain.ID+"/workspace", map[string]any{})
	c.must(http.StatusBadRequest, "PUT", "/api/conversations/"+plain.ID+"/workspace", map[string]any{"workspace_id": 5})
	if got := convWorkspaces(t, c); got[plain.ID] != other.ID {
		t.Fatalf("after move: %v", got)
	}

	// Deleting a workspace keeps its chats and moves them to none.
	c.must(http.StatusNoContent, "DELETE", "/api/workspaces/"+other.ID, nil)
	c.must(http.StatusNotFound, "GET", "/api/workspaces/"+other.ID, nil)
	if got := convWorkspaces(t, c); len(got) != 2 || got[plain.ID] != "" || got[inWs.ID] != ws.ID {
		t.Fatalf("after delete: %v", got)
	}
	c.must(http.StatusOK, "PUT", "/api/conversations/"+inWs.ID+"/workspace", map[string]any{"workspace_id": nil})
	if got := convWorkspaces(t, c); got[inWs.ID] != "" {
		t.Fatalf("moved to none: %v", got)
	}
}

// TestWorkspaceInstructionsReachOnlyTheChatAgent runs real chats through the
// scripted provider: the workspace text must be in the request of a chat in
// that workspace, absent from other chats, and absent from every worker request,
// as must the personality and general instructions.
func TestWorkspaceInstructionsReachOnlyTheChatAgent(t *testing.T) {
	sc, provider := newScript(t)
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	defer sc.free()
	c := s.c
	c.login(true)
	configure(t, c, provider.URL)
	c.must(http.StatusOK, "PUT", "/api/instructions", map[string]string{"personality": "PERSONA-MARKER", "general_instructions": "GENERAL-MARKER", "timezone": "", "location": ""})
	var ws wsJSON
	decode(t, c.must(http.StatusCreated, "POST", "/api/workspaces", map[string]string{"name": "Marked", "instructions": "WORKSPACE-MARKER"}), &ws)
	var member struct{ ID string }
	decode(t, c.must(http.StatusCreated, "POST", "/api/conversations", map[string]string{"workspace_id": ws.ID}), &member)
	c.must(http.StatusAccepted, "POST", "/api/conversations/"+member.ID+"/messages", map[string]string{"content": "SCENARIO:block in workspace"})
	outsider := chat(t, c, "SCENARIO:block outside")
	eventually(t, "both chats and workers seen", func() bool {
		seen := map[string]bool{}
		for _, body := range sc.bodies() {
			seen["in workspace"] = seen["in workspace"] || strings.Contains(body, "block in workspace")
			seen["outside"] = seen["outside"] || strings.Contains(body, "block outside")
		}
		return seen["in workspace"] && seen["outside"] && len(sc.workerBodies()) >= 2
	})

	var withMarker, without int
	for _, body := range sc.bodies() {
		switch {
		case strings.Contains(body, "block in workspace") && strings.Contains(body, "WORKSPACE-MARKER"):
			withMarker++
		case strings.Contains(body, "block outside") && !strings.Contains(body, "WORKSPACE-MARKER"):
			without++
		case strings.Contains(body, "WORKSPACE-MARKER"):
			t.Fatalf("workspace text sent to a chat outside the workspace (%s)", outsider)
		}
	}
	if withMarker == 0 || without == 0 {
		t.Fatalf("member requests with text: %d, outsider requests without: %d", withMarker, without)
	}
	for _, body := range sc.workerBodies() {
		for _, marker := range []string{"WORKSPACE-MARKER", "PERSONA-MARKER", "GENERAL-MARKER"} {
			if strings.Contains(body, marker) {
				t.Fatalf("worker request contains %s", marker)
			}
		}
	}
}
