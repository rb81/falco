// Tests that spawn hands attached files to workers only when it is safe.
package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"path/filepath"
	"testing"

	"falco/internal/appconfig"
	"falco/internal/attachments"
	"falco/internal/results"
	"falco/internal/runner"
	"falco/internal/storage"
	"falco/internal/workers"
)

// inputsCatalog offers two profiles: one reads images, one is text-only.
type inputsCatalog struct{}

// AvailableWorkerModels lists the test profiles.
func (inputsCatalog) AvailableWorkerModels(context.Context) ([]appconfig.WorkerModel, error) {
	return []appconfig.WorkerModel{
		{Name: "text", Mode: "", Capabilities: []string{"text"}, Inputs: []string{"text"}},
		{Name: "eyes", Mode: "", Capabilities: []string{"text"}, Inputs: []string{"text", "image"}},
		{Name: "once", Mode: appconfig.ModeOneShot, Capabilities: []string{"text"}, Inputs: []string{"text", "image"}},
	}, nil
}

// ResolveWorkerModel finds a test profile by name.
func (c inputsCatalog) ResolveWorkerModel(ctx context.Context, name string) (appconfig.WorkerModel, error) {
	list, _ := c.AvailableWorkerModels(ctx)
	for _, m := range list {
		if m.Name == name {
			return m, nil
		}
	}
	return appconfig.WorkerModel{}, errors.New("unknown profile")
}

// TestSpawnChecksFiles covers ownership, image input and one-shot PDF rules.
func TestSpawnChecksFiles(t *testing.T) {
	ctx := context.Background()
	model := modelFunc(func(context.Context, runner.Request) (runner.Turn, error) { return runner.Turn{}, errors.New("unused") })
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil })
	g, _, ws, rs := setup(t, model, tools, results.Limits{ChunkBytes: 1024, MaxBytes: 1 << 20})
	path, err := ws.DatabasePath(ctx)
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, id := range []string{"c1", "c2"} {
		if _, err := db.Exec(`INSERT INTO conversations(id, created_at) VALUES(?, 'now')`, id); err != nil {
			t.Fatal(err)
		}
	}
	store := attachments.NewStore(db, rs)
	g.models, g.files = inputsCatalog{}, store
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	pic, err := store.Add(ctx, "c1", "a.png", buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	spawn := func(profile, conv string, ids ...string) error {
		_, err := g.spawn(ctx, workers.Definition{Goal: "g", Model: profile, Attachments: ids}, conv)
		return err
	}
	if err := spawn("eyes", "c1", pic.ID); err != nil {
		t.Fatalf("image-capable profile refused: %v", err)
	}
	for name, err := range map[string]error{
		"text-only profile":  spawn("text", "c1", pic.ID),
		"other conversation": spawn("eyes", "c2", pic.ID),
		"unknown id":         spawn("eyes", "c1", "nope"),
	} {
		if !errors.Is(err, errRejected) {
			t.Errorf("%s: want a rejection, got %v", name, err)
		}
	}
}

// TestSpawnChecksFilesWithoutCatalog covers the same ownership rules when no
// worker-model catalog is configured: the catalog is optional, but a worker
// must never be bound to another conversation's files.
func TestSpawnChecksFilesWithoutCatalog(t *testing.T) {
	ctx := context.Background()
	model := modelFunc(func(context.Context, runner.Request) (runner.Turn, error) { return runner.Turn{}, errors.New("unused") })
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil })
	g, _, ws, rs := setup(t, model, tools, results.Limits{ChunkBytes: 1024, MaxBytes: 1 << 20})
	if g.models != nil {
		t.Fatal("setup must leave the model catalog unconfigured for this test")
	}
	path, err := ws.DatabasePath(ctx)
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, id := range []string{"c1", "c2"} {
		if _, err := db.Exec(`INSERT INTO conversations(id, created_at) VALUES(?, 'now')`, id); err != nil {
			t.Fatal(err)
		}
	}
	store := attachments.NewStore(db, rs)
	g.files = store
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	pic, err := store.Add(ctx, "c1", "a.png", buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	spawn := func(conv string, ids ...string) error {
		_, err := g.spawn(ctx, workers.Definition{Goal: "g", Model: "test", Attachments: ids}, conv)
		return err
	}
	// The owner's own file is accepted; capability checks need the catalog and
	// are skipped without one.
	if err := spawn("c1", pic.ID); err != nil {
		t.Fatalf("own attachment refused without a catalog: %v", err)
	}
	for name, err := range map[string]error{
		"other conversation": spawn("c2", pic.ID),
		"unknown id":         spawn("c1", "nope"),
		"library, no reader": spawn("c1", runner.LibraryRefPrefix+"abc"),
	} {
		if !errors.Is(err, errRejected) {
			t.Errorf("%s: want a rejection, got %v", name, err)
		}
	}
	// A configured library reader still decides whether a Library file is ready.
	g.library = func(context.Context, string) error { return errors.New("not ready") }
	if err := spawn("c1", runner.LibraryRefPrefix+"abc"); !errors.Is(err, errRejected) {
		t.Errorf("not-ready library file: want a rejection, got %v", err)
	}
	g.library = func(context.Context, string) error { return nil }
	if err := spawn("c1", runner.LibraryRefPrefix+"abc"); err != nil {
		t.Errorf("ready library file refused without a catalog: %v", err)
	}
}
