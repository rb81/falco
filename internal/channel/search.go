// This file lets the agent search received mail. It is the adapter's door to
// the mail index (internal/mailindex): the index holds only accepted mail, and
// this file decides, on every search, whose mail the agent may see. An account
// is searched only if it could be read with the read-only get_message tool:
// enabled, approved at its current version, a channel that receives mail, and
// an access level that allows reading, with that tool approved. Every hit is
// checked again against the message log, so a message that was rejected or
// whose sender was blocked since indexing is never returned. Nothing here
// names a provider. Mail text is untrusted data and the page says so.
package channel

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"falco/internal/content"
	"falco/internal/embed"
	"falco/internal/mailindex"
	"falco/internal/plugins"
)

// MailSearcher is the content search the adapter relies on; the embedding
// service is one.
type MailSearcher interface {
	SearchMode(ctx context.Context, query string, scope content.Scope, kinds []string, offset, limit int, mode string) (embed.Page, error)
}

// searchableAccounts lists the accounts whose mail the agent may search, by
// instance id, with their display names.
func (c *Client) searchableAccounts(ctx context.Context) (map[string]string, error) {
	insts, err := c.plugins.ListInstances(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, inst := range insts {
		if !inst.Enabled || inst.ApprovedDigest != inst.PluginDigest {
			continue
		}
		_, p, err := c.instance(ctx, inst.ID)
		if err != nil || p.Meta.Inbound == nil {
			continue
		}
		if !c.mayReadMail(ctx, inst, p) {
			continue
		}
		out[inst.ID] = inst.Name
	}
	return out, nil
}

// mayReadMail applies the same gate as the get_message tool: the access level
// must offer it and its stored approval must be current.
func (c *Client) mayReadMail(ctx context.Context, inst plugins.Instance, p plugins.Plugin) bool {
	tools, err := Tools(inst.ID, inst.Name, inst.Access, p.Meta)
	if err != nil {
		return false
	}
	for _, t := range tools {
		if t.Name == OpGetMessage {
			return c.checkApproved(ctx, inst, p, t) == nil
		}
	}
	return false
}

// MailSearchAvailable reports whether any account's mail could be searched, so
// the agent only gets the tool when it can do something.
func (c *Client) MailSearchAvailable(ctx context.Context) bool {
	if c == nil || c.opts.Search == nil {
		return false
	}
	a, err := c.searchableAccounts(ctx)
	return err == nil && len(a) > 0
}

// SearchMail looks for text in received mail the agent may read.
func (c *Client) SearchMail(ctx context.Context, query string, offset, limit int, mode string) (mailindex.Page, error) {
	return c.searchMail(ctx, query, offset, limit, mode, false)
}

// SearchMailItems returns the best meaning hit per message to the chat agent.
func (c *Client) SearchMailItems(ctx context.Context, query string, offset, limit int, mode string) (mailindex.Page, error) {
	return c.searchMail(ctx, query, offset, limit, mode, true)
}

// searchMail checks account access and builds a chunk or message page.
func (c *Client) searchMail(ctx context.Context, query string, offset, limit int, mode string, items bool) (mailindex.Page, error) {
	page := mailindex.Page{Hits: []mailindex.Hit{}, Untrusted: true, Notice: mailindex.Notice, Mode: "keyword"}
	if c == nil || c.opts.Search == nil {
		return page, nil
	}
	accounts, err := c.searchableAccounts(ctx)
	if err != nil || len(accounts) == 0 {
		return page, err
	}
	var prefixes []string
	for id := range accounts {
		prefixes = append(prefixes, mailindex.RefPrefix(id))
	}
	// Mail belongs to no workspace, so it is searched as global content.
	scope := content.Scope{Everywhere: true, RefPrefixes: prefixes}
	var found embed.Page
	if items {
		found, err = embed.SearchItems(ctx, c.opts.Search, query, scope, []string{mailindex.Kind}, offset, limit, mode)
	} else {
		found, err = c.opts.Search.SearchMode(ctx, query, scope, []string{mailindex.Kind}, offset, limit, mode)
	}
	if err != nil {
		return mailindex.Page{}, err
	}
	page.More, page.Mode, page.Note = found.More, found.Mode, found.Note
	for _, h := range found.Hits {
		instance, id, ok := mailindex.ParseRef(h.Item.Ref)
		name, known := accounts[instance]
		if !ok || !known {
			continue
		}
		m, err := c.store.GetReceivedMessage(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return mailindex.Page{}, fmt.Errorf("check indexed mail: %w", err)
		}
		if m.InstanceID != instance {
			continue
		}
		hit := mailindex.Hit{MessageID: id, Account: name, InstanceID: instance, Subject: m.Subject, ReceivedAt: m.CreatedAt, Role: c.senderRole(ctx, m)}
		if len(m.Recipients) > 0 {
			r := m.Recipients[0]
			hit.From, hit.Name = r.Identifier, r.Name
		}
		text := h.Text
		if h.Passage != "" {
			text = h.Passage
		}
		if hit.ExcerptTruncated = len(text) > mailindex.MaxSnippetBytes; hit.ExcerptTruncated {
			end := mailindex.MaxSnippetBytes
			for end > 0 && !utf8.RuneStart(text[end]) {
				end--
			}
			text = text[:end]
		}
		hit.ExcerptTruncated = hit.ExcerptTruncated || h.PassageTruncated
		hit.Excerpt = strings.ToValidUTF8(text, "")
		page.Hits = append(page.Hits, hit)
	}
		if page.More {
			page.NextOffset = offset + len(found.Hits)
		}
		return page, nil
}

// ListMessages returns recent received messages across every account the agent
// may read, newest first. It applies the same account gate as mail search:
// only accounts whose get_message tool is approved at the current access level.
func (c *Client) ListMessages(ctx context.Context, limit int) (mailindex.MessageList, error) {
	out := mailindex.MessageList{Messages: []mailindex.MessageSummary{}, Untrusted: true, Notice: mailindex.Notice}
	if limit < 1 || limit > 50 {
		limit = 20
	}
	accounts, err := c.searchableAccounts(ctx)
	if err != nil || len(accounts) == 0 {
		return out, err
	}
	type ranked struct {
		summary mailindex.MessageSummary
		id      int64
	}
	var all []ranked
	for instanceID, name := range accounts {
		msgs, err := c.store.ListReceived(ctx, instanceID, limit)
		if err != nil {
			continue
		}
		for _, m := range msgs {
			s := mailindex.MessageSummary{ID: m.ID, Account: name, Subject: m.Subject, ReceivedAt: m.CreatedAt, Role: c.senderRole(ctx, m)}
			if len(m.Recipients) > 0 {
				s.From, s.Name = m.Recipients[0].Identifier, m.Recipients[0].Name
			}
			all = append(all, ranked{summary: s, id: m.ID})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].id > all[j].id })
	for i := 0; i < len(all) && i < limit; i++ {
		out.Messages = append(out.Messages, all[i].summary)
	}
	return out, nil
}

// GetMessage returns one received message by id, but only when its account is
// one the agent may read (the same gate as mail search). The message must also
// pass the received-mail visibility rule (not held, sender not blocked).
func (c *Client) GetMessage(ctx context.Context, id int64) (mailindex.MessageDetail, error) {
	out := mailindex.MessageDetail{Untrusted: true, Notice: mailindex.Notice}
	if id < 1 {
		return out, errors.New("id must be a message number")
	}
	accounts, err := c.searchableAccounts(ctx)
	if err != nil {
		return out, err
	}
	m, err := c.store.GetReceivedMessage(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return out, errors.New("there is no received message with that id")
	}
	if err != nil {
		return out, err
	}
	name, ok := accounts[m.InstanceID]
	if !ok {
		return out, errors.New("there is no received message with that id")
	}
	out.ID = m.ID
	out.Account = name
	out.Subject = m.Subject
	out.Body = m.Body
	out.ThreadID = m.ThreadID
	out.CanReply = m.ProviderRef != ""
	out.ReceivedAt = m.CreatedAt
	out.SenderChecks = orUnknown(m.Auth)
	out.Role = c.senderRole(ctx, m)
	out.RoleNote = roleNote(out.Role)
	if len(m.Recipients) > 0 {
		out.From, out.Name = m.Recipients[0].Identifier, m.Recipients[0].Name
	}
	return out, nil
}
