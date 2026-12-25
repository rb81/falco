// This file serves the Backup settings page: listing the archives in the data
// directory's backups folder, creating a one-time backup, downloading an
// archive and deleting one. All archive work runs through internal/backup;
// this file only maps HTTP to it and shapes the replies.
package web

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"falco/internal/backup"
)

// maxPassphraseBytes bounds the passphrase part of a restore upload.
const maxPassphraseBytes = 4096

// backupRoutes registers the backup endpoints.
func (s *Server) backupRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/backups", s.listBackups)
	m.HandleFunc("POST /api/backups", s.createBackup)
	m.HandleFunc("GET /api/backups/{name}/download", s.downloadBackup)
	m.HandleFunc("DELETE /api/backups/{name}", s.deleteBackup)
	m.HandleFunc("GET /api/backups/schedule", s.getBackupSchedule)
	m.HandleFunc("PUT /api/backups/schedule", s.putBackupSchedule)
	m.HandleFunc("GET /api/backups/restore", s.getRestoreState)
	m.HandleFunc("POST /api/backups/restore", s.restoreUpload)
	m.HandleFunc("POST /api/backups/{name}/restore", s.restoreStored)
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

// failStage maps a staging failure to a readable status. No error text names
// secrets; the passphrase never appears in any of these errors.
func (s *Server) failStage(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, backup.ErrWrongPassphrase):
		s.fail(w, http.StatusBadRequest, "wrong passphrase")
	case errors.Is(err, backup.ErrUnsupportedVersion):
		s.fail(w, http.StatusBadRequest, "the archive was made by a newer version of Falco")
	case errors.Is(err, backup.ErrInvalidArchive):
		s.fail(w, http.StatusBadRequest, "the archive could not be verified")
	default:
		s.fail(w, http.StatusInternalServerError, "could not stage the restore")
	}
}

// getRestoreState answers GET /api/backups/restore with whether a restore is
// waiting to be applied at the next start.
func (s *Server) getRestoreState(w http.ResponseWriter, r *http.Request) {
	if s.d.Backups == nil {
		s.fail(w, http.StatusNotImplemented, "backups are not available")
		return
	}
	name, ok := s.d.Backups.StagedRestore()
	s.json(w, http.StatusOK, map[string]any{"staged": ok, "name": name})
}

// restoreStored stages the stored archive named in the path. The swap happens
// at the next start; this only verifies and materializes.
func (s *Server) restoreStored(w http.ResponseWriter, r *http.Request) {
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
	path, err := s.d.Backups.Path(r.PathValue("name"))
	if err != nil {
		s.fail(w, http.StatusNotFound, "no such backup")
		return
	}
	if _, err := os.Stat(path); err != nil {
		s.fail(w, http.StatusNotFound, "no such backup")
		return
	}
	if _, err := s.d.Backups.Stage(path, body.Passphrase, time.Now()); err != nil {
		s.failStage(w, err)
		return
	}
	s.json(w, http.StatusOK, map[string]any{"staged": true})
}

// restoreUpload stages an uploaded archive, for recovering onto a fresh
// installation. The multipart form carries the archive as "file" and the
// passphrase as "passphrase"; any other part is refused. The upload streams
// to an owner-only temp file that is removed either way, and the body limit
// (see uploadBodyLimit) matches the archive format's own bound.
func (s *Server) restoreUpload(w http.ResponseWriter, r *http.Request) {
	if s.d.Backups == nil {
		s.fail(w, http.StatusNotImplemented, "backups are not available")
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		s.fail(w, http.StatusBadRequest, "multipart form required")
		return
	}
	var passphrase, tmpPath string
	defer func() {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			s.fail(w, http.StatusBadRequest, "invalid upload")
			return
		}
		switch part.FormName() {
		case "passphrase":
			data, err := io.ReadAll(io.LimitReader(part, maxPassphraseBytes+1))
			if err != nil || len(data) > maxPassphraseBytes {
				s.fail(w, http.StatusBadRequest, "invalid passphrase")
				return
			}
			passphrase = string(data)
		case "file":
			if tmpPath != "" {
				s.fail(w, http.StatusBadRequest, "one archive file only")
				return
			}
			f, err := os.CreateTemp("", "falco-restore-upload-*")
			if err != nil {
				s.fail(w, http.StatusInternalServerError, "could not store the upload")
				return
			}
			written, copyErr := io.Copy(f, io.LimitReader(part, backup.MaxArchiveBytes+1))
			closeErr := f.Close()
			if copyErr != nil || closeErr != nil {
				_ = os.Remove(f.Name())
				s.fail(w, http.StatusBadRequest, "invalid upload")
				return
			}
			if written > backup.MaxArchiveBytes {
				_ = os.Remove(f.Name())
				s.fail(w, http.StatusRequestEntityTooLarge, "archive too large")
				return
			}
			tmpPath = f.Name()
		default:
			s.fail(w, http.StatusBadRequest, "unknown upload part")
			return
		}
	}
	if tmpPath == "" {
		s.fail(w, http.StatusBadRequest, "no archive file")
		return
	}
	if passphrase == "" {
		s.fail(w, http.StatusBadRequest, "passphrase required")
		return
	}
	if _, err := s.d.Backups.Stage(tmpPath, passphrase, time.Now()); err != nil {
		s.failStage(w, err)
		return
	}
	s.json(w, http.StatusOK, map[string]any{"staged": true})
}
