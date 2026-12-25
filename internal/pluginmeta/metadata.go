// Package pluginmeta parses and validates plugin metadata without running JavaScript.
package pluginmeta

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	// MaxPluginBytes bounds the complete input, including JavaScript.
	MaxPluginBytes = 1 << 20
	// MaxFrontmatterBytes bounds the YAML inside the leading comment.
	MaxFrontmatterBytes = 64 << 10
)

// Metadata describes a plugin and its declared settings and permissions.
type Metadata struct {
	ID      string `yaml:"id"`
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
	Adapter string `yaml:"adapter"`
	Purpose string `yaml:"purpose"`
	// Backend selects a registered host-side implementation for the files adapter.
	Backend string `yaml:"backend"`
	// Author, AuthorURL, Repo, Published and Licence say who made the plugin
	// and where its code can be read. They are optional here; a plugin added
	// by the user must state author and published (see the pluginpkg package).
	Author       string      `yaml:"author"`
	AuthorURL    string      `yaml:"author_url"`
	Repo         string      `yaml:"repo"`
	Published    string      `yaml:"published"`
	Licence      string      `yaml:"licence"`
	Permissions  Permissions `yaml:"permissions"`
	Settings     []Setting   `yaml:"settings"`
	Skill        string      `yaml:"skill"`
	Capabilities []string    `yaml:"capabilities"`
	Supports     []string    `yaml:"supports"`
	Options      []Setting   `yaml:"options"`
	Presets      []Preset    `yaml:"presets"`
	// ReferenceModels (inference only) says the plugin can fetch a public list
	// of well-known models through its reference_models operation. The core
	// uses that list only to fill facts a provider leaves out.
	ReferenceModels bool `yaml:"reference_models"`
	// Identifiers and Actions are only defined for the channel adapter.
	Identifiers []string `yaml:"identifiers"`
	Actions     []Action `yaml:"actions"`
	// Inbound declares that a channel can receive messages; see channel.go.
	Inbound *Inbound `yaml:"inbound"`
	// Replies (channel only) says the send operation accepts a reply_ref, so a
	// message can be sent as an answer in an existing conversation.
	Replies bool `yaml:"replies"`
	// Attachments says send accepts adapter-approved file references.
	Attachments bool `yaml:"attachments"`
	// CalendarMail (channel only) says the plugin can send a calendar
	// invitation: a message that carries a text/calendar part. It needs
	// SenderSetting, so the calendar can use the account's own address as the
	// organiser.
	CalendarMail bool `yaml:"calendar_mail"`
	// SenderSetting (channel only) names the declared string setting that holds
	// the address the account sends from.
	SenderSetting string `yaml:"sender_setting"`
	// PairGroup names a group of channel plugins that belong together (for
	// example the sending and the receiving half of email); see channel.go.
	PairGroup string `yaml:"pair_group"`
	// Voice is the declaration of a voice plugin; see voice.go.
	Voice *Voice `yaml:"voice"`
	// Records declares the collections the plugin keeps in the record store; see records.go.
	Records Records `yaml:"records"`
	// Cards declares the card templates the plugin returns to the chat; see cards.go.
	Cards []CardTemplate `yaml:"cards"`
	// Upgrades says how saved settings move from older versions; see upgrade.go.
	Upgrades []Upgrade `yaml:"upgrades"`
	// OAuth declares an authorization-code flow the core broker runs for this
	// plugin's instances; see oauth.go in the plugins package. The core owns
	// the token lifecycle and injects Bearer headers through the plugin's
	// ordinary secret bindings, so plugin code never sees a credential.
	OAuth *OAuth `yaml:"oauth"`
	// Instances is nil for account plugins (the default: one configured
	// instance per account, like mail or calendar accounts). False marks a
	// feature plugin: it is installed once, the core keeps one hidden
	// instance for it, and no account list is offered. See Feature.
	Instances *bool `yaml:"instances"`
}

// Feature reports whether the plugin is a feature extension rather than an
// account plugin: installed once, no user-configured instances.
func (m *Metadata) Feature() bool { return m.Instances != nil && !*m.Instances }

// OAuth declares an OAuth 2.0 authorization-code flow for a plugin. URLs may
// contain {setting} placeholders that resolve from the instance's declared
// non-secret settings, so one plugin can serve several regions or hosts. The
// refresh token is stored encrypted by the core under RefreshTokenSetting; a
// secret binding on that setting receives the current access token at call
// time, which is how plugin requests carry the Bearer header. The plugin never
// declares where the login code returns: the broker sends the browser back to
// the Falco server itself (plugins.OAuthCallbackPath), so the code cannot be
// routed to a host the plugin chose.
type OAuth struct {
	AuthorizationURL string `yaml:"authorization_url"`
	TokenURL         string `yaml:"token_url"`
	Scope            string `yaml:"scope"`
	// PKCE adds a code challenge to the consent URL and the verifier to the
	// exchange, for providers that require public clients.
	PKCE bool `yaml:"pkce"`
	// ExtraAuthParams are added to the consent URL query as given.
	ExtraAuthParams map[string]string `yaml:"extra_auth_params"`
	// ClientIDSetting names the declared string setting holding the OAuth
	// client id. ClientSecretSetting optionally names the declared secret
	// setting holding the client secret (confidential clients only).
	ClientIDSetting     string `yaml:"client_id_setting"`
	ClientSecretSetting string `yaml:"client_secret_setting"`
	// RefreshTokenSetting names the declared secret setting the core stores
	// the refresh token under. It must stay out of raw_secrets.
	RefreshTokenSetting string `yaml:"refresh_token_setting"`
}

// Preset is a ready-made starting point for a new instance, such as a known
// service address. The plugin owns it, so the core and the web page never name
// a provider. Presets only fill non-secret text settings (string, url, enum); the user can still edit them.
type Preset struct {
	ID       string            `yaml:"id"`
	Label    string            `yaml:"label"`
	Detail   string            `yaml:"detail"`
	Name     string            `yaml:"name"`
	Settings map[string]string `yaml:"settings"`
}

// Permissions lists capabilities requested by the plugin, not grants.
type Permissions struct {
	Helpers        []string        `yaml:"helpers"`
	Destinations   []Destination   `yaml:"destinations"`
	RawSecrets     []string        `yaml:"raw_secrets"`
	SecretBindings []SecretBinding `yaml:"secret_bindings"`
	// HeaderBindings let one instance carry extra secret-carrying headers the
	// plugin could not name in advance (a user-pasted server configuration).
	HeaderBindings []HeaderBinding `yaml:"header_bindings"`
	// Sockets and SocketSecrets grant the tcp helper; see channel.go.
	Sockets       []Socket `yaml:"sockets"`
	SocketSecrets []string `yaml:"socket_secrets"`
}

// Destination selects either a fixed URL or a URL supplied by a setting.
type Destination struct {
	URL         *string `yaml:"url"`
	FromSetting *string `yaml:"from_setting"`
}

// SecretBinding limits a secret's intended injection to one destination and header.
type SecretBinding struct {
	Setting     string      `yaml:"setting"`
	Destination Destination `yaml:"destination"`
	Header      string      `yaml:"header"`
}

// HeaderBinding resolves extra secret-carrying headers from an instance
// setting at call time, for configurations the plugin could not name in
// advance. FromSetting names a declared string setting holding a JSON list of
// header entries (see plugins.HeaderEntry); each entry that names a secret
// becomes a SecretBinding to the destination, so the runtime injects the
// secret only into that header and only towards that destination. Entries
// with a plain value need no binding: plain headers to an approved
// destination are already allowed.
type HeaderBinding struct {
	FromSetting string      `yaml:"from_setting"`
	Destination Destination `yaml:"destination"`
}

// Setting describes a typed value and its optional validation rules.
type Setting struct {
	Name      string    `yaml:"name"`
	Label     string    `yaml:"label"`
	Help      string    `yaml:"help"`
	Type      string    `yaml:"type"`
	Required  bool      `yaml:"required"`
	MinLength *int      `yaml:"min_length"`
	MaxLength *int      `yaml:"max_length"`
	Pattern   string    `yaml:"pattern"`
	Min       *float64  `yaml:"min"`
	Max       *float64  `yaml:"max"`
	Options   []string  `yaml:"options"`
	Default   yaml.Node `yaml:"default"`
	// Shared marks a setting (such as a login) that the UI may copy to a
	// paired plugin's new account. It needs pair_group.
	Shared bool `yaml:"shared"`
}

// Parse reads one bounded plugin file and validates its leading YAML comment.
// The JavaScript after that comment is never interpreted or executed.
func Parse(r io.Reader) (*Metadata, error) {
	if r == nil {
		return nil, errors.New("plugin: nil reader")
	}
	data, err := io.ReadAll(io.LimitReader(r, MaxPluginBytes+1))
	if err != nil {
		return nil, fmt.Errorf("plugin: read: %w", err)
	}
	if len(data) > MaxPluginBytes {
		return nil, errors.New("plugin: file exceeds size limit")
	}
	if !utf8.Valid(data) {
		return nil, errors.New("plugin: file is not UTF-8")
	}
	// Requiring the delimiter immediately after the opening comment avoids
	// accidentally treating a later JavaScript comment as metadata.
	if !bytes.HasPrefix(data, []byte("/*\n---\n")) && !bytes.HasPrefix(data, []byte("/*\r\n---\r\n")) {
		return nil, errors.New("plugin: expected leading frontmatter comment")
	}
	end := bytes.Index(data, []byte("*/"))
	if end < 0 {
		return nil, errors.New("plugin: unterminated frontmatter comment")
	}
	rawComment := string(data[2:end])
	comment := strings.ReplaceAll(rawComment, "\r\n", "\n")
	lines := strings.Split(comment, "\n")
	if len(lines) < 4 || lines[0] != "" || lines[1] != "---" || lines[len(lines)-1] != "" || lines[len(lines)-2] != "---" {
		return nil, errors.New("plugin: expected closing frontmatter delimiter on its own line")
	}
	yamlText := strings.Join(lines[2:len(lines)-2], "\n")
	rawLines := strings.Split(rawComment, "\n")
	rawYAML := strings.Join(rawLines[2:len(rawLines)-2], "\n")
	if len(rawYAML) > MaxFrontmatterBytes {
		return nil, errors.New("plugin: frontmatter exceeds size limit")
	}
	var root yaml.Node
	decoder := yaml.NewDecoder(strings.NewReader(yamlText))
	if err := decoder.Decode(&root); err != nil {
		return nil, fmt.Errorf("plugin: invalid YAML: %w", err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("plugin: multiple YAML documents")
		}
		return nil, fmt.Errorf("plugin: invalid YAML: %w", err)
	}
	if len(root.Content) != 1 {
		return nil, errors.New("plugin: frontmatter must be a mapping")
	}
	count := 0
	if err := checkNode(root.Content[0], reflect.TypeOf(Metadata{}), 0, &count); err != nil {
		return nil, fmt.Errorf("plugin: %w", err)
	}
	var meta Metadata
	strict := yaml.NewDecoder(strings.NewReader(yamlText))
	strict.KnownFields(true)
	if err := strict.Decode(&meta); err != nil {
		return nil, fmt.Errorf("plugin: invalid fields: %w", err)
	}
	if err := meta.validate(root.Content[0]); err != nil {
		return nil, fmt.Errorf("plugin: %w", err)
	}
	return &meta, nil
}

// checkNode rejects ambiguous YAML and checks types before YAML can coerce them.
func checkNode(n *yaml.Node, typ reflect.Type, depth int, count *int) error {
	*count++
	if depth > 32 || *count > 4096 {
		return errors.New("YAML complexity limit exceeded")
	}
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return fmt.Errorf("line %d: YAML anchors and aliases are not allowed", n.Line)
	}
	if typ == reflect.TypeOf(yaml.Node{}) {
		if n.Kind != yaml.ScalarNode || (n.Tag != "!!str" && n.Tag != "!!int" && n.Tag != "!!float" && n.Tag != "!!bool") {
			return fmt.Errorf("line %d: default must be a scalar value", n.Line)
		}
		return nil
	}
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch typ.Kind() {
	case reflect.Struct:
		if n.Kind != yaml.MappingNode || n.Tag != "!!map" {
			return fmt.Errorf("line %d: expected mapping", n.Line)
		}
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			key, value := n.Content[i], n.Content[i+1]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Value == "<<" || key.Anchor != "" {
				return fmt.Errorf("line %d: expected a plain string field name", key.Line)
			}
			if seen[key.Value] {
				return fmt.Errorf("line %d: duplicate field %q", key.Line, key.Value)
			}
			seen[key.Value] = true
			var field reflect.StructField
			found := false
			for j := 0; j < typ.NumField(); j++ {
				field = typ.Field(j)
				if field.Tag.Get("yaml") == key.Value {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("line %d: unknown field %q", key.Line, key.Value)
			}
			if err := checkNode(value, field.Type, depth+1, count); err != nil {
				return fmt.Errorf("%s: %w", key.Value, err)
			}
		}
	case reflect.Map:
		// Only maps with plain, unique string keys are allowed.
		if typ.Key().Kind() != reflect.String || n.Kind != yaml.MappingNode || n.Tag != "!!map" {
			return fmt.Errorf("line %d: expected mapping", n.Line)
		}
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Value == "<<" || key.Anchor != "" || seen[key.Value] {
				return fmt.Errorf("line %d: expected a unique plain string key", key.Line)
			}
			seen[key.Value] = true
			if err := checkNode(n.Content[i+1], typ.Elem(), depth+1, count); err != nil {
				return err
			}
		}
	case reflect.Slice:
		if n.Kind != yaml.SequenceNode || n.Tag != "!!seq" {
			return fmt.Errorf("line %d: expected sequence", n.Line)
		}
		for _, child := range n.Content {
			if err := checkNode(child, typ.Elem(), depth+1, count); err != nil {
				return err
			}
		}
	default:
		valid := n.Kind == yaml.ScalarNode
		switch typ.Kind() {
		case reflect.String:
			valid = valid && n.Tag == "!!str"
		case reflect.Bool:
			valid = valid && n.Tag == "!!bool"
		case reflect.Int, reflect.Int64:
			valid = valid && n.Tag == "!!int"
		case reflect.Float64:
			valid = valid && (n.Tag == "!!int" || n.Tag == "!!float")
		default:
			valid = false
		}
		if !valid {
			return fmt.Errorf("line %d: wrong value type", n.Line)
		}
	}
	return nil
}
