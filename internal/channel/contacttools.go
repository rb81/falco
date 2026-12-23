// This file holds the contact tools every channel account offers its agent.
// The contact book is shared by all plugins; a channel only decides which
// address types it understands and records itself as a source of what it adds.
//
// The agent can look people up, add people and addresses, and ask for edits
// and deletes. Only reading and adding take effect at once, and added
// addresses stay pending: they cannot be messaged until the user approves
// them. Edits and deletes are queued for the user's approval. No tool can
// approve or block an address, make someone an approver, or mark who the user
// is.
package channel

import (
	"context"
	"errors"

	"falco/internal/contacts"
	"falco/internal/plugins"
)

// Contact tool names.
const (
	OpAddContact    = "add_contact"
	OpEditContact   = "edit_contact"
	OpDeleteContact = "delete_contact"
)

// contactError turns a contact book error into an error the agent can read.
func contactError(err error) error {
	switch {
	case errors.Is(err, contacts.ErrInvalid), errors.Is(err, contacts.ErrLimit), errors.Is(err, contacts.ErrConflict):
		return invalid("%v", err)
	case errors.Is(err, contacts.ErrNotFound):
		return invalid("no such contact")
	}
	return err
}

// listContacts returns people with their approved details that this channel
// understands. Unapproved and blocked details are never shown to the agent.
func (c *Client) listContacts(ctx context.Context, p plugins.Plugin, args []byte) (any, error) {
	var in struct {
		Limit int    `json:"limit"`
		Query string `json:"query"`
		Group string `json:"group"`
	}
	if err := decodeStrict(args, &in); err != nil {
		return nil, invalid("%v", err)
	}
	if in.Limit < 0 || in.Limit > 200 {
		return nil, invalid("limit must be between 1 and 200")
	}
	if in.Limit == 0 {
		in.Limit = 50
	}
	if len(in.Query) > 200 || len(in.Group) > contacts.MaxGroup {
		return nil, invalid("query or group is too long")
	}
	people, err := c.store.Contacts.ListPeople(ctx, contacts.Filter{Query: in.Query, Group: in.Group, Status: contacts.Approved, Types: p.Meta.Identifiers, Limit: in.Limit})
	if err != nil {
		return nil, err
	}
	type detail struct {
		ID             int64  `json:"id"`
		Identifier     string `json:"identifier"`
		IdentifierType string `json:"identifier_type"`
		Label          string `json:"label,omitempty"`
		IsApprover     bool   `json:"is_approver"`
	}
	type person struct {
		ID      int64    `json:"id"`
		Name    string   `json:"name"`
		Notes   string   `json:"notes,omitempty"`
		Group   string   `json:"group,omitempty"`
		IsMe    bool     `json:"is_me"`
		Details []detail `json:"details"`
	}
	out := make([]person, 0, len(people))
	for _, pe := range people {
		row := person{ID: pe.ID, Name: pe.Name, Notes: pe.Notes, Group: pe.Group, IsMe: pe.IsMe, Details: []detail{}}
		for _, d := range pe.Details {
			row.Details = append(row.Details, detail{d.ID, d.Identifier, d.IdentifierType, d.Label, d.IsApprover})
		}
		out = append(out, row)
	}
	return map[string]any{"contacts": out}, nil
}

// addContact adds a person, or more details to an existing person. Every new
// detail is pending until the user approves it.
func (c *Client) addContact(ctx context.Context, inst plugins.Instance, p plugins.Plugin, args []byte) (any, error) {
	var in struct {
		PersonID int64  `json:"person_id"`
		Name     string `json:"name"`
		Notes    string `json:"notes"`
		Group    string `json:"group"`
		Details  []struct {
			Type       string `json:"identifier_type"`
			Identifier string `json:"identifier"`
			Label      string `json:"label"`
		} `json:"details"`
	}
	if err := decodeStrict(args, &in); err != nil {
		return nil, invalid("%v", err)
	}
	if len(in.Details) > 10 {
		return nil, invalid("at most 10 details at a time")
	}
	if in.PersonID != 0 && (in.Name != "" || in.Notes != "" || in.Group != "") {
		return nil, invalid("to change a person's name, notes or group use edit_contact")
	}
	if in.PersonID == 0 && in.Name == "" {
		return nil, invalid("name is required for a new person")
	}
	if in.PersonID != 0 && len(in.Details) == 0 {
		return nil, invalid("give at least one detail to add")
	}
	// Check every address before anything is written: the type must be one this
	// channel uses, the address must be valid, and it must be new to the book
	// and to this call. A conflict found only while writing would leave earlier
	// details of the same call stored after the tool reported an error.
	type item struct{ typ, id, label string }
	items := make([]item, 0, len(in.Details))
	seen := map[string]bool{}
	for _, d := range in.Details {
		typ := d.Type
		if typ == "" {
			typ = p.Meta.Identifiers[0]
		}
		if !contains(p.Meta.Identifiers, typ) {
			return nil, invalid("this channel does not use %q identifiers", typ)
		}
		id, err := contacts.NormalizeIdentifier(typ, d.Identifier)
		if err != nil {
			return nil, invalid("address %q: %v", boundedDetail(d.Identifier), err)
		}
		if seen[typ+"\x00"+id] {
			return nil, invalid("address %q is listed twice", boundedDetail(d.Identifier))
		}
		seen[typ+"\x00"+id] = true
		if _, err := c.store.Contacts.FindDetail(ctx, typ, id); err == nil {
			return nil, contactError(contacts.ErrConflict)
		} else if !errors.Is(err, contacts.ErrNotFound) {
			return nil, err
		}
		items = append(items, item{typ, id, d.Label})
	}
	pid, created := in.PersonID, false
	if pid == 0 {
		person, err := c.store.Contacts.CreatePerson(ctx, contacts.PersonInput{Name: in.Name, Notes: in.Notes, Group: in.Group})
		if err != nil {
			return nil, contactError(err)
		}
		pid, created = person.ID, true
	}
	// Write the details one by one, and remove the ones this call already wrote
	// if a later write fails (a limit or a lost database race), so a failed
	// call never keeps part of its work. A process crash between writes can
	// still leave part stored; the checks above make that the only way.
	added := []int64{}
	for _, it := range items {
		d, err := c.store.Contacts.AddDetail(ctx, pid, contacts.DetailInput{Type: it.typ, Identifier: it.id, Label: it.label,
			Source: contacts.SourceAgent, PluginID: inst.PluginID, InstanceID: inst.ID})
		if err != nil {
			for _, id := range added {
				_ = c.store.Contacts.DeleteDetail(ctx, id)
			}
			if created {
				_ = c.store.Contacts.DeletePerson(ctx, pid)
			}
			return nil, contactError(err)
		}
		added = append(added, d.ID)
	}
	return map[string]any{"person_id": pid, "detail_ids": added,
		"note": "Added details are pending: they cannot be messaged until the user approves them."}, nil
}

// proposeChange files an edit or a delete for the user to approve.
func (c *Client) proposeChange(ctx context.Context, inst plugins.Instance, op string, args []byte) (any, error) {
	var in struct {
		PersonID int64   `json:"person_id"`
		DetailID int64   `json:"detail_id"`
		Name     *string `json:"name"`
		Notes    *string `json:"notes"`
		Group    *string `json:"group"`
		Label    *string `json:"label"`
	}
	if err := decodeStrict(args, &in); err != nil {
		return nil, invalid("%v", err)
	}
	if in.PersonID <= 0 {
		return nil, invalid("person_id is required")
	}
	conv, _ := ctx.Value(conversationKey{}).(string)
	ch := contacts.ChangeInput{Action: contacts.ActionEdit, PersonID: in.PersonID, DetailID: in.DetailID,
		Edits: contacts.Edits{Name: in.Name, Notes: in.Notes, Group: in.Group, Label: in.Label}, PluginID: inst.PluginID, ConversationID: conv}
	if op == OpDeleteContact {
		ch.Action = contacts.ActionDelete
	}
	got, err := c.store.Contacts.Propose(ctx, ch)
	if err != nil {
		return nil, contactError(err)
	}
	return map[string]any{"change_id": got.ID, "status": "waiting for the user's approval", "summary": got.Summary}, nil
}
