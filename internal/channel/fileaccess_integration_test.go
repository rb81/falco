// This test sends real stored files through the channel adapter and its resolver.
package channel

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"math/rand"
	"strings"
	"testing"

	"falco/internal/artifacts"
	"falco/internal/attachments"
	"falco/internal/fileaccess"
	"falco/internal/library"
)

// TestSendRealStoredFiles checks that all three sources reach the adapter unchanged.
func TestSendRealStoredFiles(t *testing.T) {
	ctx := context.Background()
	f, _ := fileFixture(t)
	db := f.client.store.db
	lib := library.New(db)
	file, _, err := lib.Add(ctx, "notes.txt", []byte("original library text"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO conversations(id, created_at) VALUES ('file-conversation', 'now')`); err != nil {
		t.Fatal(err)
	}
	var imageBytes bytes.Buffer
	imageData := image.NewRGBA(image.Rect(0, 0, 300, 300))
	rng := rand.New(rand.NewSource(1))
	for i := range imageData.Pix {
		imageData.Pix[i] = byte(rng.Intn(256))
	}
	if err := png.Encode(&imageBytes, imageData); err != nil {
		t.Fatal(err)
	}
	att := attachments.NewStore(db, nil)
	picture, err := att.Add(ctx, "file-conversation", "image.png", imageBytes.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	_, modelBytes, err := att.Get(ctx, picture.ID)
	if err != nil || bytes.Equal(modelBytes, imageBytes.Bytes()) {
		t.Fatalf("attachment model copy was not transformed: %v", err)
	}
	for _, stmt := range []string{
		`INSERT INTO results(id, task_id, tool, created_at, bytes, chunk_count, incomplete, truncated)
		 VALUES ('file-result', 'file-worker', '', 'now', 0, 0, 0, 0)`,
		`INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls, max_seconds, status, created_at, updated_at)
		 VALUES ('file-worker', 'goal', 'instructions', 'model', '[]', 1, 1, 'completed', 'now', 'now')`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	prepared, err := artifacts.Prepare([]artifacts.Item{{Data: imageBytes.Bytes()}})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := artifacts.Insert(ctx, tx, "file-worker", "file-result", prepared); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	f.client.opts.Files = fileaccess.New(lib, att, artifacts.NewStore(db))
	f.approve(t, "ann@example.com")
	refs := []fileaccess.Ref{
		{Source: "library", ID: file.ID},
		{Source: "attachment", ID: picture.ID},
		{Source: "artifact", ID: prepared[0].Meta.ID},
	}
	encoded, err := json.Marshal(refs)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.TrimSuffix(sendArgs, "}") + `,"attachments":` + string(encoded) + `}`
	if _, err := f.exec(t, OpSend, args); err != nil {
		t.Fatal(err)
	}
	if f.eng.count() != 1 {
		t.Fatalf("transport calls = %d", f.eng.count())
	}
	for i, want := range [][]byte{[]byte("original library text"), imageBytes.Bytes(), imageBytes.Bytes()} {
		token := string(rune('0' + i))
		if !bytes.Equal(f.eng.calls[0].AttachmentData[token], want) {
			t.Fatalf("source %s transport bytes changed", refs[i].Source)
		}
	}
	messages, err := f.client.store.ListMessages(ctx, "", MsgSent, "", 10)
	if err != nil || len(messages) != 1 || len(messages[0].Attachments) != len(refs) {
		t.Fatalf("sent message: %+v, %v", messages, err)
	}
	if err := f.client.store.loadFileData(ctx, "channel_message_files", "message_id", messages[0].ID, messages[0].Attachments); err != nil {
		t.Fatal(err)
	}
	for i, want := range [][]byte{[]byte("original library text"), imageBytes.Bytes(), imageBytes.Bytes()} {
		if messages[0].Attachments[i].Source != refs[i].Source || !bytes.Equal(messages[0].Attachments[i].Data, want) {
			t.Fatalf("source %s snapshot changed", refs[i].Source)
		}
	}
}
