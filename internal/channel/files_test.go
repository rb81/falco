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
	file fileaccess.File
	err  error
	refs []fileaccess.Ref
}

func (f *testFiles) Resolve(_ context.Context, ref fileaccess.Ref) (fileaccess.File, error) {
	f.refs = append(f.refs, ref)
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
			messages, err := f.client.store.ListMessages(t.Context(), "", MsgSent, 10)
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
	messages, err := f.client.store.ListMessages(t.Context(), "", MsgHeld, 10)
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
	messages, err := f.client.store.ListMessages(t.Context(), "", MsgSent, 10)
	if err != nil || len(messages) != 1 || f.eng.count() != 1 {
		t.Fatalf("sent messages = %+v, %v; calls=%d", messages, err, f.eng.count())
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
	messages, err := f.client.store.ListMessages(ctx, "", "", 10)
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
	messages, err = f.client.store.ListMessages(ctx, "", MsgHeld, 10)
	if err != nil || len(messages) != 1 || len(messages[0].Recipients) != 1 ||
		!strings.EqualFold(messages[0].Recipients[0].Identifier, "ann@example.com") ||
		messages[0].Subject != "Hi" || messages[0].Body != "Hello" {
		t.Fatalf("held message = %+v, %v", messages, err)
	}
	if err := f.client.Release(ctx, messages[0].ID); !errors.Is(err, ErrNotReleasable) {
		t.Fatalf("release without approval = %v", err)
	}
	contact, err := f.client.store.Contacts.FindDetail(ctx, "email", "ann@example.com")
	if err != nil || contact.ID != details[0].ID || contact.Status != StatusPending || f.eng.count() != 0 {
		t.Fatalf("after due: contact=%+v, err=%v, transport calls=%d", contact, err, f.eng.count())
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
			messages, err := f.client.store.ListMessages(t.Context(), "", MsgHeld, 10)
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
