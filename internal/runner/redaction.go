// This file configures trusted known-secret redaction at worker output writes.
package runner

import (
	"context"
	"errors"

	"falco/internal/redact"
	"falco/internal/results"
	"falco/internal/skills"
	"falco/internal/workers"
)

// ErrRedaction means output was withheld because it could not be safely redacted.
var ErrRedaction = errors.New("worker output redaction failed")

// ErrExecution hides potentially sensitive injected errors on protected runs.
var ErrExecution = errors.New("worker execution failed")

// ErrPersistence reports a failed store operation without exposing its error text.
// It does not imply that a terminal worker state was committed.
var ErrPersistence = errors.New("worker persistence failed")

// Option carries trusted constructor configuration, never model or tool input.
type Option struct {
	redactor *redact.Redactor
}

// WithRedactor opts into exact known-secret protection with a validated snapshot.
// A nil redactor is an error, not a request for unprotected execution.
func WithRedactor(redactor *redact.Redactor) Option {
	return Option{redactor: redactor}
}

// redactOutput leaves legacy construction unchanged and never falls back on error.
func (r *Runner) redactOutput(text string) (string, error) {
	if r.redactor == nil {
		return text, nil
	}
	safe, err := r.redactor.RedactOutput(text)
	if err != nil {
		return "", ErrRedaction
	}
	return safe, nil
}

// redactionFailure records only a fixed failure reason, with no output or summary.
func (r *Runner) redactionFailure(ctx context.Context, id string) error {
	err := r.workers.Finish(ctx, id, workers.Failed, workers.ExecutionError, "", "")
	return r.protectedCause(errors.Join(ErrRedaction, r.persistenceError(err)))
}

// persistenceError replaces store diagnostics while retaining safe failure categories.
func (r *Runner) persistenceError(err error) error {
	if r.redactor == nil || err == nil || err == workers.ErrQueueEmpty {
		return err
	}
	return r.protectedCause(errors.Join(ErrPersistence, err))
}

// protectedCause discards diagnostic text and its unwrap chain, retaining all safe categories.
func (r *Runner) protectedCause(err error) error {
	if r.redactor == nil || err == nil {
		return err
	}
	var causes []error
	for _, safe := range []error{
		ErrPersistence, ErrRedaction, ErrExecution, ErrLimited, ErrStopped,
		context.Canceled, context.DeadlineExceeded,
		workers.ErrQueueEmpty, workers.ErrConflict, workers.ErrNotFound, results.ErrNotFound, skills.ErrNotFound,
	} {
		if errors.Is(err, safe) {
			causes = append(causes, safe)
		}
	}
	if len(causes) == 1 {
		return causes[0]
	}
	if len(causes) > 1 {
		return errors.Join(causes...)
	}
	return ErrExecution
}
