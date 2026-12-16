// This file tests adding a plugin from a zip through the running app: review
// first, nothing stored until the user confirms, rejection leaves no trace,
// removal clears the plugin but keeps the install history.
package app

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"testing"
)

// uploadZip builds a plugin zip for the tests.
func uploadZip(t *testing.T, version, code string) []byte {
	t.Helper()
	src := "/*\n---\nid: mine\nname: My plugin\nversion: " + version + "\nadapter: inference\npurpose: Talk to a service.\nauthor: Example Maker\npublished: \"2026-01-31\"\npermissions:\n  helpers: [log]\n---\n*/\n" + code
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("plugin.js")
	_, _ = w.Write([]byte(src))
	_ = zw.Close()
	return buf.Bytes()
}

// postZip uploads raw zip bytes with the same headers the page sends.
func (c *client) postZip(path string, data []byte) (int, string) {
	c.t.Helper()
	req, _ := http.NewRequest("POST", c.base+path, bytes.NewReader(data))
	req.Header.Set("X-Falco-Request", "1")
	req.Header.Set("Content-Type", "application/zip")
	req.Header.Set("Origin", c.origin)
	req.Header.Set("X-Falco-CSRF", c.csrf)
	res, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// TestPluginUploadFlow covers upload, reject, confirm, update and removal.
func TestPluginUploadFlow(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	good := uploadZip(t, "1.0.0", "export async function run() { return 1 }")

	type up struct {
		Token  string `json:"token"`
		Review struct {
			Blocked bool   `json:"blocked"`
			Author  string `json:"author"`
		} `json:"review"`
	}
	upload := func(z []byte) up {
		code, body := c.postZip("/api/plugins/upload", z)
		if code != http.StatusOK {
			t.Fatalf("upload: %d %s", code, body)
		}
		var u up
		decode(t, body, &u)
		return u
	}
	listed := func() bool {
		var list struct {
			Plugins []struct {
				ID        string `json:"id"`
				Installed bool   `json:"installed"`
				Official  bool   `json:"official"`
			} `json:"plugins"`
		}
		decode(t, c.must(200, "GET", "/api/plugins", nil), &list)
		for _, p := range list.Plugins {
			if p.ID == "mine" && p.Installed {
				return !p.Official
			}
		}
		return false
	}

	// Rejecting stores nothing, and the token no longer works.
	u := upload(good)
	if u.Token == "" || u.Review.Blocked || u.Review.Author != "Example Maker" {
		t.Fatalf("review: %+v", u)
	}
	if listed() {
		t.Fatal("installed before confirmation")
	}
	c.must(http.StatusNoContent, "DELETE", "/api/plugins/upload/"+u.Token, nil)
	c.must(http.StatusNotFound, "POST", "/api/plugins/upload/"+u.Token+"/confirm", nil)
	if listed() {
		t.Fatal("installed after rejection")
	}

	// Bad packages are refused, and a blocked one is never staged.
	if code, _ := c.postZip("/api/plugins/upload", []byte("not a zip")); code != http.StatusBadRequest {
		t.Fatalf("bad zip: %d", code)
	}
	if b := upload(uploadZip(t, "1.0.0", "export function run(){ eval('1') }")); !b.Review.Blocked || b.Token != "" {
		t.Fatalf("blocked package staged: %+v", b)
	}

	// Confirming installs it; a repeat is blocked as already installed.
	u = upload(good)
	c.must(http.StatusOK, "POST", "/api/plugins/upload/"+u.Token+"/confirm", nil)
	if !listed() {
		t.Fatal("not installed")
	}
	if again := upload(good); !again.Review.Blocked {
		t.Fatal("same plugin accepted twice")
	}

	// A newer version updates it.
	u = upload(uploadZip(t, "1.1.0", "export async function run() { return 2 }"))
	c.must(http.StatusOK, "POST", "/api/plugins/upload/"+u.Token+"/confirm", nil)

	// Removal works for a third-party plugin and leaves the history.
	c.must(http.StatusNoContent, "DELETE", "/api/plugins/mine", nil)
	if listed() {
		t.Fatal("still installed after removal")
	}
	var n int
	if err := s.app.db.QueryRow(`SELECT COUNT(*) FROM plugin_events WHERE plugin_id='mine'`).Scan(&n); err != nil || n < 3 {
		t.Fatalf("events: %d %v", n, err)
	}
	if err := s.app.db.QueryRow(`SELECT COUNT(*) FROM plugin_files WHERE plugin_id='mine'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("files left: %d %v", n, err)
	}
}
