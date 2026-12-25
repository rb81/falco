// This file serves the Backup settings page: listing the archives in the data
// directory's backups folder, creating a one-time backup, downloading an
// archive and deleting one. All archive work runs through internal/backup;
// this file only maps HTTP to it and shapes the replies.
package web

import (
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"falco/internal/backup"
)

// backupRoutes registers the backup endpoints.
func (s *Server) backupRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/backups", s.listBackups)
	m.HandleFunc("POST /api/backups", s.createBackup)
	m.HandleFunc("GET /api/backups/{name}/download", s.downloadBackup)
	m.HandleFunc("DELETE /api/backups/{name}", s.deleteBackup)
	m.HandleFunc("GET /api/backups/schedule", s.getBackupSchedule)
	m.HandleFunc("PUT /api/backups/schedule", s.putBackupSchedule)
}

// backupRow shapes one archive for the settings page. One-time archives carry
// their expiry, computed from the creation time in the name.
func backupRow(in backup.Info, now time.Time) map[string]any {
	row := map[string]any{
		"name":     in.Name,
		"size":     in.Size,
		"created":  in.Created.UTC().Format(time.RFC3339),
		"one_time": in.OneTime,
	}
	if in.OneTime {
		expires := in.Created.Add(backup.OneTimeMaxAge)
		row["expires"] = expires.UTC().Format(time.RFC3339)
		row["expired"] = now.After(expires)
	}
	return row
}

// listBackups answers GET /api/backups with the archives newest first.
func (s *Server) listBackups(w http.ResponseWriter, r *http.Request) {
	if s.d.Backups == nil {
		s.fail(w, http.StatusNotImplemented, "backups are not available")
		return
	}
	infos, err := s.d.Backups.List()
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not list backups")
		return
	}
	now := time.Now()
	out := make([]map[string]any, 0, len(infos))
	for _, in := range infos {
		out = append(out, backupRow(in, now))
	}
	s.json(w, http.StatusOK, map[string]any{"backups": out})
}

// createBackup answers POST /api/backups with a new one-time archive. The
// passphrase arrives in the JSON body over the loopback origin (the same trust
// boundary as the sign-in password) and is never stored or logged; a one-time
// archive is not kept past its expiry.
func (s *Server) createBackup(w http.ResponseWriter, r *http.Request) {
	if s.d.Backups == nil {
		s.fail(w, http.StatusNotImplemented, "backups are not available")
		return
	}
	var body struct {
		Passphrase string `json:"passphrase"`
	}
	if !s.readJSON(w, r, &body) {
		return
	}
	info, err := s.d.Backups.Create(r.Context(), true, body.Passphrase)
	if err != nil {
		switch {
		case errors.Is(err, backup.ErrShortPassphrase):
			s.fail(w, http.StatusBadRequest, "the passphrase must be at least 12 characters")
		case errors.Is(err, backup.ErrInvalid):
			s.fail(w, http.StatusBadRequest, "could not create the backup")
		default:
			s.fail(w, http.StatusInternalServerError, "could not create the backup")
		}
		return
	}
	s.json(w, http.StatusCreated, map[string]any{"backup": backupRow(info, time.Now())})
}

// downloadBackup serves one archive as an attachment. The name is validated by
// the service, so the path cannot traverse.
func (s *Server) downloadBackup(w http.ResponseWriter, r *http.Request) {
	if s.d.Backups == nil {
		s.fail(w, http.StatusNotImplemented, "backups are not available")
		return
	}
	path, err := s.d.Backups.Path(r.PathValue("name"))
	if err != nil {
		s.fail(w, http.StatusNotFound, "no such backup")
		return
	}
	if _, err := os.Stat(path); err != nil {
		s.fail(w, http.StatusNotFound, "no such backup")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+r.PathValue("name")+`"`)
	http.ServeFile(w, r, path)
}

// deleteBackup removes one archive.
func (s *Server) deleteBackup(w http.ResponseWriter, r *http.Request) {
	if s.d.Backups == nil {
		s.fail(w, http.StatusNotImplemented, "backups are not available")
		return
	}
	err := s.d.Backups.Delete(r.PathValue("name"))
	if err != nil {
		if errors.Is(err, backup.ErrInvalid) || errors.Is(err, os.ErrNotExist) {
			s.fail(w, http.StatusNotFound, "no such backup")
			return
		}
		s.fail(w, http.StatusInternalServerError, "could not delete the backup")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// scheduleRow shapes the saved schedule for the settings page.
func scheduleRow(sch backup.Schedule, passphraseSet bool) map[string]any {
	row := map[string]any{
		"enabled":        sch.Enabled,
		"interval":       sch.Interval,
		"retention":      sch.Retention,
		"passphrase_set": passphraseSet,
	}
	if !sch.LastRun.IsZero() {
		row["last_run"] = sch.LastRun.UTC().Format(time.RFC3339)
	}
	return row
}

// getBackupSchedule answers GET /api/backups/schedule with the saved schedule
// and whether a passphrase is on file.
func (s *Server) getBackupSchedule(w http.ResponseWriter, r *http.Request) {
	if s.d.Backups == nil {
		s.fail(w, http.StatusNotImplemented, "backups are not available")
		return
	}
	sch, err := s.d.Backups.Schedule(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load the schedule")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"schedule": scheduleRow(sch, s.d.Backups.PassphraseSet())})
}

// putBackupSchedule saves the schedule. The passphrase field is optional: an
// empty one keeps the passphrase already on file, and switching on without any
// passphrase is refused. Error texts name no secrets.
func (s *Server) putBackupSchedule(w http.ResponseWriter, r *http.Request) {
	if s.d.Backups == nil {
		s.fail(w, http.StatusNotImplemented, "backups are not available")
		return
	}
	var body struct {
		Enabled    bool   `json:"enabled"`
		Interval   string `json:"interval"`
		Retention  int    `json:"retention"`
		Passphrase string `json:"passphrase"`
	}
	if !s.readJSON(w, r, &body) {
		return
	}
	sch := backup.Schedule{Enabled: body.Enabled, Interval: body.Interval, Retention: body.Retention}
	if err := s.d.Backups.SaveSchedule(r.Context(), sch, body.Passphrase); err != nil {
		switch {
		case errors.Is(err, backup.ErrShortPassphrase):
			s.fail(w, http.StatusBadRequest, "the passphrase must be at least 12 characters")
		case errors.Is(err, backup.ErrInvalid):
			// The validation messages carry no secrets; strip the package prefix.
			msg := strings.TrimPrefix(err.Error(), "backup: invalid argument: ")
			s.fail(w, http.StatusBadRequest, strings.TrimPrefix(msg, "backup: "))
		default:
			s.fail(w, http.StatusInternalServerError, "could not save the schedule")
		}
		return
	}
	saved, err := s.d.Backups.Schedule(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load the schedule")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"schedule": scheduleRow(saved, s.d.Backups.PassphraseSet())})
}
