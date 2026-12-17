// This file serves the per-instance data panel of the settings screen: how much
// record data a plugin instance stores against its quota, which fields the
// agent can search, and the "Clear data" action. It names no plugin: the fields
// come from the instance's declared records, found through its metadata.
package web

import (
	"net/http"

	"falco/internal/pluginmeta"
	"falco/internal/plugins"
)

// recordsRoutes registers the data panel endpoints.
func (s *Server) recordsRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/instances/{id}/records", s.getInstanceRecords)
	m.HandleFunc("DELETE /api/instances/{id}/records", s.clearInstanceRecords)
}

// recordsView is what the data panel shows for one instance. Declared is false
// for a plugin that keeps no records, so the panel is not drawn at all.
type recordsView struct {
	Declared   bool     `json:"declared"`
	Records    int      `json:"records"`
	UsedBytes  int64    `json:"used_bytes"`
	QuotaBytes int64    `json:"quota_bytes"`
	Searchable []string `json:"searchable"`
	Private    []string `json:"private"`
}

// instanceRecordsMeta finds the instance and its declared records. It writes
// the error reply and returns false when the instance does not exist.
func (s *Server) instanceRecordsMeta(w http.ResponseWriter, r *http.Request) (plugins.Instance, pluginmeta.Records, bool) {
	inst, err := s.d.Plugins.GetInstance(r.Context(), r.PathValue("id"))
	if err != nil {
		s.pluginErr(w, err)
		return inst, nil, false
	}
	p, err := s.d.Plugins.GetPlugin(r.Context(), inst.PluginID, inst.PluginVersion)
	if err != nil {
		s.pluginErr(w, err)
		return inst, nil, false
	}
	return inst, p.Meta.Records, true
}

// fieldNames turns field paths into text lists that are never nil in JSON.
func fieldNames(paths []pluginmeta.FieldPath) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, string(p))
	}
	return out
}

// getInstanceRecords reports usage against the quota and the field classes.
// It never returns record values.
func (s *Server) getInstanceRecords(w http.ResponseWriter, r *http.Request) {
	inst, schema, ok := s.instanceRecordsMeta(w, r)
	if !ok {
		return
	}
	view := recordsView{Searchable: []string{}, Private: []string{}}
	if len(schema) == 0 || s.d.Records == nil {
		s.json(w, http.StatusOK, view)
		return
	}
	u, err := s.d.Records.Usage(r.Context(), inst.ID)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read plugin data")
		return
	}
	view = recordsView{Declared: true, Records: u.Records, UsedBytes: u.Total(), QuotaBytes: u.Quota,
		Searchable: fieldNames(schema.ContentFields()), Private: fieldNames(schema.DataFields())}
	s.json(w, http.StatusOK, view)
}

// clearInstanceRecords deletes every record the instance stores, in all
// workspaces, together with its search entries. The plugin itself stays.
func (s *Server) clearInstanceRecords(w http.ResponseWriter, r *http.Request) {
	inst, schema, ok := s.instanceRecordsMeta(w, r)
	if !ok {
		return
	}
	if len(schema) == 0 || s.d.Records == nil {
		s.fail(w, http.StatusNotFound, "this plugin keeps no data")
		return
	}
	n, err := s.d.Records.Clear(r.Context(), inst.ID)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not clear plugin data")
		return
	}
	s.json(w, http.StatusOK, map[string]int{"removed": n})
}
