// This file holds the in-app notifications (the bell) and the "seen" marker
// that lets the chat list show which conversations need attention.
//
// Notifications are created by database triggers, so they appear no matter
// which part of Falco finished the work and in the same transaction as the
// change itself. The browser only reads, marks and deletes them.
package web

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
)

// maxNotifications is how many notifications are kept; older ones are removed.
const maxNotifications = 200

// uiStateSchema creates the tables and triggers on first start. Everything is
// "IF NOT EXISTS", so running it again is harmless.
const uiStateSchema = `
CREATE TABLE IF NOT EXISTS notifications (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	kind TEXT NOT NULL,
	title TEXT NOT NULL,
	body TEXT NOT NULL DEFAULT '',
	link TEXT NOT NULL DEFAULT '',
	conversation_id TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	is_read INTEGER NOT NULL DEFAULT 0 CHECK(is_read IN (0, 1))
);
CREATE TABLE IF NOT EXISTS conversation_seen (
	conversation_id TEXT PRIMARY KEY,
	turn_id INTEGER NOT NULL DEFAULT 0
);
CREATE TRIGGER IF NOT EXISTS notify_worker_done AFTER UPDATE OF status ON workers
WHEN new.status IN ('completed', 'failed', 'limit_reached') AND old.status <> new.status
BEGIN
	INSERT INTO notifications(kind, title, body, link, conversation_id, created_at)
	VALUES (
		CASE new.status WHEN 'completed' THEN 'task_done' WHEN 'limit_reached' THEN 'task_limit' ELSE 'task_failed' END,
		CASE new.status WHEN 'completed' THEN 'A worker is back with results'
			WHEN 'limit_reached' THEN 'A worker ran out of room' ELSE 'A worker hit a snag' END,
		substr(new.goal, 1, 120),
		'#/tasks/' || new.id,
		COALESCE((SELECT conversation_id FROM worker_origins WHERE worker_id = new.id), ''),
		strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
END;
CREATE TRIGGER IF NOT EXISTS notify_agent_replied AFTER UPDATE OF state ON conversation_runs
WHEN old.state = 'running' AND new.state <> 'running'
BEGIN
	INSERT INTO notifications(kind, title, body, link, conversation_id, created_at)
	VALUES (
		CASE WHEN new.state = 'idle' AND new.outcome = 'completed' THEN 'reply' ELSE 'reply_problem' END,
		CASE WHEN new.state = 'idle' AND new.outcome = 'completed' THEN 'Falco has replied'
			ELSE 'Falco needs a look' END,
		COALESCE(NULLIF((SELECT title FROM conversations WHERE id = new.conversation_id), ''), 'A conversation'),
		'#/chat/' || new.conversation_id,
		new.conversation_id,
		strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
END;`

// initUIState creates the notification and seen-marker storage. When the seen
// table is new, existing conversations are marked as seen so an upgrade does
// not flag every old chat as unread.
func initUIState(ctx context.Context, db *sql.DB) error {
	var existed int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'conversation_seen'`).Scan(&existed); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, uiStateSchema); err != nil {
		return err
	}
	if existed == 0 {
		_, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO conversation_seen(conversation_id, turn_id)
			SELECT conversation_id, max(id) FROM conversation_turns GROUP BY conversation_id`)
		return err
	}
	return nil
}

// notifyRoutes registers the notification and seen endpoints.
func (s *Server) notifyRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/notifications", s.listNotifications)
	m.HandleFunc("POST /api/notifications/read-all", s.readAllNotifications)
	m.HandleFunc("DELETE /api/notifications", s.deleteAllNotifications)
	m.HandleFunc("POST /api/notifications/{id}/read", s.readNotification)
	m.HandleFunc("DELETE /api/notifications/{id}", s.deleteNotification)
	m.HandleFunc("POST /api/conversations/{id}/seen", s.markSeen)
}

// notificationJSON is one notification as the bell shows it.
type notificationJSON struct {
	ID           int64  `json:"id"`
	Kind         string `json:"kind"`
	Title        string `json:"title"`
	Body         string `json:"body"`
	Link         string `json:"link"`
	Conversation string `json:"conversation_id"`
	Created      string `json:"created_at"`
	Read         bool   `json:"read"`
}

// listNotifications returns the newest notifications and the unread count.
func (s *Server) listNotifications(w http.ResponseWriter, r *http.Request) {
	_, _ = s.d.DB.ExecContext(r.Context(), `DELETE FROM notifications WHERE id <= (SELECT COALESCE(max(id), 0) FROM notifications) - ?`, maxNotifications)
	rows, err := s.d.DB.QueryContext(r.Context(), `SELECT id, kind, title, body, link, conversation_id, created_at, is_read
		FROM notifications ORDER BY id DESC LIMIT ?`, maxNotifications)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read notifications")
		return
	}
	defer rows.Close()
	out := []notificationJSON{}
	unread := 0
	for rows.Next() {
		var n notificationJSON
		if err := rows.Scan(&n.ID, &n.Kind, &n.Title, &n.Body, &n.Link, &n.Conversation, &n.Created, &n.Read); err != nil {
			s.fail(w, http.StatusInternalServerError, "could not read notifications")
			return
		}
		n.Body = s.redact(n.Body)
		if !n.Read {
			unread++
		}
		out = append(out, n)
	}
	if rows.Err() != nil {
		s.fail(w, http.StatusInternalServerError, "could not read notifications")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"notifications": out, "unread": unread})
}

// notificationID reads the numeric path id.
func (s *Server) notificationID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		s.fail(w, http.StatusNotFound, "not found")
		return 0, false
	}
	return id, true
}

// readNotification marks one notification as read.
func (s *Server) readNotification(w http.ResponseWriter, r *http.Request) {
	if id, ok := s.notificationID(w, r); ok {
		s.exec(w, r, `UPDATE notifications SET is_read = 1 WHERE id = ?`, id)
	}
}

// readAllNotifications marks every notification as read.
func (s *Server) readAllNotifications(w http.ResponseWriter, r *http.Request) {
	s.exec(w, r, `UPDATE notifications SET is_read = 1 WHERE is_read = 0`)
}

// deleteNotification removes one notification.
func (s *Server) deleteNotification(w http.ResponseWriter, r *http.Request) {
	if id, ok := s.notificationID(w, r); ok {
		s.exec(w, r, `DELETE FROM notifications WHERE id = ?`, id)
	}
}

// deleteAllNotifications empties the bell.
func (s *Server) deleteAllNotifications(w http.ResponseWriter, r *http.Request) {
	s.exec(w, r, `DELETE FROM notifications`)
}

// exec runs one write for a notification endpoint and answers with its result.
func (s *Server) exec(w http.ResponseWriter, r *http.Request, query string, args ...any) {
	if _, err := s.d.DB.ExecContext(r.Context(), query, args...); err != nil {
		s.fail(w, http.StatusInternalServerError, "could not update notifications")
		return
	}
	s.json(w, http.StatusOK, map[string]bool{"ok": true})
}

// markSeen records that the user has seen a conversation up to its latest
// message, and marks that chat's notifications as read.
func (s *Server) markSeen(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok {
		return
	}
	if _, err := s.d.DB.ExecContext(r.Context(), `INSERT INTO conversation_seen(conversation_id, turn_id)
		VALUES (?, COALESCE((SELECT max(id) FROM conversation_turns WHERE conversation_id = ?), 0))
		ON CONFLICT(conversation_id) DO UPDATE SET turn_id = excluded.turn_id`, id, id); err != nil {
		s.fail(w, http.StatusInternalServerError, "could not save")
		return
	}
	s.exec(w, r, `UPDATE notifications SET is_read = 1 WHERE conversation_id = ? AND kind IN ('reply', 'reply_problem')`, id)
}
