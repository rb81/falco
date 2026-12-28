// These tests cover attachment approval, immutable snapshots and deferred policy checks.
package channel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"falco/internal/fileaccess"
	"falco/internal/pluginrt"
	"falco/internal/timers"
)

type testFiles struct {
	file      fileaccess.File
	err       error
	refs      []fileaccess.Ref
	onResolve func(context.Context)
}

// Resolve returns the fixture file and applies any one-time race change.
func (f *testFiles) Resolve(ctx context.Context, ref fileaccess.Ref) (fileaccess.File, error) {
	f.refs = append(f.refs, ref)
	if f.onResolve != nil {
		f.onResolve(ctx)
		f.onResolve = nil
	}
	return f.file, f.err
}

func fileFixture(t *testing.T) (*fixture, *testFiles) {
	t.Helper()
	files := &testFiles{file: fileaccess.File{Name: "report.pdf", MIME: "application/pdf", Data: []byte("%PDF-test\x00\xff")}}
	code := strings.Replace(testPlugin, "identifiers: [email]", "identifiers: [email]\nattachments: true", 1)
	return newFixtureWith(t, "send", code, Options{Files: files}), files
}

func fileArgs(source string) string {
	return strings.TrimSuffix(sendArgs, "}") + `,"attachments":[{"source":"` + source + `","id":"file-1"}]}`
}

func TestSendFilesUseTypedSourcesAndPersistApprovedBytes(t *testing.T) {
	for _, source := range []string{"library", "attachment", "artifact"} {
		t.Run(source, func(t *testing.T) {
			f, files := fileFixture(t)
			f.approve(t, "ann@example.com")
			if _, err := f.exec(t, OpSend, fileArgs(source)); err != nil {
				t.Fatal(err)
			}
			call := f.eng.calls[0]
			if !bytes.Equal(call.AttachmentData["0"], files.file.Data) {
				t.Fatal("transport did not receive the approved original bytes")
			}
			request, err := json.Marshal(call.Request)
			if err != nil || bytes.Contains(request, []byte("%PDF-test")) {
				t.Fatalf("file bytes entered the plugin request: %s %v", request, err)
			}
			messages, err := f.client.store.ListMessages(t.Context(), "", MsgSent, "", 10)
			if err != nil || len(messages) != 1 || len(messages[0].Attachments) != 1 {
				t.Fatalf("stored messages = %+v, %v", messages, err)
			}
			m := messages[0]
			if m.Attachments[0].Name != files.file.Name || m.Attachments[0].Size != len(files.file.Data) ||
				m.Attachments[0].Source != source || len(m.Attachments[0].SHA256) != 64 {
				t.Fatalf("stored metadata = %+v", m.Attachments)
			}
			if err := f.client.store.loadFileData(t.Context(), "channel_message_files", "message_id", m.ID, m.Attachments); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(m.Attachments[0].Data, files.file.Data) {
				t.Fatal("snapshot bytes differ")
			}
		})
	}
}

// Files cannot cross into a plugin build changed after the send was validated.
func TestSendFilesBindValidatedPlugin(t *testing.T) {
	f, files := fileFixture(t)
	inst, err := f.store.GetInstance(t.Context(), "mail")
	if err != nil {
		t.Fatal(err)
	}
	inst.PluginDigest[0] ^= 1
	_, err = f.client.invokeWithFiles(t.Context(), inst, OpSend, map[string]any{},
		DefaultCallTimeout, map[string][]byte{"0": files.file.Data})
	if !errors.Is(err, ErrToolChanged) || f.eng.count() != 0 {
		t.Fatalf("changed transport build = %v; calls=%d", err, f.eng.count())
	}
}

// TestTransportRecheckClassifiesRevokedPluginApproval distinguishes access revocation from disablement.
func TestTransportRecheckClassifiesRevokedPluginApproval(t *testing.T) {
	f, files := fileFixture(t)
	f.approve(t, "ann@example.com")
	files.onResolve = func(ctx context.Context) {
		if _, err := f.client.store.db.ExecContext(ctx, `UPDATE plugin_instances
			SET approved_digest=zeroblob(32) WHERE id='mail'`); err != nil {
			t.Errorf("revoke plugin approval during file resolution: %v", err)
		}
	}

	_, err := f.client.Perform(t.Context(), "mail", OpSend, []byte(fileArgs("library")), "approval-race")
	if !errors.Is(err, ErrToolDenied) {
		t.Fatalf("transport did not report revoked approval: %v", err)
	}
	if got := f.client.TimerFailure(err); got != timers.FailureApproval {
		t.Fatalf("revoked plugin approval classified as %q", got)
	}
	if f.eng.count() != 0 {
		t.Fatal("transport ran after plugin approval was revoked")
	}
}

// TestRuntimeConfigClassifiesUnapprovedState keeps revocation distinct from disablement.
func TestRuntimeConfigClassifiesUnapprovedState(t *testing.T) {
	for _, tc := range []struct {
		name, update string
		want         error
		reason       timers.FailureReason
	}{
		{"revoked approval", `approved_digest=zeroblob(32)`, ErrToolDenied, timers.FailureApproval},
		{"disabled account", `enabled=0`, ErrDisabled, timers.FailureAccount},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := fileFixture(t)
			inst, err := f.store.GetInstance(t.Context(), "mail")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.client.store.db.ExecContext(t.Context(), `UPDATE plugin_instances SET `+tc.update+` WHERE id='mail'`); err != nil {
				t.Fatal(err)
			}
			_, err = f.client.invokeWithFiles(t.Context(), inst, OpSend, map[string]any{},
				DefaultCallTimeout, map[string][]byte{"0": []byte("approved bytes")})
			if !errors.Is(err, tc.want) {
				t.Fatalf("runtime refusal = %v; want %v", err, tc.want)
			}
			if got := f.client.TimerFailure(err); got != tc.reason {
				t.Fatalf("runtime refusal classified as %q; want %q", got, tc.reason)
			}
			if f.eng.count() != 0 {
				t.Fatal("plugin ran without current account approval")
			}
		})
	}
}

// Models sometimes send array fields as JSON text; that is repaired, not refused.
func TestSendAcceptsArraysSentAsJSONText(t *testing.T) {
	f, _ := fileFixture(t)
	f.approve(t, "ann@example.com")
	args := `{"recipients":"[{\"identifier\":\"ann@example.com\"}]","body":"x","attachments":"[{\"source\":\"library\",\"id\":\"file-1\"}]"}`
	if _, err := f.exec(t, OpSend, args); err != nil {
		t.Fatal(err)
	}
	if f.eng.count() != 1 || len(f.eng.calls[0].AttachmentData) != 1 {
		t.Fatal("repaired send did not carry the attachment")
	}
	for _, bad := range []string{`{"recipients":"nonsense","body":"x"}`, `{"recipients":"[1]","body":"x"}`} {
		if _, err := f.exec(t, OpSend, bad); !errors.Is(err, ErrInvalidArguments) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestHeldFilesRejectChangesAndSurviveClientRestart(t *testing.T) {
	f, files := fileFixture(t)
	if _, err := f.exec(t, OpSend, fileArgs("library")); err != nil {
		t.Fatal(err)
	}
	messages, err := f.client.store.ListMessages(t.Context(), "", MsgHeld, "", 10)
	if err != nil || len(messages) != 1 {
		t.Fatalf("held = %+v, %v", messages, err)
	}
	id := messages[0].ID
	f.approve(t, "ann@example.com")
	original := files.file
	for _, change := range []string{"bytes", "name", "mime", "missing"} {
		t.Run(change, func(t *testing.T) {
			files.file = original
			switch change {
			case "bytes":
				files.file.Data = []byte("different!")
			case "name":
				files.file.Name = "changed.pdf"
			case "mime":
				files.file.MIME = "application/octet-stream"
			case "missing":
				files.err = fileaccess.ErrNotFound
			}
			if err := f.client.Release(t.Context(), id); err == nil {
				t.Fatal("changed or missing source was released")
			}
			if f.eng.count() != 0 {
				t.Fatal("transport ran before attachment reapproval")
			}
			current, err := f.client.store.GetMessage(t.Context(), id)
			if err != nil || current.Status != MsgHeld {
				t.Fatalf("held message changed = %+v, %v", current, err)
			}
			files.err = nil
		})
	}
	files.file = original
	f.client = New(f.eng, f.store, f.policy, NewStore(f.client.store.db), Options{Files: files})
	if err := f.client.Release(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if f.eng.count() != 1 || !bytes.Equal(f.eng.calls[0].AttachmentData["0"], original.Data) {
		t.Fatal("restart lost the approved snapshot")
	}
	if err := f.client.Release(t.Context(), id); err == nil || f.eng.count() != 1 {
		t.Fatal("repeated release resent the message")
	}
}

func TestSendFileValidation(t *testing.T) {
	f, files := fileFixture(t)
	for _, args := range []string{
		fileArgs("path"),
		strings.Replace(fileArgs("library"), `"id":"file-1"`, `"path":"/etc/passwd"`, 1),
		strings.Replace(fileArgs("library"), `"id":"file-1"`, `"id":"file-1","data":"arbitrary"`, 1),
		strings.Replace(fileArgs("library"), `"id":"file-1"`, `"id":"file-1","size":-1`, 1),
		strings.Replace(fileArgs("library"), `"id":"file-1"`, `"id":"file-1","size":0`, 1),
		strings.Replace(fileArgs("library"), `"id":"file-1"`, `"id":"file-1","name":"wrong.pdf"`, 1),
	} {
		if _, err := f.exec(t, OpSend, args); err == nil {
			t.Fatalf("accepted %s", args)
		}
	}
	for _, name := range []string{"bad\r\nBcc: other@example.org", "../secret", `bad\name`, ""} {
		files.file.Name = name
		if _, err := f.exec(t, OpSend, fileArgs("library")); err == nil {
			t.Fatalf("accepted filename %q", name)
		}
	}
	files.file.Name = "file.bin"
	files.file.MIME = "application/octet-stream"
	files.file.Data = make([]byte, MaxSendFileBytes+1)
	if _, err := f.exec(t, OpSend, fileArgs("library")); err == nil {
		t.Fatal("accepted oversized original")
	}
	files.file.Data = make([]byte, MaxSendTotalBytes/2+1)
	args := strings.TrimSuffix(sendArgs, "}") + `,"attachments":[{"source":"library","id":"one"},{"source":"artifact","id":"two"}]}`
	if _, err := f.exec(t, OpSend, args); err == nil {
		t.Fatal("accepted oversized aggregate")
	}
	files.file.Data = []byte("x")
	var refs []SendFile
	for range MaxSendFiles + 1 {
		refs = append(refs, SendFile{Source: "library", ID: "file-1"})
	}
	raw, err := json.Marshal(refs)
	if err != nil {
		t.Fatal(err)
	}
	args = strings.TrimSuffix(sendArgs, "}") + `,"attachments":` + string(raw) + `}`
	if _, err := f.exec(t, OpSend, args); err == nil || f.eng.count() != 0 {
		t.Fatalf("count limit = %v; calls=%d", err, f.eng.count())
	}
}

func TestSnapshotInsertFailureRollsBackMessage(t *testing.T) {
	f, _ := fileFixture(t)
	if _, err := f.client.store.db.Exec(`CREATE TRIGGER reject_snapshot BEFORE INSERT ON channel_message_files
		BEGIN SELECT RAISE(FAIL,'snapshot failed'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(t, OpSend, fileArgs("artifact")); err == nil {
		t.Fatal("snapshot failure was hidden")
	}
	var count int
	if err := f.client.store.db.QueryRow(`SELECT count(*) FROM channel_messages`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("message survived without its file: %d %v", count, err)
	}
}

func TestSnapshotInsertFailureRollsBackTimer(t *testing.T) {
	f, _ := fileFixture(t)
	if _, err := f.client.store.db.Exec(`CREATE TRIGGER reject_snapshot BEFORE INSERT ON channel_timer_files
		BEGIN SELECT RAISE(FAIL,'snapshot failed'); END`); err != nil {
		t.Fatal(err)
	}
	service := timers.New(f.client.store.db, f.client, timers.Options{})
	_, err := service.Create(t.Context(), timers.CreateInput{InstanceID: "mail", Operation: OpSend,
		Args: []byte(fileArgs("library")), Title: "Report", RunAt: time.Now().Add(time.Hour), CreatedBy: "agent"})
	if err == nil {
		t.Fatal("snapshot failure was hidden")
	}
	var count int
	if err := f.client.store.db.QueryRow(`SELECT count(*) FROM timers`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("timer survived without its file: %d %v", count, err)
	}
	if details, err := f.client.store.Contacts.ListDetails(t.Context(), "", "", 10); err != nil || len(details) != 0 {
		t.Fatalf("contact survived failed timer creation: %+v %v", details, err)
	}
}

// TestReplacementPinsFreshFilesAndRollsBack checks both versioning and atomicity.
func TestReplacementPinsFreshFilesAndRollsBack(t *testing.T) {
	f, files := fileFixture(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Minute)
	service := timers.New(f.client.store.db, f.client, timers.Options{Now: func() time.Time { return now }})
	in := timers.CreateInput{InstanceID: "mail", Operation: OpSend, Args: []byte(fileArgs("library")),
		Title: "Send", RunAt: now.Add(time.Hour), CreatedBy: "user"}
	old, err := service.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	files.file.Data = []byte("new approved bytes")
	prepared, err := f.client.Prepare(ctx, "mail", OpSend, in.Args)
	if err != nil {
		t.Fatal(err)
	}
	files.file.Data = []byte("changed after review")
	reviewed := in
	reviewed.Args = prepared.Args
	if _, err := service.Replace(ctx, old.ID, reviewed); !errors.Is(err, ErrFileChanged) {
		t.Fatalf("changed file after preview was accepted: %v", err)
	}
	if got, err := service.Get(ctx, old.ID); err != nil || got.Status != timers.StatusPending {
		t.Fatalf("changed source cancelled original: %+v %v", got, err)
	}
	files.file.Data = []byte("new approved bytes")
	if _, err := f.client.store.db.ExecContext(ctx, `CREATE TRIGGER reject_replacement_file BEFORE INSERT ON channel_timer_files
		WHEN NEW.timer_id != `+fmt.Sprint(old.ID)+` BEGIN SELECT RAISE(FAIL,'snapshot failed'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Replace(ctx, old.ID, in); err == nil {
		t.Fatal("snapshot failure did not reject replacement")
	}
	if got, err := service.Get(ctx, old.ID); err != nil || got.Status != timers.StatusPending {
		t.Fatalf("failed replacement cancelled original: %+v %v", got, err)
	}
	if _, err := f.client.store.db.ExecContext(ctx, `DROP TRIGGER reject_replacement_file`); err != nil {
		t.Fatal(err)
	}
	replacement, err := service.Replace(ctx, old.ID, in)
	if err != nil || replacement.ID == old.ID {
		t.Fatalf("replacement: %+v %v", replacement, err)
	}
	var oldFile, newFile []byte
	if err := f.client.store.db.QueryRowContext(ctx, `SELECT data FROM channel_timer_files WHERE timer_id=?`, old.ID).Scan(&oldFile); err != nil {
		t.Fatal(err)
	}
	if err := f.client.store.db.QueryRowContext(ctx, `SELECT data FROM channel_timer_files WHERE timer_id=?`, replacement.ID).Scan(&newFile); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(oldFile, newFile) || !bytes.Equal(newFile, files.file.Data) {
		t.Fatalf("replacement snapshots old=%q new=%q", oldFile, newFile)
	}
}

// TestPreparedAttachmentsDoNotExpandMessageText checks that adding snapshot
// metadata does not make an otherwise bounded timer argument exceed its limit.
func TestPreparedAttachmentsDoNotExpandMessageText(t *testing.T) {
	f, _ := fileFixture(t)
	body := strings.Repeat("<", 11_000)
	args := fmt.Sprintf(`{"recipients":[{"identifier":"ann@example.com"}],"body":%q,"attachments":[{"source":"library","id":"file-1"}]}`, body)
	if len(args) >= 30<<10 {
		t.Fatalf("test send exceeds its envelope limit: %d", len(args))
	}
	service := timers.New(f.client.store.db, f.client, timers.Options{})
	timer, err := service.Create(t.Context(), timers.CreateInput{InstanceID: "mail", Operation: OpSend,
		Args: []byte(args), Title: "Report", RunAt: time.Now().Add(time.Hour), CreatedBy: "agent"})
	if err != nil {
		t.Fatalf("bounded send with an attachment was rejected: %v", err)
	}
	if len(timer.Args) > timers.MaxArgsBytes {
		t.Fatalf("prepared args exceed timer limit: %d", len(timer.Args))
	}
	var prepared struct {
		Body        string `json:"body"`
		Attachments []struct {
			Name string `json:"name"`
		} `json:"attachments"`
	}
	if err := json.Unmarshal(timer.Args, &prepared); err != nil || prepared.Body != body ||
		len(prepared.Attachments) != 1 || prepared.Attachments[0].Name != "report.pdf" {
		t.Fatalf("prepared timer args = body:%d attachments:%+v err:%v",
			len(prepared.Body), prepared.Attachments, err)
	}
}

// TestContactInsertFailureRollsBackTimer proves a partial contact write cannot
// survive a failed prepared timer.
func TestContactInsertFailureRollsBackTimer(t *testing.T) {
	f := newFixture(t, "send")
	if _, err := f.client.store.db.Exec(`CREATE TRIGGER reject_scheduled_contact BEFORE INSERT ON contact_details
		BEGIN SELECT RAISE(FAIL,'contact insert failed'); END`); err != nil {
		t.Fatal(err)
	}
	service := timers.New(f.client.store.db, f.client, timers.Options{})
	_, err := service.Create(t.Context(), timers.CreateInput{InstanceID: "mail", Operation: OpSend,
		Args: []byte(sendArgs), Title: "Send", RunAt: time.Now().Add(time.Hour), CreatedBy: "agent"})
	if err == nil {
		t.Fatal("contact insertion failure was hidden")
	}
	var timersCount, peopleCount int
	if err := f.client.store.db.QueryRow(`SELECT count(*) FROM timers`).Scan(&timersCount); err != nil {
		t.Fatal(err)
	}
	if err := f.client.store.db.QueryRow(`SELECT count(*) FROM people`).Scan(&peopleCount); err != nil {
		t.Fatal(err)
	}
	if timersCount != 0 || peopleCount != 0 {
		t.Fatalf("partial timer/contact write: timers=%d people=%d", timersCount, peopleCount)
	}
}

// TestPrepareIsReadOnlyAndPendingRecipientCanBeApprovedBeforeDue checks that
// contacts change only at timer commit and approval does not send early.
func TestPrepareIsReadOnlyAndPendingRecipientCanBeApprovedBeforeDue(t *testing.T) {
	f := newFixture(t, "send")
	now := time.Now().UTC().Truncate(time.Minute)
	var clockMu sync.Mutex
	current := now
	service := timers.New(f.client.store.db, f.client, timers.Options{Now: func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return current
	}})
	prepared, err := f.client.Prepare(t.Context(), "mail", OpSend, []byte(sendArgs))
	if err != nil || prepared.Save == nil {
		t.Fatalf("prepare = %+v, %v", prepared, err)
	}
	if details, err := f.client.store.Contacts.ListDetails(t.Context(), "", "", 10); err != nil || len(details) != 0 {
		t.Fatalf("Prepare changed contacts: %+v %v", details, err)
	}
	timer, err := service.Create(t.Context(), timers.CreateInput{InstanceID: "mail", Operation: OpSend,
		Args: []byte(sendArgs), Title: "Send", RunAt: now.Add(time.Hour), CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	details, err := f.client.store.Contacts.ListDetails(t.Context(), "", StatusPending, 10)
	if err != nil || len(details) != 1 || details[0].Identifier != "ann@example.com" {
		t.Fatalf("pending contact = %+v, %v", details, err)
	}
	runCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); service.Run(runCtx) }()
	defer func() { cancel(); <-done }()
	time.Sleep(50 * time.Millisecond)
	if f.eng.count() != 0 {
		t.Fatal("scheduled send ran before its due time")
	}
	if err := f.client.store.Contacts.SetDetail(t.Context(), details[0].ID, StatusApproved, false); err != nil {
		t.Fatal(err)
	}
	if f.eng.count() != 0 {
		t.Fatal("approving the contact sent the message before its due time")
	}
	clockMu.Lock()
	current = now.Add(time.Hour)
	clockMu.Unlock()
	service.Kick()
	deadline := time.After(5 * time.Second)
	for {
		got, err := service.Get(t.Context(), timer.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != timers.StatusPending && got.Status != timers.StatusRunning {
			if got.Status != timers.StatusDone {
				t.Fatalf("timer status = %s", got.Status)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("scheduled send did not run at its due time")
		case <-time.After(time.Millisecond):
		}
	}
	messages, err := f.client.store.ListMessages(t.Context(), "", MsgSent, "", 10)
	if err != nil || len(messages) != 1 || f.eng.count() != 1 {
		t.Fatalf("sent messages = %+v, %v; calls=%d", messages, err, f.eng.count())
	}
	if messages[0].TimerID != timer.ID || messages[0].TimerRunAt != timer.RunAt {
		t.Fatalf("sent occurrence link = %+v", messages[0])
	}
	got, err := service.Get(t.Context(), timer.ID)
	if err != nil {
		t.Fatal(err)
	}
	projected, err := f.client.ProjectTimer(t.Context(), got)
	if err != nil || projected.State != MsgSent || projected.Message == nil || projected.Message.ID != messages[0].ID {
		t.Fatalf("sent projection = %+v, %v", projected, err)
	}
	if _, err := f.client.store.TimerMessage(t.Context(), timer.ID, "other-account", timer.RunAt); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other account accessed occurrence: %v", err)
	}
}

// TestPendingScheduledRecipientIsHeldAtDueTime checks that an unapproved
// recipient is held rather than sent when the timer completes.
func TestPendingScheduledRecipientIsHeldAtDueTime(t *testing.T) {
	f := newFixture(t, "send")
	ctx := t.Context()
	current := time.Now().UTC().Truncate(time.Minute)
	service := timers.New(f.client.store.db, f.client, timers.Options{Now: func() time.Time { return current }})
	timer, err := service.Create(ctx, timers.CreateInput{InstanceID: "mail", Operation: OpSend,
		Args: []byte(sendArgs), Title: "Send", RunAt: current.Add(time.Hour), CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	details, err := f.client.store.Contacts.ListDetails(ctx, "", StatusPending, 10)
	if err != nil || len(details) != 1 || details[0].Identifier != "ann@example.com" {
		t.Fatalf("scheduled recipient = %+v, %v", details, err)
	}
	if timer.Status != timers.StatusPending || f.eng.count() != 0 {
		t.Fatalf("before due: timer=%s, transport calls=%d", timer.Status, f.eng.count())
	}
	messages, err := f.client.store.ListMessages(ctx, "", "", "", 10)
	if err != nil || len(messages) != 0 {
		t.Fatalf("messages before due = %+v, %v", messages, err)
	}

	current = current.Add(time.Hour)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); service.Run(runCtx) }()
	defer func() { cancel(); <-done }()
	deadline := time.After(5 * time.Second)
	for {
		got, err := service.Get(ctx, timer.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != timers.StatusPending && got.Status != timers.StatusRunning {
			if got.Status != timers.StatusDone {
				t.Fatalf("timer = %+v", got)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("scheduled send did not finish")
		case <-time.After(time.Millisecond):
		}
	}
	messages, err = f.client.store.ListMessages(ctx, "", MsgHeld, "", 10)
	if err != nil || len(messages) != 1 || len(messages[0].Recipients) != 1 ||
		!strings.EqualFold(messages[0].Recipients[0].Identifier, "ann@example.com") ||
		messages[0].Subject != "Hi" || messages[0].Body != "Hello" {
		t.Fatalf("held message = %+v, %v", messages, err)
	}
	if messages[0].TimerID != timer.ID || messages[0].TimerRunAt != timer.RunAt {
		t.Fatalf("held occurrence link = %+v", messages[0])
	}
	got, err := service.Get(ctx, timer.ID)
	if err != nil {
		t.Fatal(err)
	}
	projected, err := f.client.ProjectTimer(ctx, got)
	if err != nil || projected.State != MsgHeld || projected.CanEdit || projected.Message == nil {
		t.Fatalf("held projection = %+v, %v", projected, err)
	}
	if err := f.client.Release(ctx, messages[0].ID); !errors.Is(err, ErrNotReleasable) {
		t.Fatalf("release without approval = %v", err)
	}
	contact, err := f.client.store.Contacts.FindDetail(ctx, "email", "ann@example.com")
	if err != nil || contact.ID != details[0].ID || contact.Status != StatusPending || f.eng.count() != 0 {
		t.Fatalf("after due: contact=%+v, err=%v, transport calls=%d", contact, err, f.eng.count())
	}
}

// TestRepeatingScheduleKeepsOccurrencesSeparate preserves legacy recurring sends.
func TestRepeatingScheduleKeepsOccurrencesSeparate(t *testing.T) {
	f := newFixture(t, "send")
	ctx := t.Context()
	start := time.Now().UTC().Truncate(time.Minute)
	var mu sync.Mutex
	current := start
	service := timers.New(f.client.store.db, f.client, timers.Options{Now: func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return current
	}})
	timer, err := service.Create(ctx, timers.CreateInput{InstanceID: "mail", Operation: OpSend,
		Args: []byte(sendArgs), Title: "Repeat", RunAt: start.Add(time.Minute), EverySeconds: 300, CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	initial, err := f.client.ProjectTimer(ctx, timer)
	if err != nil || !initial.CanCancel || initial.CanEdit {
		t.Fatalf("new repeat actions: %+v %v", initial, err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); service.Run(runCtx) }()
	stop := sync.OnceFunc(func() { cancel(); <-done })
	defer stop()
	var next timers.Timer
	var latest ScheduledMessage
	for n := 0; n < 2; n++ {
		mu.Lock()
		current = start.Add(time.Minute + time.Duration(n)*5*time.Minute)
		mu.Unlock()
		service.Kick()
		deadline := time.Now().Add(5 * time.Second)
		for {
			got, err := service.Get(ctx, timer.ID)
			if err != nil {
				t.Fatal(err)
			}
			messages, err := f.client.store.ListMessages(ctx, "", MsgHeld, "", 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(messages) == n+1 && got.Status == timers.StatusPending && got.RunAt != messages[0].TimerRunAt {
				for _, message := range messages {
					if message.TimerID != timer.ID {
						t.Fatalf("wrong timer link: %+v", message)
					}
				}
				view, err := f.client.ProjectTimer(ctx, got)
				if err != nil || view.State != timers.StatusPending || view.Latest == nil || view.Latest.Status != MsgHeld ||
					!view.CanCancel || view.CanEdit || view.Message != nil {
					t.Fatalf("repeat projection: %+v %v", view, err)
				}
				if len(messages) == 2 && messages[0].TimerRunAt == messages[1].TimerRunAt {
					t.Fatalf("occurrences share run_at: %+v", messages)
				}
				next, latest = got, *view.Latest
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("occurrence %d did not finish: %+v %+v", n, got, messages)
			}
			time.Sleep(time.Millisecond)
		}
	}
	stop()
	// A pending occurrence already linked to a message must still be protected.
	if _, err := f.client.store.db.ExecContext(ctx, `UPDATE timers SET run_at = ? WHERE id = ?`, latest.RunAt, timer.ID); err != nil {
		t.Fatal(err)
	}
	linked, err := service.Get(ctx, timer.ID)
	if err != nil {
		t.Fatal(err)
	}
	linkedView, err := f.client.ProjectTimer(ctx, linked)
	if err != nil || linkedView.Message == nil || linkedView.CanCancel || linkedView.CanEdit {
		t.Fatalf("linked occurrence actions: %+v %v", linkedView, err)
	}
	if err := service.Cancel(ctx, timer.ID); !errors.Is(err, timers.ErrNotFound) {
		t.Fatalf("current linked occurrence was cancelled: %v", err)
	}
	if _, err := f.client.store.db.ExecContext(ctx, `UPDATE timers SET run_at = ? WHERE id = ?`, next.RunAt, timer.ID); err != nil {
		t.Fatal(err)
	}
	if err := service.Cancel(ctx, timer.ID); err != nil {
		t.Fatalf("cancel next occurrence: %v", err)
	}
	cancelled, err := service.Get(ctx, timer.ID)
	if err != nil {
		t.Fatal(err)
	}
	view, err := f.client.ProjectTimer(ctx, cancelled)
	if err != nil || view.State != timers.StatusCancelled || view.CanCancel || view.CanEdit ||
		view.Latest == nil || *view.Latest != latest {
		t.Fatalf("cancelled repeat projection: %+v %v", view, err)
	}
	messages, err := f.client.store.ListMessages(ctx, "", MsgHeld, "", 10)
	if err != nil || len(messages) != 2 {
		t.Fatalf("history after cancellation: %+v %v", messages, err)
	}
}

// TestScheduleContactChangesBeforeDue keeps removal unapproved and blocks delivery.
func TestScheduleContactChangesBeforeDue(t *testing.T) {
	for _, action := range []string{"remove", "block"} {
		t.Run(action, func(t *testing.T) {
			f := newFixture(t, "send")
			ctx := t.Context()
			current := time.Now().UTC().Truncate(time.Minute)
			service := timers.New(f.client.store.db, f.client, timers.Options{Now: func() time.Time { return current }})
			timer, err := service.Create(ctx, timers.CreateInput{InstanceID: "mail", Operation: OpSend,
				Args: []byte(sendArgs), Title: "Send", RunAt: current.Add(time.Hour), CreatedBy: "agent"})
			if err != nil {
				t.Fatal(err)
			}
			detail, err := f.client.store.Contacts.FindDetail(ctx, "email", "ann@example.com")
			if err != nil {
				t.Fatal(err)
			}
			if action == "remove" {
				err = f.client.store.Contacts.DeleteDetail(ctx, detail.ID)
			} else {
				err = f.client.store.Contacts.SetDetail(ctx, detail.ID, StatusBlocked, false)
			}
			if err != nil {
				t.Fatal(err)
			}
			current = current.Add(time.Hour)
			runCtx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() { defer close(done); service.Run(runCtx) }()
			defer func() { cancel(); <-done }()
			deadline := time.Now().Add(5 * time.Second)
			for {
				got, err := service.Get(ctx, timer.ID)
				if err != nil {
					t.Fatal(err)
				}
				if got.Status != timers.StatusPending && got.Status != timers.StatusRunning {
					want := timers.StatusDone
					if action == "block" {
						want = timers.StatusFailed
					}
					if got.Status != want || f.eng.count() != 0 {
						t.Fatalf("contact change result: %+v calls=%d", got, f.eng.count())
					}
					messages, err := f.client.store.ListMessages(ctx, "", MsgHeld, "", 10)
					if err != nil || (action == "remove" && len(messages) != 1) || (action == "block" && len(messages) != 0) {
						t.Fatalf("held messages: %+v %v", messages, err)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("timer did not finish")
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}

// TestPreparedTimerPreservesExistingContactStatus checks timer registration
// never changes an address the user already approved or left pending.
func TestPreparedTimerPreservesExistingContactStatus(t *testing.T) {
	for _, status := range []string{StatusPending, StatusApproved} {
		t.Run(status, func(t *testing.T) {
			f := newFixture(t, "send")
			detail, _, err := f.client.store.Contacts.Touch(t.Context(), "testmail", "mail",
				"email", "ann@example.com", "", "outbound")
			if err != nil {
				t.Fatal(err)
			}
			if status == StatusApproved {
				if err := f.client.store.Contacts.SetDetail(t.Context(), detail.ID, status, false); err != nil {
					t.Fatal(err)
				}
			}
			service := timers.New(f.client.store.db, f.client, timers.Options{})
			if _, err := service.Create(t.Context(), timers.CreateInput{InstanceID: "mail", Operation: OpSend,
				Args: []byte(sendArgs), Title: "Send", RunAt: time.Now().Add(time.Hour), CreatedBy: "agent"}); err != nil {
				t.Fatal(err)
			}
			got, err := f.client.store.Contacts.GetDetail(t.Context(), detail.ID)
			if err != nil || got.Status != status {
				t.Fatalf("contact status = %+v, %v; want %s", got, err, status)
			}
		})
	}
}

// TestPrepareRechecksConcurrentBlockedStatus rejects a recipient blocked after
// Prepare but before its transaction commits.
func TestPrepareRechecksConcurrentBlockedStatus(t *testing.T) {
	f := newFixture(t, "send")
	prepared, err := f.client.Prepare(t.Context(), "mail", OpSend, []byte(sendArgs))
	if err != nil || prepared.Save == nil {
		t.Fatalf("prepare = %+v, %v", prepared, err)
	}
	detail, _, err := f.client.store.Contacts.Touch(t.Context(), "testmail", "mail", "email", "ann@example.com", "", "outbound")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.store.Contacts.SetDetail(t.Context(), detail.ID, StatusBlocked, false); err != nil {
		t.Fatal(err)
	}
	tx, err := f.client.store.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO timers(instance_id, operation, args_json, title, run_at, status, detail, created_by, created_at, updated_at)
		VALUES ('mail','send','{}','Send','2030-01-01T00:00:00Z','pending','','agent','now','now')`); err != nil {
		t.Fatal(err)
	}
	if err := prepared.Save(t.Context(), tx, 1); !errors.Is(err, ErrBlocked) {
		t.Fatalf("concurrent block = %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := f.client.store.db.QueryRow(`SELECT count(*) FROM timers`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("blocked timer persisted: %d %v", count, err)
	}
}

func TestUncertainFileSendIsNotRepeated(t *testing.T) {
	f, _ := fileFixture(t)
	f.approve(t, "ann@example.com")
	f.eng.reply = func(_ pluginrt.Call) (json.RawMessage, error) {
		return nil, errors.New("chan_uncertain: acknowledgement lost")
	}
	args := []byte(fileArgs("library"))
	if _, err := f.client.Perform(t.Context(), "mail", OpSend, args, "file-send-once"); !errors.Is(err, ErrUncertain) {
		t.Fatalf("send = %v", err)
	}
	if _, err := f.client.Perform(t.Context(), "mail", OpSend, args, "file-send-once"); err != nil {
		t.Fatal(err)
	}
	message, err := f.client.store.MessageByKey(t.Context(), "file-send-once")
	if err != nil || message.Status != MsgUncertain || f.eng.count() != 1 {
		t.Fatalf("uncertain send repeated: %+v, %v; calls=%d", message, err, f.eng.count())
	}
}
func TestDeferredFilesSnapshotAndRecheckPolicy(t *testing.T) {
	for _, change := range []string{"unchanged", "bytes", "snapshot", "access", "approval", "tool", "blocked", "missing"} {
		t.Run(change, func(t *testing.T) {
			f, files := fileFixture(t)
			f.approve(t, "ann@example.com")
			now := time.Now().UTC()
			service := timers.New(f.client.store.db, f.client, timers.Options{Now: func() time.Time { return now }})
			timer, err := service.Create(t.Context(), timers.CreateInput{InstanceID: "mail", Operation: OpSend,
				Args: []byte(fileArgs("attachment")), Title: "Send report", RunAt: now, CreatedBy: "agent"})
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(timer.Args, []byte(`"sha256"`)) {
				t.Fatal("deferred metadata was not pinned")
			}
			switch change {
			case "bytes":
				files.file.Data = []byte("replacement")
			case "snapshot":
				_, err = f.client.store.db.Exec(`UPDATE channel_timer_files SET data=x'00' WHERE timer_id=?`, timer.ID)
			case "access":
				err = f.store.SetAccess(t.Context(), "mail", "read")
			case "approval":
				_, err = f.client.store.db.Exec(`UPDATE plugin_instances SET approved_digest=zeroblob(32) WHERE id='mail'`)
			case "tool":
				_, err = f.policy.RevokeTool(t.Context(), "mail", OpSend)
			case "blocked":
				ct, getErr := f.client.store.Contacts.FindDetail(t.Context(), "email", "ann@example.com")
				if getErr != nil {
					t.Fatal(getErr)
				}
				err = f.client.store.Contacts.SetDetail(t.Context(), ct.ID, StatusBlocked, false)
			case "missing":
				files.err = fileaccess.ErrNotFound
			}
			if err != nil {
				t.Fatal(err)
			}
			runCtx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); service.Run(runCtx) }()
			t.Cleanup(func() { cancel(); <-done })
			deadline := time.After(5 * time.Second)
			for {
				current, err := service.Get(t.Context(), timer.ID)
				if err != nil {
					t.Fatal(err)
				}
				if current.Status != timers.StatusPending && current.Status != timers.StatusRunning {
					want := timers.StatusFailed
					if change == "unchanged" {
						want = timers.StatusDone
					}
					if current.Status != want {
						t.Fatalf("timer=%+v; want %s", current, want)
					}
					break
				}
				select {
				case <-deadline:
					t.Fatal("timer did not finish")
				case <-time.After(time.Millisecond):
				}
			}
			wantCalls := 0
			if change == "unchanged" {
				wantCalls = 1
			}
			if f.eng.count() != wantCalls {
				t.Fatalf("transport calls=%d, want %d", f.eng.count(), wantCalls)
			}
		})
	}
}

func TestHeldFilesRecheckAccessAndApproval(t *testing.T) {
	for _, update := range []string{`access`, `approved_digest=zeroblob(32)`, `enabled=0`} {
		t.Run(update, func(t *testing.T) {
			f, _ := fileFixture(t)
			if _, err := f.exec(t, OpSend, fileArgs("library")); err != nil {
				t.Fatal(err)
			}
			messages, err := f.client.store.ListMessages(t.Context(), "", MsgHeld, "", 10)
			if err != nil || len(messages) != 1 {
				t.Fatalf("held = %+v %v", messages, err)
			}
			f.approve(t, "ann@example.com")
			if update == "access" {
				err = f.store.SetAccess(t.Context(), "mail", "read")
			} else {
				_, err = f.client.store.db.Exec(`UPDATE plugin_instances SET ` + update + ` WHERE id='mail'`)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := f.client.Release(t.Context(), messages[0].ID); err == nil || f.eng.count() != 0 {
				t.Fatalf("release=%v; calls=%d", err, f.eng.count())
			}
		})
	}
}

func TestChangedAttachmentReturnsExplicitError(t *testing.T) {
	f, _ := fileFixture(t)
	args := strings.Replace(fileArgs("library"), `"id":"file-1"`, `"id":"file-1","sha256":"not-the-approved-digest"`, 1)
	if _, err := f.exec(t, OpSend, args); !errors.Is(err, ErrFileChanged) {
		t.Fatalf("changed file = %v", err)
	}

}

func TestUnavailableOriginalIsNotSubstituted(t *testing.T) {
	f, files := fileFixture(t)
	files.err = fileaccess.ErrUnavailable
	if _, err := f.exec(t, OpSend, fileArgs("attachment")); !errors.Is(err, fileaccess.ErrUnavailable) || f.eng.count() != 0 {
		t.Fatalf("unavailable original = %v; calls=%d", err, f.eng.count())
	}
}
