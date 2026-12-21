// This file serves GET /api/adapters: the list of settings pages the sidebar
// shows, one for each adapter that has at least one installed plugin, and the
// notices each adapter adds to its page. The rules for this relationship are in
// docs/adapters.md. Nothing here names a plugin: pages come from adapters, and
// the plugins behind them are found by the adapter in their metadata.
package web

import (
	"context"
	"errors"
	"net/http"

	"falco/internal/appconfig"
	"falco/internal/calendar"
	"falco/internal/channel"
	"falco/internal/contacts"
	"falco/internal/files"
	"falco/internal/mcpclient"
	"falco/internal/voice"
)

// Page layouts. A layout is how an adapter's page is drawn; the browser has
// one drawing routine for each. A new adapter that fits "accounts" needs no
// new browser code: its form is built from the plugin's declared settings.
const (
	layoutAccounts  = "accounts"
	layoutProviders = "providers"
	layoutTools     = "tools"
	layoutVoice     = "voice"
	layoutStorage   = "storage"
)

// adapterPage is the adapter's own description of its settings page: what it
// is called, which icon and sentence head it, and how it is drawn. The text
// belongs to the adapter, never to a plugin, so a plugin cannot change what
// the page says about itself.
type adapterPage struct {
	Adapter string `json:"adapter"`
	// ID is the page's address: #/settings/<id>. It stays stable so links work.
	ID     string `json:"id"`
	Title  string `json:"title"`
	Icon   string `json:"icon"`
	Lede   string `json:"lede"`
	Layout string `json:"layout"`
	// Raw is the API path whose JSON the page's Technical tab shows.
	Raw string `json:"raw"`
	// The rest only matters to the "accounts" layout, whose list is read from
	// the page's own API path, /api/ followed by the ID, under the key ID.
	Noun       string `json:"noun,omitempty"`        // one account, for example "calendar"
	Heading    string `json:"heading,omitempty"`     // title of the account list
	Hint       string `json:"hint,omitempty"`        // line under that title
	Empty      string `json:"empty,omitempty"`       // what to say when there are no accounts
	RemoveNote string `json:"remove_note,omitempty"` // what removing an account leaves alone
	// Grouped gives each plugin its own section, so each service is set up on its own.
	Grouped bool `json:"grouped,omitempty"`
	// CheckByMessage means an account is checked by sending a test message.
	CheckByMessage bool `json:"check_by_message,omitempty"`
	// CheckUnavailable hides test controls for an account adapter that has no
	// connection-check implementation yet.
	CheckUnavailable bool `json:"check_unavailable,omitempty"`
}

// adapterPages lists every adapter's page in sidebar order.
var adapterPages = []adapterPage{
	{Adapter: "inference", ID: "providers", Title: "Providers", Icon: "chip", Layout: layoutProviders, Raw: "/api/models",
		Lede: "Providers are the services or programs that run models, including ones on your own computer. Connect one, then choose the models your agent uses under Models."},
	{Adapter: mcpclient.Adapter, ID: "tools", Title: "Tools", Icon: "tool", Layout: layoutTools, Raw: "/api/mcp",
		Lede: "Tools let the agent act: search the web, read files or call other services. They come from tool servers (MCP). The agent can only use a tool you have allowed."},
	{Adapter: channel.Adapter, ID: "channels", Title: "Channels", Icon: "mail", Layout: layoutAccounts, Raw: "/api/channels",
		Noun: "channel", Grouped: true, CheckByMessage: true, RemoveNote: "Your contacts and the message log stay.",
		Lede: "Connect the accounts the agent uses to send and receive messages. Each service has its own section. Some services need two accounts, one to send and one to receive."},
	{Adapter: calendar.Adapter, ID: "calendars", Title: "Calendars", Icon: "calendar", Layout: layoutAccounts, Raw: "/api/calendars",
		Noun: "calendar", Heading: "Calendar accounts", Hint: "Each account has its own access level.", RemoveNote: "Your calendar itself is not touched.",
		Empty: "Add an account to let the agent read, and optionally change, your events.",
		Lede:  "Connect a calendar account so the agent can look up your schedule. You choose per account whether it may only read, also add and change events, or also delete them."},
	{Adapter: files.Adapter, ID: "file-accounts", Title: "File accounts", Icon: "fileAccounts", Layout: layoutStorage, Raw: "/api/file-accounts",
		Noun: "file account", Heading: "File accounts", Hint: "Connect a file service, then choose what the agent may do with it.", RemoveNote: "Your files are not touched.",
		Empty: "Add an account so the agent can read and manage files stored on another service.",
		Lede:  "Connect file services such as WebDAV or SFTP. Pick the service, enter its settings, test the connection and save. The access level you choose limits what the agent may do."},
	{Adapter: voice.Adapter, ID: "voice", Title: "Voice", Icon: "wave", Layout: layoutVoice, Raw: "/api/voice",
		Lede: "Talk to your agent and hear it answer. Speech recognition and voices are small models that run on this device after a one-time download. Your audio never leaves your browser."},
}

// notice is something an adapter tells the user on its page. The text is
// written by the adapter, from live state; a plugin cannot add or change one.
// A notice with a Plugin shows inside that plugin's section, and without one at
// the top of the page. It goes away as soon as its condition is fixed.
type notice struct {
	ID    string `json:"id"`
	Level string `json:"level"` // "info" or "warn"
	Title string `json:"title"`
	Text  string `json:"text"`
	// Plugin is the id of the plugin the notice is about, or empty for the page.
	Plugin string      `json:"plugin,omitempty"`
	Link   *noticeLink `json:"link,omitempty"`
}

// noticeLink points the user at where the problem is fixed: an address inside
// the app, never an outside one.
type noticeLink struct {
	Label string `json:"label"`
	Href  string `json:"href"`
}

// pageView is one entry of the reply: the page, how many plugins stand behind
// it and the adapter's current notices.
type pageView struct {
	adapterPage
	Plugins int      `json:"plugins"`
	Notices []notice `json:"notices"`
}

// adapterRoutes registers the adapter page endpoint.
func (s *Server) adapterRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/adapters", s.getAdapters)
}

// getAdapters lists the settings pages that exist right now. A page exists
// only while a plugin of its adapter is installed, so removing the last one
// removes the page with it. The two required plugins (tool servers and model
// providers) are installed on every start, so those pages are always there.
func (s *Server) getAdapters(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out := []pageView{}
	for _, pg := range adapterPages {
		if pg.Adapter == voice.Adapter && s.d.Voice == nil {
			continue
		}
		list, err := s.d.Plugins.ListPlugins(ctx, pg.Adapter)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, "could not load settings pages")
			return
		}
		if len(list) == 0 {
			continue
		}
		if pg.Adapter == files.Adapter && s.d.FileAccountStatus == nil {
			pg.CheckUnavailable = true
		}
		notes, err := s.adapterNotices(ctx, pg.Adapter)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, "could not load settings pages")
			return
		}
		out = append(out, pageView{adapterPage: pg, Plugins: len(list), Notices: notes})
	}
	s.json(w, http.StatusOK, map[string]any{"adapters": out})
}

// adapterNotices computes an adapter's notices from live state. Only adapters
// with something to say have a case; the rest return an empty list.
func (s *Server) adapterNotices(ctx context.Context, adapter string) ([]notice, error) {
	switch adapter {
	case channel.Adapter:
		return s.channelNotices(ctx)
	case "inference":
		return s.inferenceNotices(ctx)
	case files.Adapter:
		if s.d.FileAccountStatus == nil {
			return []notice{{ID: "files-unavailable", Level: "info", Title: "File account status is unavailable",
				Text: "Connection checks and the current worker tool list are unavailable."}}, nil
		}
	}
	return []notice{}, nil
}

// channelNotices asks for a guardian model while an account can receive
// messages without one, and reminds the user to mark which contact is them.
// The guardian notice sits in the section of the plugin that receives.
func (s *Server) channelNotices(ctx context.Context) ([]notice, error) {
	out := []notice{}
	if s.d.Channel != nil {
		if _, err := s.d.Channel.Records().Contacts.Me(ctx); err != nil {
			if !isNotFound(err) {
				return nil, err
			}
			out = append(out, notice{ID: "who-is-me", Level: "info", Title: "Tell Falco who you are",
				Text: "Mark which contact is you, so the agent knows your name and can tell your own addresses from other people's. Edit yourself in Contacts (add yourself first if needed) and choose “This is me”.",
				Link: &noticeLink{Label: "Open Contacts", Href: "#/contacts"}})
		}
	}
	if _, err := s.d.Config.GetRole(ctx, appconfig.RoleGuardian); err == nil {
		return out, nil
	} else if !isNotFound(err) {
		return nil, err
	}
	all, err := s.instancesOfAdapter(ctx, channel.Adapter)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, in := range all {
		if !in.Enabled || seen[in.PluginID] {
			continue
		}
		p, err := s.d.Plugins.GetPlugin(ctx, in.PluginID, in.PluginVersion)
		if err != nil || p.Meta.Inbound == nil || !p.Meta.Inbound.ReceiveOnly {
			continue
		}
		seen[in.PluginID] = true
		out = append(out, notice{ID: "guardian-" + in.PluginID, Level: "warn", Plugin: in.PluginID, Title: "Choose a guardian model",
			Text: "It checks incoming messages before the agent sees them. Until one is set, every incoming message is held for you.",
			Link: &noticeLink{Label: "Choose a model", Href: "#/settings/models"}})
	}
	return out, nil
}

// inferenceNotices asks for a chat model while a provider exists but no model
// has been chosen to talk with the user.
func (s *Server) inferenceNotices(ctx context.Context) ([]notice, error) {
	if _, err := s.d.Config.GetRole(ctx, appconfig.RoleOrchestrator); err == nil {
		return []notice{}, nil
	} else if !isNotFound(err) {
		return nil, err
	}
	list, err := s.instancesOfAdapter(ctx, "inference")
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return []notice{}, nil
	}
	return []notice{{ID: "chat-model", Level: "warn", Title: "Choose a chat model",
		Text: "A provider is connected, but no model is chosen to talk with you yet.",
		Link: &noticeLink{Label: "Choose a model", Href: "#/settings/models"}}}, nil
}

// isNotFound reports whether err means "nothing stored yet" from either store.
func isNotFound(err error) bool {
	return errors.Is(err, appconfig.ErrNotFound) || errors.Is(err, contacts.ErrNotFound)
}
