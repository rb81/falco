// These tests verify actionable release errors without changing held file approvals.
package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/channel"
	"falco/internal/fileaccess"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/toolpolicy"
)

type releaseFiles struct{ err error }

type rejectReleaseEngine struct{}

func (rejectReleaseEngine) Call(context.Context, pluginrt.Call) (pluginrt.Response, error) {
	return pluginrt.Response{}, errors.New("unexpected plugin call")
}

func (rejectReleaseEngine) Close(context.Context) error { return nil }

func (f releaseFiles) Resolve(context.Context, fileaccess.Ref) (fileaccess.File, error) {
	return fileaccess.File{Name: "changed.pdf", MIME: "application/pdf", Data: []byte("x")}, f.err
}

func TestReleaseFileFailuresAreActionable(t *testing.T) {
	for _, test := range []struct {
		name   string
		err    error
		detail string
	}{
		{"changed", nil, "attachment changed"},
		{"deleted", fileaccess.ErrNotFound, "source was deleted"},
		{"unavailable", fileaccess.ErrUnavailable, "original is unavailable"},
		{"access", nil, "approved sending access"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			db, err := storage.Open(ctx, filepath.Join(dir, "test.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			keyDir := filepath.Join(dir, "keys")
			if err := os.Mkdir(keyDir, 0o700); err != nil {
				t.Fatal(err)
			}
			sec, err := secrets.Initialize(ctx, db, filepath.Join(keyDir, "master.key"))
			if err != nil {
				t.Fatal(err)
			}
			store := plugins.NewStore(db, sec, skills.New(db))
			source := "/*\n---\nid: file-channel\nname: File channel\nversion: 1.0.0\nadapter: channel\npurpose: Test files.\nidentifiers: [email]\nattachments: true\npermissions:\n  helpers: [log]\n---\n*/\nexport default {};"
			p, err := store.InstallBuiltIn(ctx, source)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{ID: "files", PluginID: p.ID,
				PluginVersion: p.Version, Name: "Files", Enabled: true, Deletable: true, Access: "send", ApprovePermissions: true}); err != nil {
				t.Fatal(err)
			}
			records := channel.NewStore(db)
			client := channel.New(rejectReleaseEngine{}, store, toolpolicy.NewStore(db), records, channel.Options{Files: releaseFiles{test.err}})
			if err := client.Sync(ctx, "files"); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte("x"))
			id, err := records.CreateMessage(ctx, channel.Message{PluginID: p.ID, InstanceID: "files", Direction: "out",
				Status: channel.MsgHeld, IdempotencyKey: "held-file", Attachments: []channel.SendFile{{
					Source: "library", ID: strings.Repeat("a", 32), Name: "original.pdf", MIME: "application/pdf",
					Size: 1, SHA256: hex.EncodeToString(sum[:]), Data: []byte("x"),
				}}})
			if err != nil {
				t.Fatal(err)
			}
			if test.name == "access" {
				if err := store.SetAccess(ctx, "files", "read"); err != nil {
					t.Fatal(err)
				}
			}
			server := &Server{d: Deps{Channel: client}}
			request := httptest.NewRequest("POST", fmt.Sprintf("/api/channel-messages/%d/release", id), strings.NewReader(`{}`))
			request.SetPathValue("id", fmt.Sprint(id))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.releaseMessage(response, request)
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), test.detail) {
				t.Fatalf("release=%d %s", response.Code, response.Body.String())
			}
			message, err := records.GetMessage(ctx, id)
			if err != nil || message.Status != channel.MsgHeld {
				t.Fatalf("failed preflight consumed approval: %+v %v", message, err)
			}
		})
	}
}

// TestReplacementReviewTokenBindsContentAndSession rejects changed previews.
func TestReplacementReviewTokenBindsContentAndSession(t *testing.T) {
	server := &Server{cookie: "session"}
	request := httptest.NewRequest("POST", "/", nil)
	request.AddCookie(&http.Cookie{Name: "session", Value: "session-one"})
	input := replacementIn{AccountID: "one", Title: "Title", LocalTime: "2030-01-01T10:00", TimeZone: "UTC",
		Message: []byte(`{"body":"reviewed","recipients":[]}`)}
	token, err := server.replacementToken(request, 5, input, "2030-01-01T10:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	input.ReviewToken = token
	if !server.validReplacementToken(request, 5, input, "2030-01-01T10:00:00Z") {
		t.Fatal("fresh review token was rejected")
	}
	changed := input
	changed.Message = []byte(`{"body":"different","recipients":[]}`)
	if server.validReplacementToken(request, 5, changed, "2030-01-01T10:00:00Z") || server.validReplacementToken(request, 6, input, "2030-01-01T10:00:00Z") ||
		server.validReplacementToken(request, 5, input, "2030-01-01T11:00:00Z") {
		t.Fatal("token accepted changed content or timer")
	}
	other := httptest.NewRequest("POST", "/", nil)
	other.AddCookie(&http.Cookie{Name: "session", Value: "session-two"})
	if server.validReplacementToken(other, 5, input, "2030-01-01T10:00:00Z") {
		t.Fatal("token accepted another session")
	}
	server.reviewKey[0] = 1
	if server.validReplacementToken(request, 5, input, "2030-01-01T10:00:00Z") {
		t.Fatal("token survived server key change")
	}
	input.ReviewToken = "1.AA"
	if server.validReplacementToken(request, 5, input, "2030-01-01T10:00:00Z") {
		t.Fatal("expired token was accepted")
	}
}
