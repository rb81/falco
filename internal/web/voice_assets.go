// This file serves the files a voice plugin needs inside its sandboxed frame:
// a small host page, the shared frame scripts, the plugin's browser module and
// its downloaded model files. The frame runs with an opaque origin (no
// cookies), so these routes are public and read-only. They serve only what the
// plugin's metadata pins and the host has hash-verified, so a request can never
// reach any other file. See docs/voice.md.
package web

import (
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"

	"falco/internal/voice"
)

// frameCSP is the policy of the host page. Scripts and fetches come only from
// this origin, WebAssembly may compile, the model may run in a worker the frame
// builds from a blob, and the page can load no frames.
// "sandbox allow-scripts" keeps the page sandboxed even if opened directly.
const frameCSP = "default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; worker-src blob:; connect-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'self'; sandbox allow-scripts"

// frameLibs are the shared scripts the host page loads, by public name.
var frameLibs = map[string]string{"protocol.js": "voice-protocol.js", "frame.js": "voice-frame.js", "worker.js": "voice-worker.js"}

// voiceAssetRoutes mounts the public voice routes. They are GET only.
func (s *Server) voiceAssetRoutes(root *http.ServeMux) {
	if s.d.Voice == nil {
		return
	}
	root.HandleFunc("GET /voice/host/{plugin}", s.voiceHost)
	root.HandleFunc("GET /voice/lib/{name}", s.voiceLib)
	root.HandleFunc("GET /voice/module/{file}", s.voiceModule)
	root.HandleFunc("GET /voice/module/{plugin}/{file}", s.voiceEngineModule)
	root.HandleFunc("GET /voice/engine/{plugin}/{engine}", s.voiceEngineScript)
	root.HandleFunc("GET /voice/model/{plugin}/{rest...}", s.voiceModel)
}

// frameHeaders sets the headers every voice asset carries. The frame has an
// opaque origin, so scripts and fetches need CORS and CORP to be cross-origin;
// nothing here is secret.
func frameHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	h.Set("Cache-Control", "no-cache")
}

// voiceHost serves the sandboxed frame's page for an installed voice plugin.
// For a multi-engine plugin the page names the selected engine twice, both
// derived from one resolution: an engine script that sets the global the frame
// runtime reads to address the engine's files and module, and the
// engine-explicit module URL, so the page, the global and the module bytes
// always agree on the engine even if the setting changes between requests.
// Flat plugins get neither, exactly as before. Both extra scripts are external
// files because the frame's CSP allows scripts from 'self' only.
func (s *Server) voiceHost(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("plugin")
	p, err := s.d.Voice.Client.Plugin(r.Context(), id, "")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	engineID := ""
	extraScripts := ""
	moduleURL := "/voice/module/" + id + ".js"
	if len(p.Meta.Voice.Engines) > 0 {
		engineID, err = s.d.Voice.Client.SelectedEngine(r.Context(), p)
		if errors.Is(err, voice.ErrNotConfigured) {
			http.Error(w, "pick an engine in Settings first", http.StatusConflict)
			return
		}
		if err != nil {
			http.Error(w, "voice engine unavailable", http.StatusInternalServerError)
			return
		}
		extraScripts = `<script src="/voice/engine/` + id + "/" + engineID + `"></script>`
		moduleURL = "/voice/module/" + id + "/" + engineID + ".js"
	}
	h := w.Header()
	h.Set("Content-Security-Policy", frameCSP)
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Voice</title>`+
		`<script src="/voice/lib/protocol.js"></script><script src="/voice/lib/frame.js"></script>`+
		extraScripts+`<script src="%s"></script></head><body></body></html>`, moduleURL)
}

// voiceEngineScript serves the one-line script that tells the frame runtime
// which engine the page was generated for. The engine comes from the URL (the
// host page resolved it once), so the script never re-resolves and cannot
// disagree with the page that included it.
func (s *Server) voiceEngineScript(w http.ResponseWriter, r *http.Request) {
	pluginID, engineID := r.PathValue("plugin"), r.PathValue("engine")
	p, err := s.d.Voice.Client.Plugin(r.Context(), pluginID, "")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if m, ok := voice.ModelFor(p.Meta.Voice, engineID); !ok || m.Engine == "" {
		http.NotFound(w, r)
		return
	}
	frameHeaders(w)
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	// Engine ids are validated identifier characters, so quoting is safe.
	fmt.Fprintf(w, "globalThis.FALCO_VOICE_ENGINE=%s;\n", strconv.Quote(engineID))
}

// voiceLib serves one of the shared frame scripts.
func (s *Server) voiceLib(w http.ResponseWriter, r *http.Request) {
	name, ok := frameLibs[r.PathValue("name")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	src, err := fs.ReadFile(staticFiles, "static/"+name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	frameHeaders(w)
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Write(src)
}

// voiceModule serves a plugin's browser module after the host has checked it
// against the hash in the plugin's metadata.
func (s *Server) voiceModule(w http.ResponseWriter, r *http.Request) {
	id, ok := strings.CutSuffix(r.PathValue("file"), ".js")
	if !ok {
		http.NotFound(w, r)
		return
	}
	src, err := s.d.Voice.Module(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	frameHeaders(w)
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Write(src)
}

// voiceEngineModule serves one named engine's browser module, checked against
// that engine's own pin. The frame page of a multi-engine plugin points here.
func (s *Server) voiceEngineModule(w http.ResponseWriter, r *http.Request) {
	engineID, ok := strings.CutSuffix(r.PathValue("file"), ".js")
	if !ok || engineID == "" {
		http.NotFound(w, r)
		return
	}
	src, err := s.d.Voice.EngineModule(r.Context(), r.PathValue("plugin"), engineID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	frameHeaders(w)
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Write(src)
}

// voiceModel serves one downloaded, hash-verified model or runtime file. Range
// requests and revalidation work, so large files are cheap to re-fetch.
func (s *Server) voiceModel(w http.ResponseWriter, r *http.Request) {
	rest := r.PathValue("rest")
	if path.Clean(rest) != rest || strings.HasPrefix(rest, "/") {
		http.NotFound(w, r)
		return
	}
	f, info, err := s.d.Voice.Asset(r.Context(), r.PathValue("plugin"), rest)
	if err != nil {
		if !errors.Is(err, voice.ErrNotFound) {
			http.Error(w, "voice file unavailable", http.StatusInternalServerError)
			return
		}
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	frameHeaders(w)
	w.Header().Set("Content-Type", assetType(rest))
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// assetType picks a content type from the file extension. Browsers need the
// right type for WebAssembly and module scripts.
func assetType(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".wasm":
		return "application/wasm"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".json":
		return "application/json"
	}
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}
