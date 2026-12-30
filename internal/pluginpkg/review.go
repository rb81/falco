// This file builds the review of a plugin package: the facts the user sees
// before installing (who made it, what it may reach, what it asks to keep) and
// the findings that warn or block. Blocking rules are strict on purpose; a
// plugin that needs to break one should not be installed through this page.
package pluginpkg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"falco/internal/cards"
	"falco/internal/pluginmeta"
)

// Row is one capability the plugin asks for, in plain words. Kind groups rows
// in the table; Risk is "low", "medium" or "high".
type Row struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
	Risk   string `json:"risk"`
}

// FileInfo names one file of the package and its size.
type FileInfo struct {
	Name string `json:"name"`
	Size int    `json:"size"`
}

// SettingInfo is one setting the plugin asks the user to fill in.
type SettingInfo struct {
	Label    string `json:"label"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}

// Review is everything the page shows before the user decides. It carries no
// source code and no secrets.
type Review struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Version     string        `json:"version"`
	Adapter     string        `json:"adapter"`
	Purpose     string        `json:"purpose"`
	Author      string        `json:"author"`
	AuthorURL   string        `json:"author_url,omitempty"`
	Repo        string        `json:"repo,omitempty"`
	Published   string        `json:"published"`
	Licence     string        `json:"licence,omitempty"`
	Digest      string        `json:"digest"`
	Files       []FileInfo    `json:"files"`
	Replaces    string        `json:"replaces,omitempty"`
	Permissions []Row         `json:"permissions"`
	Settings    []SettingInfo `json:"settings"`
	Findings    []Finding     `json:"findings"`
	Blocked     bool          `json:"blocked"`
}

// Existing describes what is already installed under a plugin id.
type Existing struct {
	Found    bool
	Version  string
	Official bool
	Digest   [sha256.Size]byte
	// Records is the record declaration of the installed version.
	Records pluginmeta.Records
}

// Env gives Inspect what it needs from the rest of the system.
type Env struct {
	// Load checks that code loads in the plugin runtime (see pluginrt.CheckSource).
	Load func(ctx context.Context, code string) error
	// LoadModule checks that a browser voice module loads the way the voice
	// frame loads it and registers the kind its metadata declares (see
	// pluginrt.CheckModule). Nil skips the module check.
	LoadModule func(ctx context.Context, code, kind string) error
	// Lookup reports what is installed under id.
	Lookup func(ctx context.Context, id string) (Existing, error)
	// Now is the current time; the zero value means time.Now.
	Now time.Time
}

// Inspect reviews a package. It returns an error only when the system could
// not be asked (for example the database failed); a bad package is a Review
// with Blocked set.
func Inspect(ctx context.Context, p *Package, env Env) (*Review, error) {
	m := p.Meta
	r := &Review{
		ID: m.ID, Name: m.Name, Version: m.Version, Adapter: m.Adapter, Purpose: m.Purpose,
		Author: m.Author, AuthorURL: m.AuthorURL, Repo: m.Repo, Published: m.Published, Licence: m.Licence,
		Digest: hex.EncodeToString(p.Digest[:]),
		Files:  []FileInfo{{PluginFile, len(p.Source)}},
	}
	if p.Module != nil {
		r.Files = append(r.Files, FileInfo{ModuleFile, len(p.Module)})
	}
	for _, id := range sortedNames(p.Modules) {
		r.Files = append(r.Files, FileInfo{EngineModuleFile(id), len(p.Modules[id])})
	}
	for _, name := range sortedNames(p.Cards) {
		r.Files = append(r.Files, FileInfo{name, len(p.Cards[name])})
	}
	now := env.Now
	if now.IsZero() {
		now = time.Now()
	}
	add := func(sev, format string, args ...any) {
		r.Findings = append(r.Findings, Finding{sev, fmt.Sprintf(format, args...)})
	}

	if strings.TrimSpace(m.Author) == "" {
		add(Block, "The metadata does not say who made this plugin (author).")
	}
	if m.Published == "" {
		add(Block, "The metadata has no publishing date (published).")
	} else if d, err := time.Parse("2006-01-02", m.Published); err == nil && d.After(now.Add(48*time.Hour)) {
		add(Warn, "The publishing date, %s, is in the future.", m.Published)
	}
	if m.Repo == "" {
		add(Info, "No code repository is given, so its code cannot be compared with a public copy.")
	}

	if env.Lookup != nil {
		ex, err := env.Lookup(ctx, m.ID)
		if err != nil {
			return nil, err
		}
		switch {
		case ex.Found && ex.Official:
			add(Block, "The id %q belongs to an official plugin. A plugin you add cannot replace it.", m.ID)
		case ex.Found && ex.Digest == p.Digest:
			add(Block, "This exact plugin is already installed.")
		case ex.Found && pluginmeta.CompareVersions(m.Version, ex.Version) < 0:
			add(Block, "Version %s is older than the installed version %s.", m.Version, ex.Version)
		case ex.Found && pluginmeta.CompareVersions(m.Version, ex.Version) == 0:
			add(Block, "Version %s is already installed with different code. Raise the version number.", m.Version)
		case ex.Found:
			r.Replaces = ex.Version
			recordUpgradeFindings(ex.Records, m.Records, add)
			add(Info, "This updates the installed version %s. Your accounts stay; any that need more permission wait for your approval.", ex.Version)
		}
	}

	if env.Load != nil {
		if err := env.Load(ctx, p.Source); err != nil {
			add(Block, "%s is not valid JavaScript that loads cleanly: %s", PluginFile, strings.TrimPrefix(err.Error(), "pluginrt: the plugin does not load: "))
		}
	}

	r.Permissions = append(r.Permissions, permissionRows(m, add)...)
	r.Permissions = append(r.Permissions, recordRows(m.Records)...)
	checkSettingDefaults(m, add)
	checkVoice(ctx, p, r, add, env)
	checkCards(p, r, add)
	r.Settings = settingInfos(m)

	hosts := declaredHosts(m)
	r.Findings = append(r.Findings, ScanSource(p.Source, "", hosts)...)
	if p.Module != nil {
		r.Findings = append(r.Findings, ScanSource(string(p.Module), ModuleFile, hosts)...)
	}
	for _, id := range sortedNames(p.Modules) {
		r.Findings = append(r.Findings, ScanSource(string(p.Modules[id]), EngineModuleFile(id), hosts)...)
	}
	sortFindings(r.Findings)
	for _, f := range r.Findings {
		if f.Severity == Block {
			r.Blocked = true
		}
	}
	return r, nil
}

// checkVoice applies the rules for voice plugins: a browser plugin must carry
// the module its metadata pins — module.js for a flat plugin, one
// module-<engine>.js per engine for a multi-engine one — and no other plugin
// may carry one.
func checkVoice(ctx context.Context, p *Package, r *Review, add func(string, string, ...any), env Env) {
	v := p.Meta.Voice
	browser := v != nil && v.Runtime == "browser"
	engines := v != nil && len(v.Engines) > 0
	// checkModule verifies one module file against the pin its metadata
	// declares and loads it the way the voice frame loads it.
	checkModule := func(name string, b []byte, pin pluginmeta.VoiceFile, kind string) {
		sum := sha256.Sum256(b)
		if int64(len(b)) != pin.Size || hex.EncodeToString(sum[:]) != pin.SHA256 {
			add(Block, "%s does not match the size and SHA-256 the metadata pins, so it is not the module the author described.", name)
		}
		if env.LoadModule != nil {
			if err := env.LoadModule(ctx, string(b), kind); err != nil {
				add(Warn, "%s does not load as a voice module: %s", name, strings.TrimPrefix(err.Error(), "pluginrt: the plugin does not load: "))
			}
		}
	}
	switch {
	case browser && engines && p.Module != nil:
		add(Block, "A multi-engine voice plugin carries one module-<engine>.js per engine, not a %s.", ModuleFile)
	case browser && engines:
		for _, e := range v.Engines {
			name := EngineModuleFile(e.ID)
			b, ok := p.Modules[e.ID]
			if !ok {
				add(Block, "The engine %q needs its %s, and the zip has none.", e.ID, name)
				continue
			}
			checkModule(name, b, e.Module, v.Kind)
		}
		for id := range p.Modules {
			if v.Engine(id) == nil {
				add(Block, "%s names an engine the metadata does not list.", EngineModuleFile(id))
			}
		}
	case browser && p.Module == nil && len(p.Modules) > 0:
		add(Block, "A single-engine voice plugin carries a %s, not per-engine modules.", ModuleFile)
	case browser && p.Module == nil:
		add(Block, "A browser voice plugin needs a %s, and the zip has none.", ModuleFile)
	case !browser && (p.Module != nil || len(p.Modules) > 0):
		add(Block, "Only a browser voice plugin may carry a browser module.")
	case browser:
		checkModule(ModuleFile, p.Module, v.Module, v.Kind)
	}
	if browser {
		r.Permissions = append(r.Permissions, Row{"browser", "Runs a module in your browser, in a sandboxed frame that cannot reach the page, your data or the network.", "low"})
	}
	if v == nil {
		return
	}
	sources := v.Sources
	for _, e := range v.Engines {
		sources = append(sources, e.Sources...)
	}
	for _, s := range sources {
		if u, err := url.Parse(s.BaseURL); err == nil {
			detail := "Downloads model files from " + u.Host
			if len(s.RedirectHosts) > 0 {
				detail += " (redirects to " + strings.Join(s.RedirectHosts, ", ") + ")"
			}
			detail += ". You approve each download first, and every file is checked against a pinned hash."
			r.Permissions = append(r.Permissions, Row{"download", detail, "medium"})
		}
	}
	if v.Runtime == "remote" {
		add(Info, "Sends spoken text to an online service. It declares: sends — %s; does not send — %s", v.Disclosure.Sends, v.Disclosure.NotSent)
	}
}

// permissionRows lists, in plain words, everything the metadata asks for.
// Hosts the plugin may reach are checked against rules that block addresses
// inside the user's network.
func permissionRows(m *pluginmeta.Metadata, add func(string, string, ...any)) []Row {
	var rows []Row
	if m.Attachments {
		rows = append(rows, Row{"attachments", "Can send referenced Library files, original chat attachments and generated artifacts to approved contacts without another confirmation. Other recipients require your approval.", "high"})
	}
	label := settingLabels(m)
	for _, d := range m.Permissions.Destinations {
		if d.FromSetting != nil {
			rows = append(rows, Row{"network", "Connects to the address you enter for “" + label[*d.FromSetting] + "”.", "medium"})
			continue
		}
		u, err := url.Parse(*d.URL)
		if err != nil {
			continue
		}
		if reason := unsafeHost(u); reason != "" {
			add(Block, "Declares a connection to %s, %s.", u.Host, reason)
		}
		rows = append(rows, Row{"network", "Connects to " + u.Host + ".", "low"})
	}
	for _, b := range m.Permissions.SecretBindings {
		to := "the address you enter for “" + label[destSetting(b.Destination)] + "”"
		if b.Destination.URL != nil {
			if u, err := url.Parse(*b.Destination.URL); err == nil {
				to = u.Host
			}
		}
		risk := "low"
		if b.Destination.URL == nil {
			risk = "medium"
		}
		rows = append(rows, Row{"secret", "Your “" + label[b.Setting] + "” is sent only to " + to + ", in the " + b.Header + " header. The plugin never sees it.", risk})
	}
	for _, name := range m.Permissions.RawSecrets {
		rows = append(rows, Row{"raw_secret", "Can read your “" + label[name] + "” itself, and send it anywhere it may connect.", "high"})
	}
	for _, s := range m.Permissions.Sockets {
		rows = append(rows, Row{"socket", "Opens an encrypted text connection (" + s.Name + ") to the host and port you enter in its settings.", "medium"})
	}
	for _, name := range m.Permissions.SocketSecrets {
		rows = append(rows, Row{"secret", "Your “" + label[name] + "” is written into those connections by Falco. The plugin never sees it.", "low"})
	}
	if m.OAuth != nil {
		authHost := "the provider"
		if u, err := url.Parse(m.OAuth.AuthorizationURL); err == nil && u.Host != "" {
			authHost = u.Host
		}
		pkce := "without"
		if m.OAuth.PKCE {
			pkce = "with"
		}
		rows = append(rows, Row{"oauth", "Signs you in to " + authHost + " through your browser " + pkce + " extra proof; the login code comes back to this Falco server, never to an address the plugin chooses.", "medium"})
	}
	for _, hb := range m.Permissions.HeaderBindings {
		to := "the address you enter for “" + label[destSetting(hb.Destination)] + "”"
		if hb.Destination.URL != nil {
			if u, err := url.Parse(*hb.Destination.URL); err == nil {
				to = u.Host
			}
		}
		rows = append(rows, Row{"secret", "Can send your secrets in extra headers you paste into “" + label[hb.FromSetting] + "”, towards " + to + ". The plugin never sees them.", "medium"})
	}
	var helpers []string
	for _, h := range m.Permissions.Helpers {
		if h != "http" && h != "tcp" {
			helpers = append(helpers, h)
		}
	}
	if len(helpers) > 0 {
		rows = append(rows, Row{"helper", "Can use: " + strings.Join(helpers, ", ") + ".", "low"})
	}
	return rows
}

// Permissions lists, in plain words, what an installed plugin may use. It is
// the same table the upload review shows, without the findings, for the
// plugin's page in Settings.
func Permissions(m *pluginmeta.Metadata) []Row {
	rows := permissionRows(m, func(string, string, ...any) {})
	return append(rows, recordRows(m.Records)...)
}

// destSetting returns the setting a destination reads its address from.
func destSetting(d pluginmeta.Destination) string {
	if d.FromSetting != nil {
		return *d.FromSetting
	}
	return ""
}

// settingLabels maps setting names to the labels the user sees.
func settingLabels(m *pluginmeta.Metadata) map[string]string {
	out := map[string]string{}
	for _, s := range m.Settings {
		out[s.Name] = s.Label
	}
	return out
}

// settingInfos lists the settings the plugin asks for.
func settingInfos(m *pluginmeta.Metadata) []SettingInfo {
	out := make([]SettingInfo, 0, len(m.Settings))
	for _, s := range m.Settings {
		out = append(out, SettingInfo{Label: s.Label, Type: s.Type, Required: s.Required})
	}
	return out
}

// unsafeHost explains why a fixed destination must not be allowed, or returns
// "". Fixed destinations must use https and a public DNS name: a plugin that
// ships with an address inside the user's network, a raw IP address or a name
// that only means something locally is not a service provider.
func unsafeHost(u *url.URL) string {
	if u.Scheme != "https" {
		return "which is not encrypted (https is required)"
	}
	host := strings.ToLower(u.Hostname())
	// A trailing dot is the DNS root: "name.example." is the same host as
	// "name.example", so strip it before the name checks or a blocked suffix
	// hides behind it.
	host = strings.TrimSuffix(host, ".")
	if net.ParseIP(host) != nil || looksLikeIPAddress(host) {
		return "a raw IP address; use a named service"
	}
	if !strings.Contains(host, ".") {
		return "a name that only exists on a local network"
	}
	for _, suffix := range []string{".localhost", ".local", ".internal", ".lan", ".home", ".corp", ".intranet", ".localdomain"} {
		if strings.HasSuffix(host, suffix) {
			return "a name that only exists on a local network"
		}
	}
	return ""
}

// looksLikeIPAddress reports whether host is written as an address rather
// than a name: every dot-separated label is a decimal number or a 0x hex
// number. net.ParseIP rejects the shorthand forms (127.1, 0x7f.1,
// 0177.0.0.1), but resolvers may still read them as addresses, so they must
// not pass as named services.
func looksLikeIPAddress(host string) bool {
	for _, label := range strings.Split(host, ".") {
		if label == "" {
			return false
		}
		digits := label
		if strings.HasPrefix(digits, "0x") || strings.HasPrefix(digits, "0X") {
			digits = digits[2:]
			if digits == "" {
				return false
			}
			if _, err := strconv.ParseUint(digits, 16, 32); err != nil {
				return false
			}
			continue
		}
		if _, err := strconv.ParseUint(digits, 10, 32); err != nil {
			return false
		}
	}
	return true
}

// checkSettingDefaults warns when a url setting's default or a preset value
// points at a host the fixed-destination screen would refuse. Unlike a fixed
// destination this is not blocked — the user edits the value before use and
// the egress layer vetoes private addresses at dial time — but the review
// should say where a prefilled address leads.
func checkSettingDefaults(m *pluginmeta.Metadata, add func(sev, format string, args ...any)) {
	unsafe := func(raw string) (string, string) {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return "", ""
		}
		return u.Host, unsafeHost(u)
	}
	for _, s := range m.Settings {
		if s.Type != "url" || s.Default.Kind == 0 {
			continue
		}
		var v string
		if s.Default.Decode(&v) != nil {
			continue
		}
		if host, reason := unsafe(v); reason != "" {
			add(Warn, "The default for “%s” is %s, %s.", s.Label, host, reason)
		}
	}
	for _, pr := range m.Presets {
		for name, v := range pr.Settings {
			if host, reason := unsafe(v); reason != "" {
				add(Warn, "The preset “%s” fills “%s” with %s, %s.", pr.Label, name, host, reason)
			}
		}
	}
}

// declaredHosts returns a matcher for the hosts the metadata names itself:
// fixed destinations, download sources and their redirect hosts, the code
// repository, and any address given as a setting default or preset.
func declaredHosts(m *pluginmeta.Metadata) func(string) bool {
	exact := map[string]bool{}
	var suffixes []string
	addURL := func(raw string) {
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			exact[strings.ToLower(u.Hostname())] = true
		}
	}
	for _, d := range m.Permissions.Destinations {
		if d.URL != nil {
			addURL(*d.URL)
		}
	}
	addURL(m.Repo)
	addURL(m.AuthorURL)
	for _, s := range m.Settings {
		if s.Default.Kind != 0 && s.Type == "url" {
			var v string
			if s.Default.Decode(&v) == nil {
				addURL(v)
			}
		}
	}
	for _, pr := range m.Presets {
		for _, v := range pr.Settings {
			addURL(v)
		}
	}
	if m.Voice != nil {
		sources := m.Voice.Sources
		for _, e := range m.Voice.Engines {
			sources = append(sources, e.Sources...)
		}
		for _, s := range sources {
			addURL(s.BaseURL)
			for _, h := range s.RedirectHosts {
				if rest, ok := strings.CutPrefix(strings.ToLower(h), "*."); ok {
					suffixes = append(suffixes, "."+rest)
				} else {
					exact[strings.ToLower(h)] = true
				}
			}
		}
	}
	return func(host string) bool {
		if exact[host] {
			return true
		}
		for _, s := range suffixes {
			if strings.HasSuffix(host, s) {
				return true
			}
		}
		return false
	}
}

// ErrBlocked is returned when a package with blocking findings is installed.
var ErrBlocked = errors.New("plugin package: blocked by the review")

// recordRows describes, in plain words, the records a plugin keeps: for each
// collection, which fields the agent can search and which stay private. A
// collection with searchable fields is a medium risk because the agent reads
// that text; a private-only one is low.
func recordRows(records pluginmeta.Records) []Row {
	var rows []Row
	for _, name := range records.Collections() {
		var content, data []string
		for fname, f := range records[name].Fields {
			if f.Class == pluginmeta.ClassContentField {
				content = append(content, fname)
			} else {
				data = append(data, fname)
			}
		}
		sort.Strings(content)
		sort.Strings(data)
		detail, risk := "Keeps “"+name+"” records on this device.", "low"
		if len(content) > 0 {
			detail += " The agent can search these fields: " + strings.Join(content, ", ") + "."
			risk = "medium"
		}
		if len(data) > 0 {
			detail += " Kept private (never searched, embedded or shown to the agent): " + strings.Join(data, ", ") + "."
		}
		rows = append(rows, Row{"records", detail, risk})
	}
	return rows
}

// recordUpgradeFindings tells the user how an update changes what the agent
// can search. Newly searchable fields need approval before they are indexed, so
// accounts that already exist wait for it, as they do for new permissions.
func recordUpgradeFindings(old, next pluginmeta.Records, add func(string, string, ...any)) {
	added, removed := pluginmeta.RecordChanges(old, next)
	if len(added) > 0 {
		add(Warn, "This update makes more of your plugin data searchable by the agent: %s. Existing accounts wait for your approval before those fields are indexed.", pluginmeta.JoinFields(added))
	}
	if len(removed) > 0 {
		add(Info, "These fields stop being searchable and their search entries are deleted: %s.", pluginmeta.JoinFields(removed))
	}
}

// sortedNames returns the keys of a file map in order.
func sortedNames(m map[string][]byte) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// checkCards requires every declared card template to be present and to pass
// the card rules, and tells the installer that the plugin shows cards.
func checkCards(p *Package, r *Review, add func(string, string, ...any)) {
	if len(p.Meta.Cards) == 0 {
		return
	}
	for _, c := range p.Meta.Cards {
		src, ok := p.Cards[c.File]
		if !ok {
			add(Block, "The metadata declares the card %q but the zip has no %s.", c.Name, c.File)
			continue
		}
		info, err := cards.Lint(string(src))
		if err != nil {
			add(Block, "Card %q (%s) is not allowed: %s", c.Name, c.File, strings.TrimPrefix(err.Error(), "cards: invalid: "))
			continue
		}
		for _, f := range info.Findings {
			add(Warn, "Card %q (%s) %s.", c.Name, c.File, f.Message)
		}
	}
	r.Permissions = append(r.Permissions, Row{"cards", "Shows cards in your chat. Each is a small widget drawn in a sandboxed frame that cannot run scripts, load anything from the network or reach the page. Links open in a new tab.", "low"})
}
