// Tests for the chat management routes: rename, stop, delete, retry and edit
// (rewind), plus the agent profile. They run through the real HTTP API with the
// fake provider from app_test.go.
package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// chatMessages returns the stored messages of a conversation.
func chatMessages(t *testing.T, c *client, id string) []struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	Content string `json:"content"`
} {
	t.Helper()
	var out struct {
		Messages []struct {
			ID      int64  `json:"id"`
			Kind    string `json:"kind"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(c.must(http.StatusOK, "GET", "/api/conversations/"+id+"/messages", nil)), &out); err != nil {
		t.Fatal(err)
	}
	return out.Messages
}

// TestManageConversation covers titles, retry, edit, stop and delete.
func TestManageConversation(t *testing.T) {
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

	// Token usage is recorded per conversation; prices need the OpenRouter list
	// and are simply absent when it cannot be reached.
	var use struct {
		Models []struct {
			Model string `json:"model"`
			Input int64  `json:"input_tokens"`
			Calls int64  `json:"calls"`
		} `json:"models"`
		ContextUsed int64 `json:"context_used"`
	}
	if err := json.Unmarshal([]byte(c.must(http.StatusOK, "GET", "/api/conversations/"+id+"/usage", nil)), &use); err != nil {
		t.Fatal(err)
	}
	if len(use.Models) == 0 || use.Models[0].Calls == 0 || use.Models[0].Input == 0 || use.ContextUsed == 0 {
		t.Fatalf("usage not recorded: %+v", use)
	}
	c.must(http.StatusBadRequest, "GET", "/api/model-info", nil)

	// A chosen context size is saved for a model and reported as the window;
	// a bad size or unknown provider is refused.
	c.must(http.StatusBadRequest, "PUT", "/api/models/context-window", map[string]any{"instance_id": "p1", "model": "good", "tokens": 12})
	c.must(http.StatusBadRequest, "PUT", "/api/models/context-window", map[string]any{"instance_id": "missing", "model": "good", "tokens": 50000})
	c.must(http.StatusOK, "PUT", "/api/models/context-window", map[string]any{"instance_id": "p1", "model": "good", "tokens": 50000})
	if got := c.must(http.StatusOK, "GET", "/api/model-info?provider=p1&model=good", nil); !strings.Contains(got, `"source":"override"`) || !strings.Contains(got, `"tokens":50000`) {
		t.Fatalf("window not reported: %s", got)
	}

	// The list shows the first message as the title until a name is set.
	if got := c.must(http.StatusOK, "GET", "/api/conversations", nil); !strings.Contains(got, "please look something up") {
		t.Fatalf("automatic title missing: %s", got)
	}
	c.must(http.StatusOK, "PUT", "/api/conversations/"+id, map[string]string{"title": "My chat"})
	if got := c.must(http.StatusOK, "GET", "/api/conversations", nil); !strings.Contains(got, "My chat") {
		t.Fatalf("custom title missing: %s", got)
	}

	// Retry: rewinding to the first user turn without text runs the same message again.
	msgs := chatMessages(t, c, id)
	if msgs[0].Kind != "user" {
		t.Fatalf("first message is %q", msgs[0].Kind)
	}
	first := msgs[0].ID
	c.must(http.StatusAccepted, "POST", "/api/conversations/"+id+"/rewind", map[string]any{"from": first})
	waitFor(t, c, id, "All done")
	if n := strings.Count(strings.Join(contents(chatMessages(t, c, id)), "\n"), "please look something up"); n != 1 {
		t.Fatalf("retry should leave one copy of the question, got %d", n)
	}

	// Edit: new text replaces the old message and everything after it.
	first = chatMessages(t, c, id)[0].ID
	c.must(http.StatusAccepted, "POST", "/api/conversations/"+id+"/rewind", map[string]any{"from": first, "content": "look up something else"})
	waitFor(t, c, id, "something else")
	if all := strings.Join(contents(chatMessages(t, c, id)), "\n"); strings.Contains(all, "please look something up") {
		t.Fatalf("old message survived an edit: %s", all)
	}

	// Only user messages can be rewound; unknown ones are refused.
	c.must(http.StatusBadRequest, "POST", "/api/conversations/"+id+"/rewind", map[string]any{"from": 999999})

	// Stop on an idle chat is harmless.
	if got := c.must(http.StatusOK, "POST", "/api/conversations/"+id+"/stop", nil); !strings.Contains(got, `"stopped":false`) {
		t.Fatalf("stop on idle: %s", got)
	}

	// Delete removes it for good.
	c.must(http.StatusNoContent, "DELETE", "/api/conversations/"+id, nil)
	if got := c.must(http.StatusOK, "GET", "/api/conversations", nil); strings.Contains(got, id) {
		t.Fatalf("deleted chat still listed: %s", got)
	}
	c.must(http.StatusNotFound, "GET", "/api/conversations/"+id+"/messages", nil)
}

// contents lists the text of messages.
func contents(m []struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	Content string `json:"content"`
}) []string {
	var out []string
	for _, x := range m {
		out = append(out, x.Content)
	}
	return out
}

// TestAgentProfile checks that name and description are saved and validated.
func TestAgentProfile(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	c.must(http.StatusOK, "PUT", "/api/instructions", map[string]string{"personality": "", "general_instructions": "", "agent_name": "Ada", "agent_description": "Helps with research"})
	if got := c.must(http.StatusOK, "GET", "/api/instructions", nil); !strings.Contains(got, `"agent_name":"Ada"`) || !strings.Contains(got, "Helps with research") {
		t.Fatalf("profile not saved: %s", got)
	}
	c.must(http.StatusBadRequest, "PUT", "/api/instructions", map[string]string{"personality": "", "general_instructions": "", "agent_name": strings.Repeat("x", 81), "agent_description": ""})
	// Timezone and location are saved, and bad values are refused.
	c.must(http.StatusOK, "PUT", "/api/instructions", map[string]string{"timezone": "Europe/London", "location": "Leeds, UK"})
	if got := c.must(http.StatusOK, "GET", "/api/instructions", nil); !strings.Contains(got, `"timezone":"Europe/London"`) || !strings.Contains(got, "Leeds, UK") {
		t.Fatalf("context not saved: %s", got)
	}
	c.must(http.StatusBadRequest, "PUT", "/api/instructions", map[string]string{"timezone": "Mars/Base"})
	c.must(http.StatusBadRequest, "PUT", "/api/instructions", map[string]string{"location": "a\nb"})
}

// TestStaticFiles checks that every script and the stylesheet are served.
func TestStaticFiles(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	for _, p := range []string{"/", "/app.js", "/app.css", "/ui.js", "/ui-components.js", "/ui-listbox.js", "/ui-format.js", "/ui-dialogs.js", "/ui-markdown.js", "/chat-list.js", "/chat-steps.js", "/chat.js", "/settings-common.js", "/settings-agent.js", "/settings-models.js", "/settings-providers.js", "/settings-workers.js", "/settings-tools.js", "/settings-accounts.js", "/settings-plugins.js", "/settings-skills.js", "/settings-advanced.js", "/settings.js", "/tasks.js", "/pages.js", "/notes.js"} {
		if code, _ := s.c.do("GET", p, nil); code != http.StatusOK {
			t.Errorf("%s: %d", p, code)
		}
	}
}
