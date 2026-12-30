// This file validates metadata declarations and supplied setting values.
package pluginmeta

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

var (
	idPattern      = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	namePattern    = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	versionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)
	headerPattern  = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
)

// ValidHeaderName reports whether name is a legal HTTP header name within the
// bounds the runtime enforces, for headers an instance declares at call time.
func ValidHeaderName(name string) bool {
	return len(name) > 0 && len(name) <= 256 && headerPattern.MatchString(name)
}

// Adapters lists the adapters built into the core. A plugin names exactly one
// of them; adding an adapter is a core change.
var Adapters = []string{"inference", "mcp", "calendar", "channel", "voice", "files", "reading"}

// ValidVersion reports whether v is a semantic version metadata accepts.
func ValidVersion(v string) bool {
	return len(v) <= 128 && versionPattern.MatchString(v)
}

// IsAdapter reports whether name is a built-in adapter.
func IsAdapter(name string) bool { return slices.Contains(Adapters, name) }

// validate checks cross-field rules that YAML types alone cannot express.
func (m *Metadata) validate(root *yaml.Node) error {
	if len(m.ID) > 128 || !idPattern.MatchString(m.ID) {
		return fmt.Errorf("id must be a lowercase hyphenated identifier")
	}
	if strings.TrimSpace(m.Name) == "" || strings.TrimSpace(m.Purpose) == "" {
		return fmt.Errorf("name and purpose must not be empty")
	}
	match := versionPattern.FindStringSubmatch(m.Version)
	if len(m.Version) > 128 || match == nil {
		return fmt.Errorf("version must be semantic versioning")
	}
	for _, part := range strings.Split(match[4], ".") {
		if len(part) > 1 && part[0] == '0' && strings.Trim(part, "0123456789") == "" {
			return fmt.Errorf("version has a numeric prerelease with a leading zero")
		}
	}
	if !IsAdapter(m.Adapter) {
		return fmt.Errorf("unknown adapter %q", m.Adapter)
	}
	if hasField(root, "backend") && (m.Adapter != "files" || !idPattern.MatchString(m.Backend)) {
		return fmt.Errorf("backend must name a registered files backend")
	}
	if !hasField(root, "backend") && m.Backend != "" {
		return fmt.Errorf("backend is only defined for files")
	}
	if err := m.validateProvenance(); err != nil {
		return err
	}
	if !hasField(root, "permissions") {
		return fmt.Errorf("permissions is required")
	}
	if m.Adapter != "inference" && (hasField(root, "supports") || hasField(root, "capabilities") || hasField(root, "options") || hasField(root, "reference_models")) {
		return fmt.Errorf("supports, capabilities, options and reference_models are only defined for inference")
	}
	if err := uniqueAllowed("helpers", m.Permissions.Helpers, map[string]bool{"http": true, "log": true, "crypto": true, "time": true, "tcp": true}); err != nil {
		return err
	}
	if m.Adapter == "files" {
		if contains(m.Permissions.Helpers, "http") || contains(m.Permissions.Helpers, "tcp") ||
			len(m.Permissions.Destinations) > 0 || len(m.Permissions.SecretBindings) > 0 ||
			len(m.Permissions.Sockets) > 0 || len(m.Permissions.SocketSecrets) > 0 {
			return fmt.Errorf("files plugins cannot request network helpers or destinations")
		}
		if len(m.Permissions.RawSecrets) > 0 {
			return fmt.Errorf("files plugins cannot expose secrets directly to plugin code")
		}
		if m.OAuth != nil {
			return fmt.Errorf("files plugins cannot declare oauth")
		}
	}
	if m.Adapter == "reading" {
		// The reading adapter fetches approved addresses itself; a plugin with
		// its own network access could read addresses the owner never approved.
		if contains(m.Permissions.Helpers, "http") || contains(m.Permissions.Helpers, "tcp") ||
			len(m.Permissions.Destinations) > 0 || len(m.Permissions.SecretBindings) > 0 ||
			len(m.Permissions.HeaderBindings) > 0 ||
			len(m.Permissions.Sockets) > 0 || len(m.Permissions.SocketSecrets) > 0 {
			return fmt.Errorf("reading plugins cannot request network helpers or destinations; the adapter fetches approved addresses")
		}
		if len(m.Permissions.RawSecrets) > 0 {
			return fmt.Errorf("reading plugins cannot expose secrets directly to plugin code")
		}
		if m.OAuth != nil {
			return fmt.Errorf("reading plugins cannot declare oauth")
		}
	}
	if err := uniqueAllowed("capabilities", m.Capabilities, map[string]bool{"tools": true, "streaming": true, "vision": true, "image_output": true, "audio_output": true, "embeddings": true}); err != nil {
		return err
	}
	if err := uniqueAllowed("supports", m.Supports, map[string]bool{"temperature": true, "top_p": true, "stop": true, "reasoning": true, "options": true, "strict_tools": true, "response_format": true}); err != nil {
		return err
	}
	settings, err := validateSchema(m.Settings)
	if err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	// A feature plugin is installed once with no account form to fill, so a
	// setting it requires must carry a default; otherwise the implicit
	// instance could never be created.
	if m.Feature() {
		for _, s := range m.Settings {
			if s.Required && s.Default.IsZero() {
				return fmt.Errorf("settings: feature plugins cannot require %q without a default", s.Name)
			}
		}
	}
	// The web provider flow hardcodes the setting names base_url and api_key
	// and promises write-only secret handling for the key. Enforce the types
	// here so a plugin cannot declare api_key as a plain string and silently
	// bypass encrypted storage, write-only disclosure, redaction and
	// clearability.
	if m.Adapter == "inference" {
		if t, ok := settings["api_key"]; ok && t != "secret" {
			return fmt.Errorf("inference setting api_key must be type secret, not %q", t)
		}
		if t, ok := settings["base_url"]; ok && t != "url" {
			return fmt.Errorf("inference setting base_url must be type url, not %q", t)
		}
	}
	plain := make(map[string]Setting, len(m.Settings))
	for _, s := range m.Settings {
		if s.Type != "secret" {
			plain[s.Name] = s
		}
	}
	if err := m.validateUpgrades(plain); err != nil {
		return fmt.Errorf("upgrades: %w", err)
	}
	if _, err := validateSchema(m.Options); err != nil {
		return fmt.Errorf("options: %w", err)
	}
	if err := validatePresets(m); err != nil {
		return fmt.Errorf("presets: %w", err)
	}
	if hasField(root, "options") && !contains(m.Supports, "options") {
		return fmt.Errorf("options schema requires options in supports")
	}
	if err := validateChannel(m, settings); err != nil {
		return err
	}
	if err := validateVoice(m); err != nil {
		return err
	}
	if err := m.validateRecords(); err != nil {
		return err
	}
	if err := m.validateCards(); err != nil {
		return err
	}
	if len(m.Permissions.Destinations) > 0 && !contains(m.Permissions.Helpers, "http") {
		return fmt.Errorf("destinations require the http helper")
	}
	destinations := map[string]bool{}
	for _, d := range m.Permissions.Destinations {
		if (d.URL == nil) == (d.FromSetting == nil) {
			return fmt.Errorf("destination must select exactly one of url or from_setting")
		}
		if d.URL != nil {
			if !validURL(*d.URL) {
				return fmt.Errorf("destination url must be an absolute HTTP(S) URL without credentials or fragment")
			}
		} else {
			if settings[*d.FromSetting] != "url" {
				return fmt.Errorf("destination from_setting %q must name a url setting", *d.FromSetting)
			}
		}
		key := destinationKey(d)
		if destinations[key] {
			return fmt.Errorf("duplicate destination")
		}
		destinations[key] = true
	}
	secrets := map[string]bool{}
	for _, name := range m.Permissions.RawSecrets {
		if secrets[name] || settings[name] != "secret" {
			return fmt.Errorf("raw_secrets must uniquely name secret settings: %q", name)
		}
		secrets[name] = true
	}
	bindings := map[string]bool{}
	bound := map[string]bool{}
	for _, binding := range m.Permissions.SecretBindings {
		d := binding.Destination
		if settings[binding.Setting] != "secret" || (d.URL == nil) == (d.FromSetting == nil) ||
			!destinations[destinationKey(d)] || len(binding.Header) > 256 || !headerPattern.MatchString(binding.Header) {
			return fmt.Errorf("secret binding must name a secret, declared destination and valid header")
		}
		key := binding.Setting + "\x00" + destinationKey(d) + "\x00" + strings.ToLower(binding.Header)
		if bindings[key] {
			return fmt.Errorf("duplicate secret binding for %q", binding.Setting)
		}
		bindings[key] = true
		bound[binding.Setting] = true
	}
	for _, hb := range m.Permissions.HeaderBindings {
		d := hb.Destination
		if settings[hb.FromSetting] != "string" || (d.URL == nil) == (d.FromSetting == nil) ||
			!destinations[destinationKey(d)] {
			return fmt.Errorf("header binding must name a declared string setting and a declared destination")
		}
	}
	for name, typ := range settings {
		hostOwnedSecret := m.Adapter == "files" && m.Backend != ""
		// Secrets the OAuth broker uses core-side (client secret, refresh
		// token) need no plugin-side declaration of their own.
		brokerSecret := m.OAuth != nil && (name == m.OAuth.ClientSecretSetting || name == m.OAuth.RefreshTokenSetting)
		if typ == "secret" && !hostOwnedSecret && !brokerSecret && !secrets[name] && !bound[name] && !contains(m.Permissions.SocketSecrets, name) {
			return fmt.Errorf("secret setting %q requires a binding, raw_secrets or socket_secrets declaration", name)
		}
	}
	if err := m.validateOAuth(settings, secrets, bound); err != nil {
		return err
	}
	return nil
}

// oauthPlaceholderPattern finds {setting} placeholders in oauth endpoint URLs.
var oauthPlaceholderPattern = regexp.MustCompile(`\{[^{}]*\}`)

// validateOAuth checks the optional OAuth broker declaration. The core owns
// the token lifecycle, so the declaration names settings rather than values,
// and the refresh-token setting must carry a secret binding: that binding is
// how the core injects the current access token into plugin requests.
func (m *Metadata) validateOAuth(settings map[string]string, rawSecrets, bound map[string]bool) error {
	o := m.OAuth
	if o == nil {
		return nil
	}
	for name, v := range map[string]string{
		"authorization_url": o.AuthorizationURL, "token_url": o.TokenURL,
		"scope":             o.Scope,
		"client_id_setting": o.ClientIDSetting, "refresh_token_setting": o.RefreshTokenSetting,
	} {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("oauth %s is required", name)
		}
	}
	for _, tmpl := range []string{o.AuthorizationURL, o.TokenURL} {
		if err := validateOAuthURLTemplate(tmpl, settings); err != nil {
			return fmt.Errorf("oauth: %v", err)
		}
	}
	if settings[o.ClientIDSetting] != "string" {
		return fmt.Errorf("oauth client_id_setting %q must name a declared string setting", o.ClientIDSetting)
	}
	if o.ClientSecretSetting != "" && settings[o.ClientSecretSetting] != "secret" {
		return fmt.Errorf("oauth client_secret_setting %q must name a declared secret setting", o.ClientSecretSetting)
	}
	if settings[o.RefreshTokenSetting] != "secret" {
		return fmt.Errorf("oauth refresh_token_setting %q must name a declared secret setting", o.RefreshTokenSetting)
	}
	for _, name := range []string{o.ClientSecretSetting, o.RefreshTokenSetting} {
		if name != "" && rawSecrets[name] {
			return fmt.Errorf("oauth secret setting %q must stay out of raw_secrets; the core handles it", name)
		}
	}
	if !bound[o.RefreshTokenSetting] {
		return fmt.Errorf("oauth refresh_token_setting %q needs a secret binding so the core can inject the access token", o.RefreshTokenSetting)
	}
	for k, v := range o.ExtraAuthParams {
		if k == "" || len(k) > 64 || len(v) > 256 || strings.ContainsAny(k+v, "\r\n\x00") {
			return fmt.Errorf("oauth extra_auth_params must be short single-line values")
		}
	}
	return nil
}

// validateOAuthURLTemplate checks an oauth endpoint URL that may carry
// {setting} placeholders. Placeholders must name declared non-secret settings;
// a url-typed setting stands for a whole URL, a string-typed one for a host
// or path part.
func validateOAuthURLTemplate(tmpl string, settings map[string]string) error {
	if len(tmpl) == 0 || len(tmpl) > 1024 {
		return fmt.Errorf("endpoint url is empty or too long")
	}
	probe := oauthPlaceholderPattern.ReplaceAllStringFunc(tmpl, func(ph string) string {
		name := ph[1 : len(ph)-1]
		if settings[name] == "url" {
			return "https://x"
		}
		return "x"
	})
	for _, ph := range oauthPlaceholderPattern.FindAllString(tmpl, -1) {
		name := ph[1 : len(ph)-1]
		if typ, ok := settings[name]; !ok || typ == "secret" {
			return fmt.Errorf("placeholder %s must name a declared non-secret setting", ph)
		}
	}
	if strings.Contains(probe, "{") || strings.Contains(probe, "}") {
		return fmt.Errorf("unclosed placeholder in %q", tmpl)
	}
	if !validURL(probe) {
		return fmt.Errorf("endpoint url must be absolute HTTP(S) without credentials or fragment: %q", tmpl)
	}
	return nil
}

// destinationKey identifies an already validated destination by its declaration.
func destinationKey(d Destination) string {
	if d.URL != nil {
		return "url:" + *d.URL
	}
	if d.FromSetting != nil {
		return "setting:" + *d.FromSetting
	}
	return ""
}

// hasField distinguishes an omitted field from an explicitly empty field.
func hasField(n *yaml.Node, name string) bool {
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == name {
			return true
		}
	}
	return false
}

// uniqueAllowed rejects repeated and unsupported declarations.
func uniqueAllowed(field string, values []string, allowed map[string]bool) error {
	seen := map[string]bool{}
	for _, value := range values {
		if !allowed[value] || seen[value] {
			return fmt.Errorf("%s contains unknown or duplicate value %q", field, value)
		}
		seen[value] = true
	}
	return nil
}

// contains reports whether a declaration includes a particular value.
func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

// validateSchema checks each setting and returns its type by name.
func validateSchema(schema []Setting) (map[string]string, error) {
	names := map[string]string{}
	for _, s := range schema {
		if len(s.Name) > 128 || !namePattern.MatchString(s.Name) || names[s.Name] != "" {
			return nil, fmt.Errorf("invalid or duplicate setting name %q", s.Name)
		}
		if strings.TrimSpace(s.Label) == "" {
			return nil, fmt.Errorf("%s: label is required", s.Name)
		}
		switch s.Type {
		case "string", "url", "secret", "integer", "number", "boolean", "enum":
		default:
			return nil, fmt.Errorf("%s: unknown type %q", s.Name, s.Type)
		}
		names[s.Name] = s.Type
		text := s.Type == "string" || s.Type == "url" || s.Type == "secret"
		numeric := s.Type == "integer" || s.Type == "number"
		if !text && (s.MinLength != nil || s.MaxLength != nil || s.Pattern != "") {
			return nil, fmt.Errorf("%s: text rules require a text type", s.Name)
		}
		if s.MinLength != nil && *s.MinLength < 0 || s.MaxLength != nil && *s.MaxLength < 0 ||
			s.MinLength != nil && s.MaxLength != nil && *s.MinLength > *s.MaxLength {
			return nil, fmt.Errorf("%s: invalid length bounds", s.Name)
		}
		if s.Pattern != "" {
			if _, err := regexp.Compile(s.Pattern); err != nil {
				return nil, fmt.Errorf("%s: invalid pattern: %w", s.Name, err)
			}
		}
		if !numeric && (s.Min != nil || s.Max != nil) {
			return nil, fmt.Errorf("%s: numeric rules require a numeric type", s.Name)
		}
		if s.Min != nil && (math.IsNaN(*s.Min) || math.IsInf(*s.Min, 0)) ||
			s.Max != nil && (math.IsNaN(*s.Max) || math.IsInf(*s.Max, 0)) ||
			s.Min != nil && s.Max != nil && *s.Min > *s.Max {
			return nil, fmt.Errorf("%s: invalid numeric bounds", s.Name)
		}
		if s.Type == "enum" {
			if len(s.Options) == 0 {
				return nil, fmt.Errorf("%s: enum requires options", s.Name)
			}
			seen := map[string]bool{}
			for _, option := range s.Options {
				if strings.TrimSpace(option) == "" || seen[option] {
					return nil, fmt.Errorf("%s: enum options must be nonempty and unique", s.Name)
				}
				seen[option] = true
			}
		} else if s.Options != nil {
			return nil, fmt.Errorf("%s: options require an enum", s.Name)
		}
		if s.Default.Kind != 0 {
			if s.Type == "secret" {
				return nil, fmt.Errorf("%s: secret defaults are not allowed", s.Name)
			}
			if s.Type == "integer" && s.Default.Tag != "!!int" {
				return nil, fmt.Errorf("%s: integer default must be an integer", s.Name)
			}
			var value any
			if err := s.Default.Decode(&value); err != nil {
				return nil, fmt.Errorf("%s: invalid default", s.Name)
			}
			if err := validateValue(s, value); err != nil {
				return nil, fmt.Errorf("%s: invalid default: %w", s.Name, err)
			}
		}
	}
	return names, nil
}

// ValidateSettings rejects unknown, missing, or invalid supplied settings.
// It does not insert defaults or grant the declared permissions.
func (m *Metadata) ValidateSettings(values map[string]any) error {
	schema := make(map[string]Setting, len(m.Settings))
	for _, setting := range m.Settings {
		schema[setting.Name] = setting
	}
	for name, value := range values {
		setting, ok := schema[name]
		if !ok {
			return fmt.Errorf("unknown setting %q", name)
		}
		if err := validateValue(setting, value); err != nil {
			return fmt.Errorf("setting %q: %w", name, err)
		}
	}
	for _, setting := range m.Settings {
		if _, ok := values[setting.Name]; !ok && setting.Required && setting.Default.Kind == 0 {
			return fmt.Errorf("required setting %q is missing", setting.Name)
		}
	}
	return nil
}

// validateValue checks a value without including potentially secret contents in errors.
func validateValue(s Setting, value any) error {
	switch s.Type {
	case "string", "url", "secret", "enum":
		v, ok := value.(string)
		if !ok {
			return fmt.Errorf("expected %s", s.Type)
		}
		length := utf8.RuneCountInString(v)
		if len(v) > MaxFrontmatterBytes || !utf8.ValidString(v) || s.Required && strings.TrimSpace(v) == "" ||
			s.MinLength != nil && length < *s.MinLength || s.MaxLength != nil && length > *s.MaxLength {
			return fmt.Errorf("invalid text length or content")
		}
		if s.Pattern != "" {
			pattern, err := regexp.Compile(s.Pattern)
			if err != nil || !pattern.MatchString(v) {
				return fmt.Errorf("invalid pattern or value does not match pattern")
			}
		}
		if s.Type == "url" && !validURL(v) {
			return fmt.Errorf("expected an absolute HTTP(S) URL without credentials or fragment")
		}
		if s.Type == "enum" && !contains(s.Options, v) {
			return fmt.Errorf("value is not an allowed option")
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("expected boolean")
		}
	case "integer", "number":
		var number float64
		switch v := value.(type) {
		case int:
			number = float64(v)
		case int64:
			number = float64(v)
		case float64:
			number = v
		default:
			return fmt.Errorf("expected %s", s.Type)
		}
		if math.IsNaN(number) || math.IsInf(number, 0) ||
			s.Type == "integer" && (math.Trunc(number) != number || math.Abs(number) > 9007199254740991) ||
			s.Min != nil && number < *s.Min || s.Max != nil && number > *s.Max {
			return fmt.Errorf("invalid %s or out of bounds", s.Type)
		}
	default:
		return fmt.Errorf("unknown setting type")
	}
	return nil
}

// validURL checks syntax only; it does not authorize or resolve a destination.
func validURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") &&
		u.Hostname() != "" && u.User == nil && u.Fragment == "" && !strings.Contains(raw, "#")
}

// validatePresets checks that preset ids are unique and that each preset only
// fills declared, non-secret settings with valid values.
func validatePresets(m *Metadata) error {
	schema := make(map[string]Setting, len(m.Settings))
	for _, s := range m.Settings {
		schema[s.Name] = s
	}
	seen := map[string]bool{}
	for _, p := range m.Presets {
		if !idPattern.MatchString(p.ID) || seen[p.ID] || strings.TrimSpace(p.Label) == "" {
			return fmt.Errorf("each preset needs a unique id and a label")
		}
		seen[p.ID] = true
		for name, value := range p.Settings {
			s, ok := schema[name]
			if !ok || !slices.Contains([]string{"string", "url", "enum"}, s.Type) {
				return fmt.Errorf("preset %q sets %q, which is not a declared text setting", p.ID, name)
			}
			if err := validateValue(s, value); err != nil {
				return fmt.Errorf("preset %q setting %q: %w", p.ID, name, err)
			}
		}
	}
	return nil
}

// validateProvenance checks the optional author, author_url, repo, published
// and licence fields. They are shown to the user before a plugin is installed, so they are
// kept short and plain.
func (m *Metadata) validateProvenance() error {
	for name, v := range map[string]string{"author": m.Author, "licence": m.Licence} {
		if utf8.RuneCountInString(v) > 100 || strings.ContainsFunc(v, unicode.IsControl) {
			return fmt.Errorf("%s must be plain text of at most 100 characters", name)
		}
	}
	for name, v := range map[string]string{"repo": m.Repo, "author_url": m.AuthorURL} {
		if v == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || len(v) > 200 {
			return fmt.Errorf("%s must be an https URL without credentials, of at most 200 characters", name)
		}
	}
	if m.Published != "" {
		if _, err := time.Parse("2006-01-02", m.Published); err != nil {
			return fmt.Errorf("published must be a date written as \"YYYY-MM-DD\" (in quotes)")
		}
	}
	return nil
}
