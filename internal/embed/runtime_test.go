// This file tests the engine installer: only allowed files are unpacked, odd
// archive entries are ignored, a bad download is refused, and (when asked) the
// real pinned release installs and runs.
package embed

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// makeArchive writes a .tar.gz with the given entries (name to content; a
// content starting with "->" makes a symlink) and returns its path.
func makeArchive(t *testing.T, entries [][2]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.tar.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{Name: e[0], Mode: 0o755, Size: int64(len(e[1])), Typeflag: tar.TypeReg}
		if len(e[1]) > 2 && e[1][:2] == "->" {
			hdr = &tar.Header{Name: e[0], Typeflag: tar.TypeSymlink, Linkname: e[1][2:]}
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			_, _ = tw.Write([]byte(e[1]))
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	_ = f.Close()
	return path
}

// TestUnpackKeepsOnlyAllowedFiles checks the allow-list, the flattening, and
// that traversal names, nested paths and unsafe links are never written.
func TestUnpackKeepsOnlyAllowedFiles(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	arch := makeArchive(t, [][2]string{
		{"top/llama-server", "binary"},
		{"top/libllama.so.1", "lib"},
		{"top/libllama.so", "->libllama.so.1"},
		{"top/libevil.so", "->../../etc/passwd"},
		{"top/evil.sh", "x"},
		{"top/sub/libdeep.so.1", "x"},
		{"../escape.so", "x"},
		{"top/LICENSE", "text"},
	})
	if err := unpackRuntime(arch, out); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"llama-server", "libllama.so.1", "libllama.so", "LICENSE"} {
		if _, err := os.Lstat(filepath.Join(out, name)); err != nil {
			t.Fatalf("%s missing: %v", name, err)
		}
	}
	for _, name := range []string{"evil.sh", "libevil.so", "libdeep.so.1"} {
		if _, err := os.Lstat(filepath.Join(out, name)); err == nil {
			t.Fatalf("%s must not be written", name)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, "escape.so")); err == nil {
		t.Fatal("a path outside the folder was written")
	}
	if fi, _ := os.Stat(filepath.Join(out, "llama-server")); fi.Mode().Perm()&0o100 == 0 {
		t.Fatal("llama-server is not executable")
	}
	if err := unpackRuntime(makeArchive(t, [][2]string{{"top/libx.so.1", "x"}}), t.TempDir()); err == nil {
		t.Fatal("an archive without llama-server must be refused")
	}
}

// TestDownloadChecksSizeAndHash checks a matching file is kept and a changed
// one is refused and leaves nothing behind.
func TestDownloadChecksSizeAndHash(t *testing.T) {
	body := []byte("pinned content")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
	defer srv.Close()
	s := &Service{client: srv.Client()}
	s.dl.cur = &Download{}
	sum := sha256.Sum256(body)
	dir := t.TempDir()
	p, err := s.download(context.Background(), srv.URL, int64(len(body)), hex.EncodeToString(sum[:]), dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); string(got) != string(body) {
		t.Fatal("content differs")
	}
	if _, err := s.download(context.Background(), srv.URL, int64(len(body)), "00", dir); err == nil {
		t.Fatal("a wrong hash must be refused")
	}
	if _, err := s.download(context.Background(), srv.URL, 3, hex.EncodeToString(sum[:]), dir); err == nil {
		t.Fatal("a wrong size must be refused")
	}
	if _, err := s.download(context.Background(), "http://example.com/x", 1, "00", dir); err == nil {
		t.Fatal("plain http must be refused")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("failed downloads left files behind: %d entries", len(entries))
	}
}

// TestRealInstall downloads the pinned release and checks the binary runs. It
// needs the network, so it runs only when FALCO_TEST_NET is set.
func TestRealInstall(t *testing.T) {
	if os.Getenv("FALCO_TEST_NET") == "" {
		t.Skip("set FALCO_TEST_NET=1 to download the real engine")
	}
	s := &Service{}
	s.dl.cur = &Download{}
	s.ConfigureRuntime(t.TempDir(), "")
	if !s.NeedsEngine() {
		t.Skip("no prebuilt engine for this platform")
	}
	if err := s.installRuntime(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !s.EngineReady() || s.NeedsEngine() {
		t.Fatal("the engine is not ready after install")
	}
}
