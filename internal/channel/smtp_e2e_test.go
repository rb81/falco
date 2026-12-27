// These tests run scheduled sends through the adapter and a local fake transport.
package channel

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"falco/internal/contacts"
	"falco/internal/fileaccess"
	"falco/internal/inbox"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/timers"
	"falco/internal/toolpolicy"
)

// scriptedDialer connects only to an in-process server, never to the network.
type scriptedDialer struct {
	cert      tls.Certificate
	recipient string
	final     string
	calls     atomic.Int32
	lines     chan []string
}

// DialTCP returns one end of a pipe and serves the scripted protocol on the other.
func (d *scriptedDialer) DialTCP(_ context.Context, host string, _ uint16) (net.Conn, string, error) {
	d.calls.Add(1)
	client, server := net.Pipe()
	go d.serve(server)
	return client, host, nil
}

// serve records the complete exchange and can reject or disconnect after DATA.
func (d *scriptedDialer) serve(conn net.Conn) {
	defer conn.Close()
	tc := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{d.cert}, MinVersion: tls.VersionTLS12})
	defer tc.Close()
	var lines []string
	defer func() { d.lines <- lines }()
	if tc.Handshake() != nil {
		return
	}
	r := bufio.NewReader(tc)
	write := func(s string) { _, _ = io.WriteString(tc, s+"\r\n") }
	write("220 fake ready")
	data := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		lines = append(lines, line)
		switch {
		case data:
			if line == "." {
				data = false
				if d.final == "" {
					return
				}
				write(d.final)
			}
		case strings.HasPrefix(line, "EHLO"):
			write("250-fake")
			write("250 AUTH PLAIN")
		case strings.HasPrefix(line, "AUTH PLAIN"):
			write("235 accepted")
		case strings.HasPrefix(line, "MAIL FROM"):
			write("250 accepted")
		case strings.HasPrefix(line, "RCPT TO"):
			write(d.recipient)
		case line == "DATA":
			data = true
			write("354 continue")
		case line == "QUIT":
			write("221 goodbye")
			return
		}
	}
}

// fakeCertificate creates an ephemeral certificate for the pipe-only server.
func fakeCertificate(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mail.example.org"},
		DNSNames: []string{"mail.example.org"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	encodedKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "test-cert.pem"), filepath.Join(dir, "test-key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encodedKey}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

// TestScheduledSendSMTP exercises the complete path in a process with a test CA.
func TestScheduledSendSMTP(t *testing.T) {
	if os.Getenv("FALCO_FAKE_SMTP_CHILD") == "" {
		cert, key := fakeCertificate(t)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestScheduledSendSMTP$", "-test.v")
		cmd.Env = append(os.Environ(), "FALCO_FAKE_SMTP_CHILD=1", "SSL_CERT_FILE="+cert, "FALCO_FAKE_CERT="+cert, "FALCO_FAKE_KEY="+key)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fake transport tests failed: %v\n%s", err, output)
		}
		return
	}
	cert, err := tls.LoadX509KeyPair(os.Getenv("FALCO_FAKE_CERT"), os.Getenv("FALCO_FAKE_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, recipient, final, timerStatus, messageStatus, reason string
		attachment                                                 bool
	}{
		{"accepted", "250 accepted", "250 accepted", timers.StatusDone, MsgSent, "", false},
		{"recipient rejected", "550 credential-looking-data", "250 accepted", timers.StatusFailed, MsgFailed, string(timers.FailureRejected), false},
		{"server rejected", "250 accepted", "550 credential-looking-data", timers.StatusFailed, MsgFailed, string(timers.FailureRejected), false},
		{"post-data disconnect", "250 accepted", "", timers.StatusUncertain, MsgUncertain, string(timers.FailureUncertain), false},
		{"attachment", "250 accepted", "250 accepted", timers.StatusDone, MsgSent, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runScheduledSMTP(t, cert, tc.recipient, tc.final, tc.timerStatus, tc.messageStatus, tc.reason, tc.attachment)
		})
	}
}

// runScheduledSMTP creates one timer and checks transport, records and its
// outcome chat.
func runScheduledSMTP(t *testing.T, cert tls.Certificate, recipientReply, finalReply, timerStatus, messageStatus, reason string, attachment bool) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	keyDir := filepath.Join(dir, "keys")
	if err := os.Mkdir(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.Initialize(ctx, db, filepath.Join(keyDir, "master.key"))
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
	_, err = store.CreateInstance(ctx, plugins.CreateInstanceInput{ID: "mail", PluginID: p.ID, PluginVersion: p.Version,
		Name: "Mail", Enabled: true, Deletable: true, Access: "send", ApprovePermissions: true,
		Settings: map[string]any{"host": "mail.example.org", "port": 465, "security": "tls",
			"username": "test", "password": "test-password", "from_address": "sender@example.org"}})
	if err != nil {
		t.Fatal(err)
	}
	engine, err := pluginrt.NewWazeroEngine(ctx, pluginrt.WazeroConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close(ctx)
	dialer := &scriptedDialer{cert: cert, recipient: recipientReply, final: finalReply, lines: make(chan []string, 2)}
	data := []byte("attachment bytes \x00\xff")
	files := &testFiles{file: fileaccess.File{Name: "test.bin", MIME: "application/octet-stream", Data: data}}
	client := New(engine, store, toolpolicy.NewStore(db), NewStore(db), Options{Dialer: dialer, Files: files})
	if err := client.Sync(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	detail, _, err := client.store.Contacts.Touch(ctx, p.ID, "mail", "email", "recipient@example.org", "", contacts.SourceOutbound)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.store.Contacts.SetDetail(ctx, detail.ID, StatusApproved, false); err != nil {
		t.Fatal(err)
	}
	conversation, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Now().UTC().Truncate(time.Second)
	// The trigger opens the outcome's fresh chat like the running app does and
	// records the chat ids, so the test can read the outcome note there.
	var opened []string
	svc := timers.New(db, client, timers.Options{Now: func() time.Time { return clock },
		Trigger: func(ctx context.Context, tx *sql.Tx, title, text string) (string, error) {
			id, err := inbox.CreateConversationTx(ctx, tx)
			if err != nil {
				return "", err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE conversations SET title = ? WHERE id = ?`, title, id); err != nil {
				return "", err
			}
			if _, err := inbox.SendEventTx(ctx, tx, id, text); err != nil {
				return "", err
			}
			opened = append(opened, id)
			return id, nil
		},
		IsUncertain: func(err error) bool { return errors.Is(err, ErrUncertain) || errors.Is(err, ErrTimeout) }})
	args := map[string]any{"recipients": []map[string]string{{"identifier": "recipient@example.org"}}, "subject": "Test", "body": "Hello"}
	if attachment {
		args["attachments"] = []map[string]string{{"source": "library", "id": "test-file"}}
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	scheduled, err := svc.Create(ctx, timers.CreateInput{ConversationID: conversation, InstanceID: "mail", Operation: OpSend,
		Args: raw, Title: "Test", RunAt: clock.Add(time.Second), CreatedBy: "user"})
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Second)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { svc.Run(runCtx); close(done) }()
	defer func() { cancel(); <-done }()
	var timer timers.Timer
	for deadline := time.Now().Add(45 * time.Second); time.Now().Before(deadline); {
		timer, err = svc.Get(ctx, scheduled.ID)
		if err == nil && timer.Status != timers.StatusPending && timer.Status != timers.StatusRunning {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if timer.Status != timerStatus || timer.Detail != reason {
		t.Fatalf("timer outcome = %s/%s; %v", timer.Status, timer.Detail, err)
	}
	m, err := client.store.TimerMessage(ctx, scheduled.ID, "mail", scheduled.RunAt)
	if err != nil || m.Status != messageStatus {
		t.Fatalf("message outcome = %s; %v", m.Status, err)
	}
	// The outcome is recorded in a fresh chat, not in the originating
	// conversation, and its text carries no provider error.
	var notes []inbox.Message
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if len(opened) > 0 {
			notes, err = inbox.History(ctx, db, inbox.Conversation(opened[0]), 0, 10)
			if err != nil || len(notes) > 0 {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil || len(notes) != 1 || strings.Contains(notes[0].Content, "credential-looking-data") {
		t.Fatalf("unsafe or duplicated outcome note: %v", err)
	}
	if origin, err := inbox.History(ctx, db, inbox.Conversation(conversation), 0, 10); err != nil || len(origin) != 0 {
		t.Fatalf("originating conversation received a note: %v", err)
	}
	var outcome, runAt string
	var messageID int64
	var delivered int
	err = db.QueryRowContext(ctx, `SELECT outcome,run_at,message_id,delivered FROM timer_outcomes WHERE timer_id=?`, scheduled.ID).
		Scan(&outcome, &runAt, &messageID, &delivered)
	if err != nil || outcome != messageStatus || runAt != scheduled.RunAt || messageID != m.ID || delivered != 1 {
		t.Fatalf("occurrence outcome association is incorrect: %v", err)
	}
	view, err := client.ProjectTimer(ctx, timer)
	if err != nil || strings.Contains(view.Reason, "credential-looking-data") {
		t.Fatalf("unsafe timer projection: %v", err)
	}
	select {
	case lines := <-dialer.lines:
		if attachment {
			checkSMTPAttachment(t, lines, data, m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fake transport did not finish")
	}
	if err := svc.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if len(opened) != 1 || dialer.calls.Load() != 1 {
		t.Fatalf("recovery duplicated delivery or notification: %d chats, %d calls", len(opened), dialer.calls.Load())
	}
}

// checkSMTPAttachment verifies the MIME payload against the approved snapshot.
func checkSMTPAttachment(t *testing.T, lines []string, expected []byte, message Message) {
	t.Helper()
	start, end := -1, -1
	for i, line := range lines {
		if line == "DATA" {
			start = i + 1
		} else if start >= 0 && line == "." {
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
	if err != nil || typ != "multipart/mixed" {
		t.Fatal("missing multipart message")
	}
	reader := multipart.NewReader(msg.Body, params["boundary"])
	if _, err := reader.NextPart(); err != nil {
		t.Fatal(err)
	}
	part, err := reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, part))
	sum := sha256.Sum256(expected)
	if err != nil || !bytes.Equal(got, expected) || len(message.Attachments) != 1 ||
		message.Attachments[0].Size != len(expected) || message.Attachments[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("attachment transfer or snapshot mismatch: %v", err)
	}
}
