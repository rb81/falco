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

// SidecarError reports that the converted file was saved but its source
// sidecar was not. The write outcome is partial and must be surfaced as an
// uncertain write, never as "nothing happened".
type SidecarError struct {
	File SavedFile
	Err  error
}

func (e *SidecarError) Error() string {
	return fmt.Sprintf("documents: saved %s but the source sidecar failed: %v", e.File.Name, e.Err)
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
	created := CreateResult{Format: res.Format, Fidelity: res.Fidelity, Rule: res.Rule, Warnings: res.Warnings}
	f, err := saver.Save(ctx, FileName(meta.Title, res.Format), res.Bytes)
	if err != nil {
		return CreateResult{}, err
	}
	created.File = f
	if sidecar, serr := SidecarFor(in, res.Format); serr != nil {
		return CreateResult{}, serr
	} else if sidecar != nil {
		sf, saveErr := saver.Save(ctx, FileName(meta.Title, sidecar.Format), sidecar.Bytes)
		if saveErr != nil {
			return CreateResult{}, &SidecarError{File: f, Err: saveErr}
		}
		created.Source = &sf
	}
	return created, nil
}
