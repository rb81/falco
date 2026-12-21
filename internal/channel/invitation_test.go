// These tests send calendar invitations through the channel and a local fake
// mail transport, and check the contact rules that guard every recipient.
package channel

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"falco/internal/contacts"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/toolpolicy"
)

const testICS = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nMETHOD:REQUEST\r\nBEGIN:VEVENT\r\nUID:u1\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"

// TestSendInvitation runs the invitation cases in a child process that trusts
// the test certificate, like the scheduled-send test.
func TestSendInvitation(t *testing.T) {
	if os.Getenv("FALCO_FAKE_SMTP_CHILD") == "" {
		cert, key := fakeCertificate(t)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSendInvitation$", "-test.v")
		cmd.Env = append(os.Environ(), "FALCO_FAKE_SMTP_CHILD=1", "SSL_CERT_FILE="+cert, "FALCO_FAKE_CERT="+cert, "FALCO_FAKE_KEY="+key)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("invitation tests failed: %v\n%s", err, out)
		}
		return
	}
	cert, err := tls.LoadX509KeyPair(os.Getenv("FALCO_FAKE_CERT"), os.Getenv("FALCO_FAKE_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := os.Mkdir(filepath.Join(dir, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.Initialize(ctx, db, filepath.Join(dir, "keys", "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	store := plugins.NewStore(db, sec, skills.New(db))
	source, err := os.ReadFile("../bundled/smtp.js")
	if err != nil {
		t.Fatal(err)
	}
	p, err := store.InstallBuiltIn(ctx, string(source))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{ID: "mail", PluginID: p.ID, PluginVersion: p.Version,
		Name: "Mail", Enabled: true, Deletable: true, Access: "send", ApprovePermissions: true,
		Settings: map[string]any{"host": "mail.example.org", "port": 465, "security": "tls",
			"username": "test", "password": "test-password", "from_address": "Sender@Example.org"}}); err != nil {
		t.Fatal(err)
	}
	engine, err := pluginrt.NewWazeroEngine(ctx, pluginrt.WazeroConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close(ctx)
	dialer := &scriptedDialer{cert: cert, recipient: "250 ok", final: "250 ok", lines: make(chan []string, 4)}
	client := New(engine, store, toolpolicy.NewStore(db), NewStore(db), Options{Dialer: dialer})
	if err := client.Sync(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	set := func(addr string, status string) {
		d, _, err := client.store.Contacts.Touch(ctx, p.ID, "mail", "email", addr, "", contacts.SourceOutbound)
		if err != nil {
			t.Fatal(err)
		}
		if status != "" {
			if err := client.store.Contacts.SetDetail(ctx, d.ID, status, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	set("ok@example.org", StatusApproved)
	set("bad@example.org", StatusBlocked)
	mk := func(addr, key, ics string) InvitationMail {
		return InvitationMail{Recipients: []Recipient{{Identifier: addr, IdentifierType: "email"}}, Subject: "Invitation: Lunch",
			Body: "You are invited.", Method: MethodRequest, ICS: ics, Key: key}
	}

	sender, err := client.InvitationSender(ctx, "mail")
	if err != nil || sender.Address != "sender@example.org" {
		t.Fatalf("sender = %q, %v", sender.Address, err)
	}
	if _, err := client.SendInvitation(ctx, "mail", mk("bad@example.org", "k0", testICS)); !errors.Is(err, ErrBlocked) {
		t.Fatalf("blocked recipient: %v", err)
	}
	if _, err := client.SendInvitation(ctx, "mail", mk("new@example.org", "k0", testICS)); !errors.Is(err, ErrPendingContact) {
		t.Fatalf("pending recipient: %v", err)
	}
	if _, err := client.SendInvitation(ctx, "mail", mk("ok@example.org", "k0", strings.ReplaceAll(testICS, "REQUEST", "CANCEL"))); err == nil {
		t.Fatal("a mismatched METHOD was accepted")
	}
	if dialer.calls.Load() != 0 {
		t.Fatal("a refused invitation reached the server")
	}

	id, err := client.SendInvitation(ctx, "mail", mk("ok@example.org", "k1", testICS))
	if err != nil {
		t.Fatal(err)
	}
	again, err := client.SendInvitation(ctx, "mail", mk("ok@example.org", "k1", testICS))
	if err != nil || again != id || dialer.calls.Load() != 1 {
		t.Fatalf("duplicate key sent again: %d %d %v", again, id, err)
	}
	checkInvitationMIME(t, <-dialer.lines)
}

// checkInvitationMIME checks the sent message has a text part and a calendar part.
func checkInvitationMIME(t *testing.T, lines []string) {
	t.Helper()
	start, end := -1, -1
	for i, l := range lines {
		if l == "DATA" {
			start = i + 1
		} else if start >= 0 && l == "." {
			end = i
			break
		}
	}
	if start < 0 || end < 0 {
		t.Fatal("missing message data")
	}
	msg, err := mail.ReadMessage(strings.NewReader(strings.Join(lines[start:end], "\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	typ, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || typ != "multipart/alternative" {
		t.Fatalf("content type = %q, %v", typ, err)
	}
	r := multipart.NewReader(msg.Body, params["boundary"])
	var kinds []string
	for {
		part, err := r.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(base64.NewDecoder(base64.StdEncoding, part))
		ct, cp, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
		kinds = append(kinds, ct)
		if ct == "text/calendar" && (cp["method"] != "REQUEST" || !strings.Contains(string(body), "UID:u1")) {
			t.Fatalf("bad calendar part: %v %q", cp, body)
		}
	}
	if strings.Join(kinds, ",") != "text/plain,text/calendar" {
		t.Fatalf("parts = %v", kinds)
	}
}
