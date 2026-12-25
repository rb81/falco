// This file implements the chat agent's web-reading tools (web_fetch and
// web_read) on top of the reading adapter. The adapter owns grants, fetching
// and the plugin call; this file only validates arguments, frames results and
// decides which failures are plain feedback for the model.
package orchestrator

import (
	"context"
	"errors"

	"falco/internal/reading"
)

// readingFeedback marks a web-reading error the model can act on: a refused or
// failed read whose outcome is certain — nothing was stored, or an approval
// request was recorded — so it is reported back instead of ending the run.
type readingFeedback struct{ err error }

func (e readingFeedback) Error() string { return e.err.Error() }
func (e readingFeedback) Unwrap() error { return e.err }

// readingTool runs web_fetch and web_read. A fetch that stores a page is
// mutating; every failure except a plugin failure is certain (the plugin
// validates and extracts before it stores, and a failed fetch never reaches
// it), so it comes back as feedback. A plugin failure may have stored parts
// before failing, so it stays mutating and the run stops for review.
func (l *Loop) readingTool(ctx context.Context, name string, raw []byte) (any, bool, error) {
	switch name {
	case "web_fetch":
		var a struct {
			URL        string `json:"url"`
			InstanceID string `json:"instance_id"`
		}
		if err := decodeArgs(name, raw, &a); err != nil {
			return nil, false, err
		}
		if l.reading == nil {
			return nil, false, errors.New("web reading is not enabled")
		}
		res, err := l.reading.Fetch(ctx, a.InstanceID, a.URL)
		if err != nil {
			if errors.Is(err, reading.ErrPlugin) {
				return nil, true, err
			}
			// A cancelled run is never model feedback.
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, false, err
			}
			return nil, false, readingFeedback{err}
		}
		return res, true, nil
	case "web_read":
		var a struct {
			ID         string `json:"id"`
			Start      int    `json:"start"`
			Count      int    `json:"count"`
			InstanceID string `json:"instance_id"`
		}
		if err := decodeArgs(name, raw, &a); err != nil {
			return nil, false, err
		}
		if l.reading == nil {
			return nil, false, errors.New("web reading is not enabled")
		}
		res, err := l.reading.Read(ctx, a.InstanceID, a.ID, a.Start, a.Count)
		if err != nil {
			return nil, false, readingFeedback{err}
		}
		return res, false, nil
	}
	return nil, false, errors.New("unauthorized internal operation")
}
