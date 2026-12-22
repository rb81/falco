// This file holds the shared create flow: validate, generate, then save the
// file and its source sidecar through a Saver. The chat agent's
// document_create tool and the workers' file tools both use it, so agent and
// workers follow one flow. The documents service never stores files itself;
// the Library is the only file store.
package documents

import (
	"context"
	"fmt"
)

// Saver saves one generated file and reports what was stored. The Library
// store implements it through its agent write path.
type Saver interface {
	Save(ctx context.Context, name string, data []byte) (SavedFile, error)
}

// SavedFile describes what a Saver stored.
type SavedFile struct {
	ID        string
	Name      string
	Status    string
	Author    string
	Duplicate bool
}

// CreateResult is what Create generated and stored.
type CreateResult struct {
	File     SavedFile
	Source   *SavedFile // the sidecar, when one was saved
	Format   Format
	Fidelity Fidelity
	Rule     string
	Warnings []string
}

// SidecarError reports a failure in the source sidecar of a converted
// output. The write outcome is partial (or would have been), so it must be
// surfaced as a mutating write, never as "nothing was written".
type SidecarError struct {
	File SavedFile // the converted file, when it was already saved
	Err  error
}

func (e *SidecarError) Error() string {
	if e.File.Name != "" {
		return fmt.Sprintf("documents: saved %s but the source sidecar failed: %v", e.File.Name, e.Err)
	}
	return fmt.Sprintf("documents: the source sidecar failed: %v", e.Err)
}

func (e *SidecarError) Unwrap() error { return e.Err }

// Create validates the input and meta, generates one file in the output
// format and saves it through saver, with the source sidecar when one
// applies. Meta.Title names the files; Meta.Description is validated with it.
func Create(ctx context.Context, in Input, out Format, opts Options, meta Meta, saver Saver) (CreateResult, error) {
	if err := ValidateMeta(meta); err != nil {
		return CreateResult{}, err
	}
	res, err := Generate(in, out, opts)
	if err != nil {
		return CreateResult{}, err
	}
	// Generate the sidecar before saving anything, so a sidecar failure
	// cannot leave a half-written pair. Any SidecarFor error is still wrapped
	// in SidecarError: once generation has succeeded the write is mutating,
	// and a partial write must never be reported as "nothing was written".
	sidecar, serr := SidecarFor(in, res.Format, opts)
	if serr != nil {
		return CreateResult{}, &SidecarError{Err: serr}
	}
	created := CreateResult{Format: res.Format, Fidelity: res.Fidelity, Rule: res.Rule, Warnings: res.Warnings}
	f, err := saver.Save(ctx, FileName(meta.Title, res.Format), res.Bytes)
	if err != nil {
		return CreateResult{}, err
	}
	created.File = f
	if sidecar != nil {
		sf, saveErr := saver.Save(ctx, FileName(meta.Title, sidecar.Format), sidecar.Bytes)
		if saveErr != nil {
			return CreateResult{}, &SidecarError{File: f, Err: saveErr}
		}
		created.Source = &sf
	}
	return created, nil
}
