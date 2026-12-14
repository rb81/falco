// These tests cover the bundled plugin catalog: protected plugins and seeds
// are installed at startup, optional plugins only when the user installs them,
// and an uninstalled plugin is not brought back by a later sync.
package bundled

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"falco/internal/plugins"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
)

func newCatalog(t *testing.T) (*Catalog, *plugins.Store) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keyDir := filepath.Join(dir, "keys")
	if err := os.Mkdir(keyDir, 0700); err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.Initialize(ctx, db, filepath.Join(keyDir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st := plugins.NewStore(db, sec, skills.New(db))
	cat, err := NewCatalog(st)
	if err != nil {
		t.Fatal(err)
	}
	return cat, st
}

func TestCatalogSyncInstallUninstall(t *testing.T) {
	ctx := context.Background()
	cat, st := newCatalog(t)
	if err := cat.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cat.Sync(ctx); err != nil { // idempotent
		t.Fatal(err)
	}
	if _, err := st.GetInstance(ctx, "exa"); err != nil {
		t.Fatalf("seeded instance missing: %v", err)
	}
	if inst, _ := st.GetInstance(ctx, "exa"); inst.Deletable {
		t.Fatal("seeded instance must not be deletable")
	}
	if len(cat.RecommendedTools("exa")) == 0 {
		t.Fatal("seed should recommend tools")
	}
	if got, _ := st.ListPlugins(ctx, "calendar"); len(got) != 0 {
		t.Fatalf("optional plugin installed without request: %+v", got)
	}
	offers, err := cat.Offers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var offered bool
	for _, o := range offers {
		if o.ID == "caldav" && !o.Installed && !o.Protected {
			offered = true
		}
	}
	if !offered {
		t.Fatalf("caldav should be offered: %+v", offers)
	}
	if err := cat.Install(ctx, "caldav"); err != nil {
		t.Fatal(err)
	}
	if err := st.Uninstall(ctx, "caldav"); err != nil {
		t.Fatal(err)
	}
	if err := cat.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.ListPlugins(ctx, "calendar"); len(got) != 0 {
		t.Fatalf("uninstalled plugin came back: %+v", got)
	}
	if err := st.Uninstall(ctx, "mcp"); err == nil {
		t.Fatal("protected plugin must not uninstall")
	}
}
