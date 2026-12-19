// This file registers the item types the agent can show as cards in the chat
// (see docs/refs.md): a channel message, a file (a chat attachment or a Library
// file) and a contact. Each
// source reads one stored item and describes it in the neutral card shape. A
// source knows adapters (channels, contacts), never a plugin or vendor.
package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"falco/internal/attachments"
	"falco/internal/channel"
	"falco/internal/contacts"
	"falco/internal/library"
	"falco/internal/pluginrefs"
	"falco/internal/refs"
)

// newRefs builds the registry of showable item types. Types a plugin declares
// in its metadata are resolved through the plugin adapter layer; the core types
// below always win, so a plugin cannot change how they are shown.
func newRefs(msgs *channel.Store, files *attachments.Store, lib *library.Store, plug *pluginrefs.Resolver) *refs.Registry {
	r := refs.New()
	r.SetFallback(plug.Resolve)
	r.Register("message", func(ctx context.Context, id string) (refs.Card, error) { return messageCard(ctx, msgs, id) })
	r.Register("contact", func(ctx context.Context, id string) (refs.Card, error) { return contactCard(ctx, msgs.Contacts, id) })
	r.Register("file", func(ctx context.Context, id string) (refs.Card, error) { return fileCard(ctx, files, lib, id) })
	return r
}

// number reads a numeric item id, or reports not found.
func number(id string) (int64, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n < 1 {
		return 0, refs.ErrNotFound
	}
	return n, nil
}

// messageCard describes one logged message. A received message is shown only
// once it passed the guardian and its sender is not blocked; a
// message the agent wrote is always shown, with its delivery status.
func messageCard(ctx context.Context, store *channel.Store, id string) (refs.Card, error) {
	n, err := number(id)
	if err != nil {
		return refs.Card{}, err
	}
	m, err := store.GetMessage(ctx, n)
	if err == nil && m.Direction == "in" {
		m, err = store.GetReceivedMessage(ctx, n)
	}
	if errors.Is(err, channel.ErrNotFound) {
		return refs.Card{}, refs.ErrNotFound
	}
	if err != nil {
		return refs.Card{}, err
	}
	people := func(roles ...string) string {
		var out []string
		for _, r := range m.Recipients {
			for _, want := range roles {
				if r.Role == want {
					out = append(out, who(r.Name, r.Identifier))
				}
			}
		}
		return strings.Join(out, ", ")
	}
	c := refs.Card{Title: m.Subject, Body: m.Body, Fields: []refs.Field{{Label: "Date", Value: m.CreatedAt}}}
	if c.Title == "" {
		c.Title = "(no subject)"
	}
	if m.Direction == "in" {
		c.Subtitle = "From " + people("from")
		c.Fields = append([]refs.Field{{Label: "From", Value: people("from")}}, c.Fields...)
		return c, nil
	}
	c.Subtitle = "To " + people("to", "cc", "bcc")
	c.Fields = append([]refs.Field{{Label: "To", Value: people("to")}, {Label: "Cc", Value: people("cc")}, {Label: "Status", Value: m.Status}}, c.Fields...)
	return c, nil
}

// who is a recipient as "Name <address>", or just the address.
func who(name, identifier string) string {
	if name == "" || name == identifier {
		return identifier
	}
	return name + " <" + identifier + ">"
}

// contactCard describes one person in the contact book.
func contactCard(ctx context.Context, store *contacts.Store, id string) (refs.Card, error) {
	n, err := number(id)
	if err != nil {
		return refs.Card{}, err
	}
	p, err := store.GetPerson(ctx, n)
	if errors.Is(err, contacts.ErrNotFound) {
		return refs.Card{}, refs.ErrNotFound
	}
	if err != nil {
		return refs.Card{}, err
	}
	c := refs.Card{Title: p.Name, Body: p.Notes}
	if p.Group != "" {
		c.Fields = append(c.Fields, refs.Field{Label: "Group", Value: p.Group})
	}
	for _, d := range p.Details {
		label := d.Label
		if label == "" {
			label = d.IdentifierType
		}
		c.Fields = append(c.Fields, refs.Field{Label: label, Value: d.Identifier + " (" + d.Status + ")"})
	}
	if len(p.Details) > 0 {
		c.Subtitle = p.Details[0].Identifier
	}
	return c, nil
}

// fileCard describes a file attached to a chat. An image is shown in the
// dialog; a PDF shows its name and page count (its text is read by the agent
// through the result tools).
func fileCard(ctx context.Context, store *attachments.Store, lib *library.Store, id string) (refs.Card, error) {
	var a attachments.Attachment
	var err error = attachments.ErrNotFound
	if store != nil {
		a, err = store.Meta(ctx, id)
	}
	if errors.Is(err, attachments.ErrNotFound) {
		// The agent also finds Library files by id, so try those next.
		return libraryCard(ctx, lib, id)
	}
	if err != nil {
		return refs.Card{}, err
	}
	// A bare file marker cannot safely choose between colliding source IDs.
	if lib != nil {
		_, libErr := lib.Get(ctx, id)
		if libErr == nil {
			return refs.Card{}, refs.ErrNotFound
		}
		if !errors.Is(libErr, library.ErrNotFound) {
			return refs.Card{}, libErr
		}
	}
	fileMIME, fileSize := a.MIME, a.Size
	if a.Provenance == "original" {
		fileMIME, fileSize = a.OriginalMIME, a.OriginalSize
	}
	c := refs.Card{Title: a.Name, Fields: []refs.Field{{Label: "Type", Value: fileMIME}, {Label: "Size", Value: fmt.Sprintf("%d KB", (fileSize+1023)/1024)}}}
	media := &refs.Media{Kind: "file", Name: a.Name, Size: fileSize}
	switch a.Provenance {
	case "original":
		c.Fields = append(c.Fields, refs.Field{Label: "Original", Value: "Available"})
		media.URL = "/api/attachments/" + a.ID + "/content"
	case "processed":
		c.Fields = append(c.Fields, refs.Field{Label: "Original", Value: "Not retained; processed image available"})
	default:
		c.Fields = append(c.Fields, refs.Field{Label: "Original", Value: "Not retained"})
	}
	if a.Kind == attachments.Image {
		media.Kind, media.PreviewURL = "image", "/api/attachments/"+a.ID
		c.Subtitle = "Image"
	} else {
		c.Subtitle = fmt.Sprintf("PDF, %d pages", a.Pages)
		textStatus := "Unavailable"
		if a.TextAvailable {
			textStatus = "Available"
		}
		c.Fields = append(c.Fields, refs.Field{Label: "Extracted text", Value: textStatus})
		if media.URL != "" {
			media.PreviewURL = media.URL + "?view=1"
		}
	}
	c.Media = media
	return c, nil
}

// libraryCard describes a Library file and links to its stored original.
func libraryCard(ctx context.Context, lib *library.Store, id string) (refs.Card, error) {
	if lib == nil {
		return refs.Card{}, refs.ErrNotFound
	}
	f, err := lib.Get(ctx, id)
	if errors.Is(err, library.ErrNotFound) {
		return refs.Card{}, refs.ErrNotFound
	}
	if err != nil {
		return refs.Card{}, err
	}
	status := map[string]string{"ready": "Ready", "failed": "Failed: " + f.Reason, "converting": "Processing", "queued": "Queued"}[f.Status]
	media := &refs.Media{Kind: "file", Name: f.Name, Size: int(f.Size), URL: "/api/library/" + f.ID + "/content"}
	if f.Format == "pdf" || f.Format == "text" {
		media.PreviewURL = media.URL + "?view=1"
	}
	return refs.Card{
		Title: f.Name, Subtitle: "Library file",
		Fields: []refs.Field{{Label: "Type", Value: strings.ToUpper(f.Format)}, {Label: "Size", Value: fmt.Sprintf("%d KB", (f.Size+1023)/1024)}, {Label: "Status", Value: status}},
		Media:  media,
	}, nil
}
