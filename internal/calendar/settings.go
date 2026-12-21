// This file stores the per-calendar settings the adapter owns: whether
// invitations are allowed, which mail account (if any) may send them when the
// calendar server does not, how often the calendar is refreshed, and what the
// last check of the server's scheduling support found. The plugin never sees
// or changes these; they are the user's choices and the adapter's own findings.
package calendar

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Refresh interval limits, in seconds.
const (
	DefaultRefreshSeconds = 300
	MinRefreshSeconds     = 60
	MaxRefreshSeconds     = 86400
)

// Scheduling probe results for Settings.ServerSends.
const (
	SendsUnknown = -1
	SendsNo      = 0
	SendsYes     = 1
)

// Settings are the adapter-owned settings of one calendar instance.
type Settings struct {
	InstanceID string `json:"instance_id"`
	// InviteEnabled lets the agent add attendees to events. On by default.
	InviteEnabled bool `json:"invite_enabled"`
	// MailInstanceID is the mail account used to send invitations when the
	// calendar server does not. Empty means none (the default).
	MailInstanceID string `json:"mail_instance_id"`
	// RefreshSeconds is how often the calendar is re-read in the background.
	RefreshSeconds int `json:"refresh_seconds"`
	// ServerSends is SendsUnknown, SendsNo or SendsYes: whether the server
	// itself sends invitations. It is the user's choice when ServerMode is
	// "yes" or "no", otherwise what the last probe found.
	ServerSends int `json:"server_sends"`
	// ServerMode is "auto" (trust the probe, the default), "yes" or "no".
	ServerMode string `json:"server_mode"`
	// Detected is what the last probe found, whatever the user chose.
	Detected int `json:"detected"`
	// Organizer is the address the server uses as the user's own.
	Organizer string `json:"organizer"`
	// RefreshedAt is the time of the last successful refresh, RFC 3339.
	RefreshedAt string `json:"refreshed_at"`
	// RefreshError is the reason the last refresh failed, or empty.
	RefreshError string `json:"refresh_error"`
}

// defaultSettings are the settings of a calendar that has never been changed.
func defaultSettings(instanceID string) Settings {
	return Settings{InstanceID: instanceID, InviteEnabled: true, RefreshSeconds: DefaultRefreshSeconds, ServerSends: SendsUnknown, ServerMode: "auto", Detected: SendsUnknown}
}

// Settings returns the settings of a calendar instance, or the defaults when
// none were saved.
func (c *Client) Settings(ctx context.Context, instanceID string) (Settings, error) {
	if c.opts.DB == nil {
		return defaultSettings(instanceID), nil
	}
	st := defaultSettings(instanceID)
	var enabled int
	err := c.opts.DB.QueryRowContext(ctx, `SELECT invite_enabled, mail_instance_id, refresh_seconds, server_sends, organizer, refreshed_at, refresh_error, server_sends_mode
		FROM calendar_settings WHERE instance_id = ?`, instanceID).
		Scan(&enabled, &st.MailInstanceID, &st.RefreshSeconds, &st.ServerSends, &st.Organizer, &st.RefreshedAt, &st.RefreshError, &st.ServerMode)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return Settings{}, err
	}
	st.InviteEnabled = enabled == 1
	st.Detected = st.ServerSends
	switch st.ServerMode {
	case "yes":
		st.ServerSends = SendsYes
	case "no":
		st.ServerSends = SendsNo
	}
	return st, nil
}

// SettingsUpdate holds the user's choices; a nil field is left alone.
type SettingsUpdate struct {
	InviteEnabled  *bool
	MailInstanceID *string
	RefreshSeconds *int
	// ServerMode is "auto", "yes" or "no".
	ServerMode *string
}

// UpdateSettings saves the user's choices for a calendar. The mail account
// must be able to send invitations now (checked by the mailer), and a changed
// choice clears the stored probe result so the next send looks again.
func (c *Client) UpdateSettings(ctx context.Context, instanceID string, u SettingsUpdate) (Settings, error) {
	if c.opts.DB == nil {
		return Settings{}, fmt.Errorf("%w: calendar settings are not available", ErrUnsupported)
	}
	if _, err := c.instance(ctx, instanceID); err != nil {
		return Settings{}, err
	}
	st, err := c.Settings(ctx, instanceID)
	if err != nil {
		return Settings{}, err
	}
	if u.InviteEnabled != nil {
		st.InviteEnabled = *u.InviteEnabled
	}
	if u.RefreshSeconds != nil {
		if *u.RefreshSeconds < MinRefreshSeconds || *u.RefreshSeconds > MaxRefreshSeconds {
			return Settings{}, invalid("refresh interval must be between %d and %d seconds", MinRefreshSeconds, MaxRefreshSeconds)
		}
		st.RefreshSeconds = *u.RefreshSeconds
	}
	if u.ServerMode != nil {
		switch *u.ServerMode {
		case "auto", "yes", "no":
			st.ServerMode = *u.ServerMode
		default:
			return Settings{}, invalid("server_mode must be auto, yes or no")
		}
	}
	if u.MailInstanceID != nil {
		if *u.MailInstanceID != "" {
			if c.opts.Mailer == nil {
				return Settings{}, invalid("sending invitations by email is not available")
			}
			if _, err := c.opts.Mailer.SenderAddress(ctx, *u.MailInstanceID); err != nil {
				return Settings{}, invalid("that account cannot send calendar invitations: %v", err)
			}
		}
		st.MailInstanceID = *u.MailInstanceID
	}
	enabled := 0
	if st.InviteEnabled {
		enabled = 1
	}
	_, err = c.opts.DB.ExecContext(ctx, `INSERT INTO calendar_settings(instance_id, invite_enabled, mail_instance_id, refresh_seconds, server_sends_mode)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT(instance_id) DO UPDATE SET invite_enabled = excluded.invite_enabled,
		mail_instance_id = excluded.mail_instance_id, refresh_seconds = excluded.refresh_seconds, server_sends_mode = excluded.server_sends_mode`,
		instanceID, enabled, st.MailInstanceID, st.RefreshSeconds, st.ServerMode)
	if err != nil {
		return Settings{}, err
	}
	return c.Settings(ctx, instanceID)
}

// saveProbe stores what the scheduling check found.
func (c *Client) saveProbe(ctx context.Context, instanceID string, sends bool, organizer string) error {
	if c.opts.DB == nil {
		return nil
	}
	v := SendsNo
	if sends {
		v = SendsYes
	}
	_, err := c.opts.DB.ExecContext(ctx, `INSERT INTO calendar_settings(instance_id, server_sends, organizer, probed_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(instance_id) DO UPDATE SET server_sends = excluded.server_sends, organizer = excluded.organizer, probed_at = excluded.probed_at`,
		instanceID, v, organizer, time.Now().UTC().Format(time.RFC3339))
	return err
}

// saveRefresh stores the outcome of a background refresh.
func (c *Client) saveRefresh(ctx context.Context, instanceID string, refreshErr error) error {
	if c.opts.DB == nil {
		return nil
	}
	at, msg := time.Now().UTC().Format(time.RFC3339), ""
	if refreshErr != nil {
		msg = boundedDetail(refreshErr.Error())
	}
	_, err := c.opts.DB.ExecContext(ctx, `INSERT INTO calendar_settings(instance_id, refreshed_at, refresh_error) VALUES (?, ?, ?)
		ON CONFLICT(instance_id) DO UPDATE SET refreshed_at = excluded.refreshed_at, refresh_error = excluded.refresh_error`,
		instanceID, at, msg)
	return err
}
