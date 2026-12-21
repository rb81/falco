// This file holds the metadata a communication (channel) plugin declares:
// which kinds of address it understands, the extra actions it offers, and the
// sockets it may open. Everything here is validated before a plugin is stored;
// the channel adapter then decides what each declaration may do.
package pluginmeta

import (
	"fmt"
	"regexp"
	"strings"
)

// Identifier types a channel plugin may declare. They describe the shape of an
// address and are generic, so the core never needs to know a provider.
var IdentifierTypes = []string{"email", "phone", "handle", "id"}

// Action is a plugin-specific feature of a channel, such as a poll or an
// out-of-office reply. The plugin declares it; the adapter validates input
// against Fields, applies the Class through the instance's access level and
// hands the request to the plugin. The core never interprets the action.
type Action struct {
	Name        string        `yaml:"name"`
	Description string        `yaml:"description"`
	Class       string        `yaml:"class"`
	Schedulable bool          `yaml:"schedulable"`
	Fields      []ActionField `yaml:"fields"`
}

// ActionField is one input of an action. Types are deliberately few so the
// adapter can build and enforce the schema itself.
type ActionField struct {
	Name        string   `yaml:"name"`
	Type        string   `yaml:"type"`
	Description string   `yaml:"description"`
	Required    bool     `yaml:"required"`
	Options     []string `yaml:"options"`
	MaxLength   *int     `yaml:"max_length"`
}

// Socket declares one endpoint the plugin may open with the tcp helper. The
// host, port and security mode come from the instance's settings, so the user
// stays in control of where data goes. Only TLS is ever allowed.
type Socket struct {
	Name            string `yaml:"name"`
	HostSetting     string `yaml:"host_setting"`
	PortSetting     string `yaml:"port_setting"`
	SecuritySetting string `yaml:"security_setting"`
}

// Inbound is what a channel declares to receive messages. The core fetches
// them, has the guardian judge each one against Checks, and quarantines any
// whose verdict is at or beyond the threshold. Scale lists the verdicts the
// guardian may give, most severe first (for example malicious, undetermined,
// benign). The threshold is the plugin's own (QuarantineAt) unless it names a
// setting (ThresholdSetting) so the user can choose; the setting is an enum
// whose options are scale values or "all".
type Inbound struct {
	Scale            []string `yaml:"scale"`
	Checks           []string `yaml:"checks"`
	QuarantineAt     string   `yaml:"quarantine_at"`
	ThresholdSetting string   `yaml:"threshold_setting"`
	// Watch says the plugin implements the "watch" operation (wait for news).
	Watch bool `yaml:"watch"`
	// ReceiveOnly says the plugin cannot send; the adapter offers no send tool.
	ReceiveOnly bool `yaml:"receive_only"`
}

// QuarantineAll is the threshold value that quarantines every inbound message.
const QuarantineAll = "all"

// Limits for channel declarations.
const (
	maxActions      = 16
	maxActionFields = 16
	maxSockets      = 4
)

var (
	actionPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)
	// reservedActions are operation names the adapter owns.
	reservedActions = []string{"send", "fetch", "watch", "get_message", "list_contacts", "list_messages"}
)

var pairGroupPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// validatePairing checks pair_group and the shared settings. Pairing is only
// for channel plugins, and a setting can only be shared inside a group.
func validatePairing(m *Metadata) error {
	if m.PairGroup != "" {
		if m.Adapter != "channel" {
			return fmt.Errorf("pair_group is only defined for channel plugins")
		}
		if !pairGroupPattern.MatchString(m.PairGroup) {
			return fmt.Errorf("pair_group must be lowercase letters, digits, - or _ (up to 32)")
		}
	}
	for _, st := range m.Settings {
		if st.Shared && m.PairGroup == "" {
			return fmt.Errorf("setting %q is shared but the plugin has no pair_group", st.Name)
		}
	}
	return nil
}

// validateChannel checks channel-only fields and the socket declarations,
// which any adapter could in principle use. settings maps setting names to types.
func validateChannel(m *Metadata, settings map[string]string) error {
	if m.Adapter != "channel" && (m.Identifiers != nil || m.Actions != nil || m.Inbound != nil || m.Replies || m.Attachments || m.CalendarMail || m.SenderSetting != "") {
		return fmt.Errorf("identifiers, actions, inbound, replies, attachments, calendar_mail and sender_setting are only defined for channel plugins")
	}
	if err := validateSockets(m, settings); err != nil {
		return err
	}
	if err := validatePairing(m); err != nil {
		return err
	}
	if m.Adapter != "channel" {
		return nil
	}
	if len(m.Identifiers) == 0 {
		return fmt.Errorf("a channel plugin must declare identifiers")
	}
	if err := uniqueAllowed("identifiers", m.Identifiers, map[string]bool{"email": true, "phone": true, "handle": true, "id": true}); err != nil {
		return err
	}
	if err := validateInbound(m, settings); err != nil {
		return err
	}
	if m.SenderSetting != "" && settings[m.SenderSetting] != "string" {
		return fmt.Errorf("sender_setting must name a declared string setting")
	}
	if m.CalendarMail && (m.SenderSetting == "" || !contains(m.Identifiers, "email")) {
		return fmt.Errorf("calendar_mail needs sender_setting and the email identifier")
	}
	if len(m.Actions) > maxActions {
		return fmt.Errorf("too many actions")
	}
	seen := map[string]bool{}
	for _, a := range m.Actions {
		if !actionPattern.MatchString(a.Name) || seen[a.Name] || contains(reservedActions, a.Name) {
			return fmt.Errorf("invalid, reserved or duplicate action name %q", a.Name)
		}
		seen[a.Name] = true
		if strings.TrimSpace(a.Description) == "" || len(a.Description) > 400 {
			return fmt.Errorf("action %s: description is required and limited to 400 bytes", a.Name)
		}
		if a.Class != ClassRead && a.Class != ClassWrite && a.Class != ClassSend {
			return fmt.Errorf("action %s: class must be read, write or send", a.Name)
		}
		if a.Schedulable && a.Class == ClassRead {
			return fmt.Errorf("action %s: a read action cannot be scheduled", a.Name)
		}
		if err := validateFields(a); err != nil {
			return err
		}
	}
	return nil
}

// validateFields checks the inputs of one action.
func validateFields(a Action) error {
	if len(a.Fields) > maxActionFields {
		return fmt.Errorf("action %s: too many fields", a.Name)
	}
	names := map[string]bool{}
	for _, f := range a.Fields {
		if !namePattern.MatchString(f.Name) || names[f.Name] {
			return fmt.Errorf("action %s: invalid or duplicate field %q", a.Name, f.Name)
		}
		names[f.Name] = true
		switch f.Type {
		case "string", "integer", "boolean", "enum":
		default:
			return fmt.Errorf("action %s field %s: unknown type %q", a.Name, f.Name, f.Type)
		}
		if f.Type == "enum" && len(f.Options) == 0 || f.Type != "enum" && f.Options != nil {
			return fmt.Errorf("action %s field %s: options are required for enums and only for enums", a.Name, f.Name)
		}
		if f.MaxLength != nil && (f.Type != "string" || *f.MaxLength < 1 || *f.MaxLength > 8192) {
			return fmt.Errorf("action %s field %s: max_length is for strings, 1 to 8192", a.Name, f.Name)
		}
		if len(f.Description) > 400 {
			return fmt.Errorf("action %s field %s: description too long", a.Name, f.Name)
		}
	}
	return nil
}

// validateSockets checks socket declarations against the settings and helpers.
func validateSockets(m *Metadata, settings map[string]string) error {
	p := m.Permissions
	hasTCP := contains(p.Helpers, "tcp")
	if hasTCP != (len(p.Sockets) > 0) {
		return fmt.Errorf("the tcp helper and at least one socket must be declared together")
	}
	if len(p.Sockets) > maxSockets {
		return fmt.Errorf("too many sockets")
	}
	names := map[string]bool{}
	for _, s := range p.Sockets {
		if !namePattern.MatchString(s.Name) || names[s.Name] {
			return fmt.Errorf("invalid or duplicate socket name %q", s.Name)
		}
		names[s.Name] = true
		if settings[s.HostSetting] != "string" || settings[s.PortSetting] != "integer" || settings[s.SecuritySetting] != "enum" {
			return fmt.Errorf("socket %s: host_setting must be a string, port_setting an integer and security_setting an enum setting", s.Name)
		}
		for _, st := range m.Settings {
			if st.Name == s.SecuritySetting {
				for _, o := range st.Options {
					if o != "tls" && o != "starttls" {
						return fmt.Errorf("socket %s: security options may only be tls or starttls", s.Name)
					}
				}
			}
		}
	}
	seen := map[string]bool{}
	for _, name := range p.SocketSecrets {
		if seen[name] || settings[name] != "secret" {
			return fmt.Errorf("socket_secrets must uniquely name secret settings: %q", name)
		}
		seen[name] = true
	}
	if len(p.SocketSecrets) > 0 && !hasTCP {
		return fmt.Errorf("socket_secrets require the tcp helper")
	}
	return nil
}

var verdictPattern = regexp.MustCompile(`^[a-z][a-z_]{0,23}$`)

// validateInbound checks the inbound declaration of a channel plugin.
func validateInbound(m *Metadata, settings map[string]string) error {
	in := m.Inbound
	if in == nil {
		return nil
	}
	if len(in.Scale) < 2 || len(in.Scale) > 5 {
		return fmt.Errorf("inbound: scale needs two to five verdicts")
	}
	seen := map[string]bool{}
	for _, v := range in.Scale {
		if !verdictPattern.MatchString(v) || v == QuarantineAll || seen[v] {
			return fmt.Errorf("inbound: invalid or duplicate verdict %q", v)
		}
		seen[v] = true
	}
	if len(in.Checks) == 0 || len(in.Checks) > 16 {
		return fmt.Errorf("inbound: one to sixteen checks are required")
	}
	for _, c := range in.Checks {
		if strings.TrimSpace(c) == "" || len(c) > 400 {
			return fmt.Errorf("inbound: each check is required and limited to 400 bytes")
		}
	}
	// The least severe verdict means "fine"; quarantining at it is "all".
	if in.QuarantineAt != QuarantineAll && (!seen[in.QuarantineAt] || in.QuarantineAt == in.Scale[len(in.Scale)-1]) {
		return fmt.Errorf("inbound: quarantine_at must be a verdict other than the least severe, or %q", QuarantineAll)
	}
	if in.ThresholdSetting == "" {
		return nil
	}
	if settings[in.ThresholdSetting] != "enum" {
		return fmt.Errorf("inbound: threshold_setting must name an enum setting")
	}
	for _, s := range m.Settings {
		if s.Name != in.ThresholdSetting {
			continue
		}
		for _, o := range s.Options {
			if o != QuarantineAll && (!seen[o] || o == in.Scale[len(in.Scale)-1]) {
				return fmt.Errorf("inbound: threshold option %q is not a quarantinable verdict", o)
			}
		}
	}
	return nil
}
