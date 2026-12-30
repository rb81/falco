// This file tests that a multi-engine voice package keeps its engine modules
// through both install paths — the store download and the zip upload — so the
// modules the review verified are the modules the install stores.
package web

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"falco/internal/auth"
	"falco/internal/pluginpkg"
	"falco/internal/plugins"
	"falco/internal/pluginstore"
	"falco/internal/storage"
)

// engineModule is the stand-in browser module of the test voice plugin.
var engineModule = []byte("// engine module\n")

// multiEngineSource builds a minimal valid multi-engine voice plugin pinning
// engineModule as the module of both engines.
func multiEngineSource() string {
	sum := sha256.Sum256(engineModule)
	hash := hex.EncodeToString(sum[:])
	engine := func(id string) string {
		return fmt.Sprintf(`    - id: %s
      label: Engine %s
      detail: Fast, small download
      version: 1.0.0
      voices:
        - { id: one, label: One, gender: female, language: en-US }
      module: { sha256: %s, size: %d }
      sources:
        - id: main
          base_url: https://models.example.com/repo/
          licence: Apache-2.0
          version: "1"
          files:
            - { path: model.onnx, sha256: %s, size: 1000 }
`, id, id, hash, len(engineModule), hash)
	}
	return fmt.Sprintf(`/*
---
id: test-voice
name: Test voice
version: 1.0.0
author: Test Author
published: "2026-01-01"
adapter: voice
purpose: Speak.
permissions:
  helpers: [log]
settings:
  - name: engine
    label: Engine
    type: enum
    options: [first, second]
voice:
  kind: tts
  runtime: browser
  engine_setting: engine
  engines:
%s%s---
*/
export function speak() {}
`, engine("first"), engine("second"))
}

// testZipFiles packs name/content pairs into a zip, like the registry build.
func testZipFiles(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range []string{"plugin.js", "module-first.js", "module-second.js"} {
		b, ok := files[name]
		if !ok {
			continue
		}
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// multiEngineZip builds the test voice package zip with both engine modules.
func multiEngineZip(t *testing.T) []byte {
	t.Helper()
	return testZipFiles(t, map[string][]byte{
		"plugin.js":        []byte(multiEngineSource()),
		"module-first.js":  engineModule,
		"module-second.js": engineModule,
	})
}

// assertModulesStored checks that both engine modules were stored with the
// installed version, the failure the install paths had before InstallFiles.
func assertModulesStored(t *testing.T, store *plugins.Store, id, version string) {
	t.Helper()
	for _, name := range []string{"module-first.js", "module-second.js"} {
		b, ok, err := store.FileOf(t.Context(), id, version, name)
		if err != nil || !ok || string(b) != string(engineModule) {
			t.Fatalf("stored %s = %q, found=%v, err=%v", name, b, ok, err)
		}
	}
}

// TestStoreInstallKeepsEngineModules checks the store download and install
// path end to end with a multi-engine voice package.
func TestStoreInstallKeepsEngineModules(t *testing.T) {
	s, _, listing, db, call := storeTestServer(t)
	pluginStore := plugins.NewStore(db, nil, nil)
	s.d.Plugins = pluginStore
	s.registryStaging = pluginpkg.NewStaging(time.Minute, 4)
	zipData := multiEngineZip(t)
	listing.idx = &pluginstore.Index{Plugins: []pluginstore.IndexPlugin{{
		ID: "test-voice", Name: "Test voice", Adapter: "voice", Latest: "1.0.0",
		Versions: []pluginstore.IndexVersion{{Version: "1.0.0", ZipSHA256: sha256Hex(zipData), Size: len(zipData), URL: "plugins/test-voice/versions/1.0.0/plugin.zip"}},
	}}}
	listing.pkg = zipData

	if w := call("POST", "/api/store/enable", `{"terms_version":"`+pluginstore.CurrentTermsVersion+`"}`); w.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", w.Code, w.Body)
	}
	w := call("POST", "/api/store/download", `{"id":"test-voice","version":"1.0.0"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("download: %d %s", w.Code, w.Body)
	}
	var out struct {
		Review pluginpkg.Review `json:"review"`
		Token  string           `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Review.Blocked || out.Token == "" {
		t.Fatalf("review: blocked=%v token=%q %s", out.Review.Blocked, out.Token, w.Body)
	}
	if w := call("POST", "/api/store/install/"+out.Token, `{}`); w.Code != http.StatusOK {
		t.Fatalf("install: %d %s", w.Code, w.Body)
	}
	assertModulesStored(t, pluginStore, "test-voice", "1.0.0")
}

// TestUploadInstallKeepsEngineModules checks the zip upload and confirm path
// end to end with a multi-engine voice package.
func TestUploadInstallKeepsEngineModules(t *testing.T) {
	ctx := t.Context()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	authStore := auth.New(db)
	if err := authStore.Setup(ctx, "a sufficiently long test password"); err != nil {
		t.Fatal(err)
	}
	token, err := authStore.Login(ctx, "a sufficiently long test password")
	if err != nil {
		t.Fatal(err)
	}
	pluginStore := plugins.NewStore(db, nil, nil)
	s := &Server{cfg: Config{MaxBodyBytes: DefaultMaxBodyBytes}, origin: "http://example.test", cookie: "session",
		d: Deps{Auth: authStore, Plugins: pluginStore}}
	s.staging = pluginpkg.NewStaging(time.Minute, 4)
	mux := http.NewServeMux()
	s.pluginRoutes(mux)
	handler := s.requireSession(mux)

	// Upload the zip as the browser does: raw body, application/zip.
	req := httptest.NewRequest("POST", "/api/plugins/upload", bytes.NewReader(multiEngineZip(t)))
	req.Header.Set("X-Falco-Request", "1")
	req.Header.Set("Origin", s.origin)
	req.Header.Set("Content-Type", "application/zip")
	req.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
	req.Header.Set("X-Falco-CSRF", auth.CSRFToken(token))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	var out struct {
		Review pluginpkg.Review `json:"review"`
		Token  string           `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Review.Blocked || out.Token == "" {
		t.Fatalf("review: blocked=%v token=%q %s", out.Review.Blocked, out.Token, w.Body)
	}

	// Confirm installs the reviewed package with its engine modules.
	req = httptest.NewRequest("POST", "/api/plugins/upload/"+out.Token+"/confirm", strings.NewReader(`{}`))
	req.Header.Set("X-Falco-Request", "1")
	req.Header.Set("Origin", s.origin)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
	req.Header.Set("X-Falco-CSRF", auth.CSRFToken(token))
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", w.Code, w.Body)
	}
	assertModulesStored(t, pluginStore, "test-voice", "1.0.0")
}
