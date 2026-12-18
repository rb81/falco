// End-to-end test of file attachments: upload, send, show, serve and clean up.
package app

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"strings"
	"testing"
	"time"

	"falco/internal/library"
)

// TestAttachmentFlow uploads a picture, sends it with a message, checks the
// chip appears and the note stays hidden, then checks refusals and cleanup.
func TestAttachmentFlow(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	var conv struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(c.must(http.StatusCreated, "POST", "/api/conversations", nil)), &conv); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	hdr := map[string]string{"X-Falco-Request": "1", "Origin": c.origin, "X-Falco-CSRF": c.csrf}
	up := "/api/conversations/" + conv.ID + "/attachments?name=dot.png"

	res, body := c.raw("POST", up, hdr, buf.String())
	var att struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	}
	if res.StatusCode != http.StatusCreated || json.Unmarshal([]byte(body), &att) != nil || att.Kind != "image" {
		t.Fatalf("upload: %d %s", res.StatusCode, body)
	}
	if res, _ := c.raw("POST", up, hdr, "just text, not a file"); res.StatusCode == http.StatusCreated {
		t.Fatal("a plain text file was accepted")
	}
	c.must(http.StatusAccepted, "POST", "/api/conversations/"+conv.ID+"/messages",
		map[string]any{"content": "what is this?", "attachments": []string{att.ID}})
	// The same file cannot be sent twice.
	c.must(http.StatusBadRequest, "POST", "/api/conversations/"+conv.ID+"/messages",
		map[string]any{"content": "again", "attachments": []string{att.ID}})

	// The message is stored by the background run, so wait for it to appear.
	var msgs string
	for i := 0; i < 100; i++ {
		_, msgs = c.do("GET", "/api/conversations/"+conv.ID+"/messages", nil)
		if strings.Contains(msgs, `"dot.png"`) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(msgs, `"dot.png"`) || strings.Contains(msgs, "Attached files") {
		t.Fatalf("messages should show the chip and hide the note: %s", msgs)
	}
	if res, _ := c.raw("GET", "/api/attachments/"+att.ID, hdr, ""); res.StatusCode != http.StatusOK ||
		res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("serve picture: %d", res.StatusCode)
	}
	contentPath := "/api/attachments/" + att.ID + "/content"
	if res, body := c.raw("GET", contentPath, map[string]string{"Sec-Fetch-Site": "same-origin"}, ""); res.StatusCode != http.StatusOK ||
		!bytes.Equal([]byte(body), buf.Bytes()) || res.Header.Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment;") || res.Header.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("original download: %d %v", res.StatusCode, res.Header)
	}
	req, _ := http.NewRequest("GET", c.base+contentPath, nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	unauth, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	unauth.Body.Close()
	if unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated original: %d", unauth.StatusCode)
	}
	libFile, _, err := library.New(s.app.db).Add(context.Background(), "notes.txt", []byte("hello"), "")
	if err != nil {
		t.Fatal(err)
	}
	libPath := "/api/library/" + libFile.ID + "/content"
	if res, body := c.raw("GET", libPath, map[string]string{"Sec-Fetch-Site": "same-origin"}, ""); res.StatusCode != http.StatusOK || body != "hello" {
		t.Fatalf("same-origin library download: %d", res.StatusCode)
	}
	req, _ = http.NewRequest("GET", c.base+libPath, nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	unauth, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	unauth.Body.Close()
	if unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated library download: %d", unauth.StatusCode)
	}
	if res, _ := c.raw("GET", contentPath, map[string]string{"Sec-Fetch-Site": "cross-site"}, ""); res.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin original: %d", res.StatusCode)
	}
	if _, err := s.app.db.Exec(`DELETE FROM attachment_originals WHERE attachment_id = ?`, att.ID); err != nil {
		t.Fatal(err)
	}
	if res, _ := c.raw("GET", contentPath, hdr, ""); res.StatusCode != http.StatusGone {
		t.Fatalf("historical original: %d", res.StatusCode)
	}
	if res, body := c.raw("GET", "/api/attachments/"+att.ID+"?download=1", hdr, ""); res.StatusCode != http.StatusOK ||
		!bytes.Equal([]byte(body), buf.Bytes()) || res.Header.Get("Content-Type") != "application/octet-stream" ||
		!strings.Contains(res.Header.Get("Content-Disposition"), "processed-dot.png") {
		t.Fatalf("historical processed download: %d %v", res.StatusCode, res.Header)
	}
	card := c.must(http.StatusOK, "GET", "/api/refs/file/"+att.ID, nil)
	if !strings.Contains(card, "processed image available") || strings.Contains(card, contentPath) {
		t.Fatalf("historical reference: %s", card)
	}
	c.must(http.StatusNoContent, "DELETE", "/api/conversations/"+conv.ID, nil)
	if res, _ := c.raw("GET", "/api/attachments/"+att.ID, hdr, ""); res.StatusCode != http.StatusNotFound {
		t.Fatalf("picture survived its conversation: %d", res.StatusCode)
	}
	if res, _ := c.raw("GET", contentPath, hdr, ""); res.StatusCode != http.StatusNotFound {
		t.Fatalf("original survived its conversation: %d", res.StatusCode)
	}
}

// TestBuiltInWorkerListed checks the models reply always includes the
// built-in general worker, marked so the Workers tab can show it read-only.
func TestBuiltInWorkerListed(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	s.c.login(true)
	var m struct {
		Workers []struct {
			Name    string `json:"name"`
			BuiltIn bool   `json:"built_in"`
		} `json:"worker_models"`
	}
	if err := json.Unmarshal([]byte(s.c.must(http.StatusOK, "GET", "/api/models", nil)), &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Workers) != 1 || m.Workers[0].Name != "general" || !m.Workers[0].BuiltIn {
		t.Fatalf("worker list: %+v", m.Workers)
	}
}
