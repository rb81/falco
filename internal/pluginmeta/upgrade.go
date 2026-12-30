// Upgrade rules let a plugin version say how an instance's saved settings move
// from an older version to this one. The rules are data, not code: they cannot
// run anything, read secrets or reach the network, so a first-party upgrade is
// easy to review and to test.
package pluginmeta

import (
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	maxUpgradeSteps   = 32
	maxUpgradeEntries = 64
)

// Upgrade is one step of settings changes, introduced by the plugin version
// named in Version. Within a step the order is fixed: rename, then set, then
// remove. Only non-secret settings can change; secrets keep their names.
type Upgrade struct {
	Version string            `yaml:"version"`
	Rename  map[string]string `yaml:"rename"` // old name -> new name
	Set     map[string]string `yaml:"set"`    // name -> value as text, used only when the setting is not set yet
	Remove  []string          `yaml:"remove"` // names no longer used
}

// CompareVersions orders two semantic versions: -1, 0 or 1. A version with a
// prerelease sorts before the same version without one. Prerelease identifiers
// compare per semver: numeric ones numerically and below alphanumeric ones,
// alphanumeric ones lexically, and a longer identifier set wins when the
// shared ones are equal. Build metadata is ignored.
func CompareVersions(a, b string) int {
	pa, pb := versionParts(a), versionParts(b)
	for i := 0; i < 3; i++ {
		if c := compareNumeric(pa.num[i], pb.num[i]); c != 0 {
			return c
		}
	}
	switch {
	case pa.pre == pb.pre:
		return 0
	case pa.pre == "":
		return 1
	case pb.pre == "":
		return -1
	}
	return comparePrerelease(pa.pre, pb.pre)
}

// comparePrerelease orders two prerelease strings per semver (see
// CompareVersions).
func comparePrerelease(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		aNum, bNum := isDigits(as[i]), isDigits(bs[i])
		switch {
		case aNum && bNum:
			if c := compareNumeric(as[i], bs[i]); c != 0 {
				return c
			}
		case aNum:
			return -1
		case bNum:
			return 1
		default:
			if c := strings.Compare(as[i], bs[i]); c != 0 {
				return c
			}
		}
	}
	switch {
	case len(as) < len(bs):
		return -1
	case len(as) > len(bs):
		return 1
	}
	return 0
}

// isDigits reports whether s is a non-empty run of ASCII digits.
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// compareNumeric compares two non-negative integer strings of arbitrary
// length without overflowing: leading zeros are dropped, then the shorter
// string is smaller, then lexical order decides.
func compareNumeric(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

type versionInfo struct {
	num [3]string
	pre string
}

// versionParts splits a version already accepted by the version pattern. Text
// that does not match yields empty parts, which is safe because validation
// rejects it.
func versionParts(v string) versionInfo {
	match := versionPattern.FindStringSubmatch(v)
	var out versionInfo
	if match == nil {
		return out
	}
	for i := 0; i < 3; i++ {
		out.num[i] = match[i+1]
	}
	out.pre = match[4]
	return out
}

// validateUpgrades checks the rules when the plugin is parsed, so a bad rule
// fails at install time and never during a user's upgrade.
func (m *Metadata) validateUpgrades(plain map[string]Setting) error {
	if len(m.Upgrades) > maxUpgradeSteps {
		return fmt.Errorf("at most %d upgrade steps are allowed", maxUpgradeSteps)
	}
	last := ""
	for i, step := range m.Upgrades {
		if versionPattern.FindStringSubmatch(step.Version) == nil {
			return fmt.Errorf("step %d: version must be semantic versioning", i+1)
		}
		if CompareVersions(step.Version, m.Version) > 0 {
			return fmt.Errorf("step %d: version %s is newer than the plugin", i+1, step.Version)
		}
		if last != "" && CompareVersions(step.Version, last) <= 0 {
			return fmt.Errorf("step %d: versions must be listed in increasing order", i+1)
		}
		last = step.Version
		if len(step.Rename)+len(step.Set)+len(step.Remove) > maxUpgradeEntries {
			return fmt.Errorf("step %d: too many entries", i+1)
		}
		used := map[string]bool{}
		use := func(name string) error {
			if !namePattern.MatchString(name) || used[name] {
				return fmt.Errorf("step %d: setting name %q is invalid or used twice", i+1, name)
			}
			used[name] = true
			return nil
		}
		// The new names must exist in this version's schema and not be secrets.
		for from, to := range step.Rename {
			if err := use(from); err != nil {
				return err
			}
			if err := use(to); err != nil {
				return err
			}
			if _, ok := plain[to]; !ok {
				return fmt.Errorf("step %d: %q is not a plain setting of this version", i+1, to)
			}
		}
		for name, value := range step.Set {
			if err := use(name); err != nil {
				return err
			}
			setting, ok := plain[name]
			if !ok {
				return fmt.Errorf("step %d: %q is not a plain setting of this version", i+1, name)
			}
			typed, err := typedValue(setting, value)
			if err == nil {
				err = validateValue(setting, typed)
			}
			if err != nil {
				return fmt.Errorf("step %d: the value for %q is not valid", i+1, name)
			}
		}
		for _, name := range step.Remove {
			if err := use(name); err != nil {
				return err
			}
		}
	}
	return nil
}

// typedValue turns the text of a set rule into the type the setting expects.
func typedValue(s Setting, text string) (any, error) {
	switch s.Type {
	case "boolean":
		return strconv.ParseBool(text)
	case "integer":
		n, err := strconv.ParseInt(text, 10, 64)
		return n, err
	case "number":
		return strconv.ParseFloat(text, 64)
	case "secret":
		return nil, fmt.Errorf("secrets cannot be set by an upgrade")
	}
	return text, nil
}

// Migrate applies every upgrade step newer than from to a copy of the saved
// settings and returns the result. The caller must still validate it against
// the plugin's settings with ValidateStoredSettings.
func (m *Metadata) Migrate(from string, values map[string]any) map[string]any {
	out := make(map[string]any, len(values))
	for k, v := range values {
		out[k] = v
	}
	for _, step := range m.Upgrades {
		if CompareVersions(step.Version, from) <= 0 {
			continue
		}
		for old, name := range step.Rename {
			if v, ok := out[old]; ok {
				if _, taken := out[name]; !taken {
					out[name] = v
				}
				delete(out, old)
			}
		}
		for name, text := range step.Set {
			if _, ok := out[name]; ok {
				continue
			}
			for _, setting := range m.Settings {
				if v, err := typedValue(setting, text); setting.Name == name && err == nil {
					out[name] = v
				}
			}
		}
		for _, name := range step.Remove {
			delete(out, name)
		}
	}
	return out
}

// ValidateStoredSettings checks saved non-secret settings: nothing unknown,
// nothing secret, every value valid and every required plain setting present.
// Secrets are stored apart and are checked elsewhere.
func (m *Metadata) ValidateStoredSettings(values map[string]any) error {
	schema := make(map[string]Setting, len(m.Settings))
	for _, s := range m.Settings {
		schema[s.Name] = s
	}
	for name, value := range values {
		s, ok := schema[name]
		if !ok || s.Type == "secret" {
			return fmt.Errorf("unknown setting %q", name)
		}
		if err := validateValue(s, value); err != nil {
			return fmt.Errorf("setting %q: %w", name, err)
		}
	}
	for _, s := range m.Settings {
		if _, ok := values[s.Name]; !ok && s.Type != "secret" && s.Required && s.Default.Kind == 0 {
			return fmt.Errorf("required setting %q is missing", s.Name)
		}
	}
	return nil
}

// PermissionAdditions lists, in plain words, what next asks for beyond old.
// An empty result means the new version asks for nothing new.
func PermissionAdditions(old, next Permissions) []string {
	var out []string
	for _, h := range next.Helpers {
		if !slices.Contains(old.Helpers, h) {
			out = append(out, "use the "+h+" helper")
		}
	}
	oldDest := map[string]bool{}
	for _, d := range old.Destinations {
		oldDest[describeDestination(d)] = true
	}
	for _, d := range next.Destinations {
		if text := describeDestination(d); !oldDest[text] {
			out = append(out, "contact "+text)
		}
	}
	for _, name := range next.RawSecrets {
		if !slices.Contains(old.RawSecrets, name) {
			out = append(out, "read the secret "+name)
		}
	}
	oldBind := map[string]bool{}
	for _, b := range old.SecretBindings {
		oldBind[describeBinding(b)] = true
	}
	for _, b := range next.SecretBindings {
		if text := describeBinding(b); !oldBind[text] {
			out = append(out, "send "+text)
		}
	}
	for _, sock := range next.Sockets {
		if !slices.Contains(old.Sockets, sock) {
			out = append(out, "open the connection "+sock.Name)
		}
	}
	for _, name := range next.SocketSecrets {
		if !slices.Contains(old.SocketSecrets, name) {
			out = append(out, "use the secret "+name+" on a connection")
		}
	}
	oldHB := map[string]bool{}
	for _, b := range old.HeaderBindings {
		oldHB[describeHeaderBinding(b)] = true
	}
	for _, b := range next.HeaderBindings {
		if text := describeHeaderBinding(b); !oldHB[text] {
			out = append(out, "send secrets in headers pasted into the setting "+b.FromSetting+" to "+describeDestination(b.Destination))
		}
	}
	sort.Strings(out)
	return out
}

// OAuthAddition reports whether next asks for browser sign-in beyond what old
// already declared: a new declaration, or a changed one, since a different
// redirect or endpoint is a permission the earlier approval did not cover.
// Removing the declaration is not an addition.
func OAuthAddition(old, next *OAuth) bool {
	if next == nil {
		return false
	}
	return old == nil || !reflect.DeepEqual(old, next)
}

// describeHeaderBinding names a header binding for people.
func describeHeaderBinding(b HeaderBinding) string {
	return b.FromSetting + " to " + describeDestination(b.Destination)
}

// describeDestination names a destination for people: the fixed address, or
// the setting that supplies it.
func describeDestination(d Destination) string {
	switch {
	case d.URL != nil:
		return *d.URL
	case d.FromSetting != nil:
		return "the address in the setting " + *d.FromSetting
	}
	return "an unspecified address"
}

// describeBinding names a secret binding for people.
func describeBinding(b SecretBinding) string {
	return "the secret " + b.Setting + " in the " + b.Header + " header to " + describeDestination(b.Destination)
}

// DeclarationAdditions lists the capability declarations a new version asks
// for beyond what the old one declared, in the same human words
// PermissionAdditions uses. Like OAuthAddition, a changed declaration counts
// as an addition: the earlier approval covered the old text, not the new one.
// Removals are not additions. Instance moves that would ask for anything on
// this list wait for the owner's review (see plugins.planUpgrade).
func DeclarationAdditions(old, next Metadata) []string {
	var out []string
	if next.Inbound != nil && (old.Inbound == nil || !reflect.DeepEqual(old.Inbound, next.Inbound)) {
		out = append(out, "receive incoming messages")
	}
	oldActions := map[string]Action{}
	for _, a := range old.Actions {
		oldActions[a.Name] = a
	}
	for _, a := range next.Actions {
		if prev, ok := oldActions[a.Name]; !ok {
			out = append(out, "use the "+a.Name+" tool")
		} else if !reflect.DeepEqual(prev, a) {
			out = append(out, "change the "+a.Name+" tool")
		}
	}
	if !old.Replies && next.Replies {
		out = append(out, "send replies in a conversation")
	}
	for _, id := range next.Identifiers {
		if !slices.Contains(old.Identifiers, id) {
			out = append(out, "read the "+id+" contact identifiers")
		}
	}
	if next.SenderSetting != "" && next.SenderSetting != old.SenderSetting {
		out = append(out, "send from the address in the setting "+next.SenderSetting)
	}
	if !old.ReferenceModels && next.ReferenceModels {
		out = append(out, "fetch a public model list")
	}
	oldCards := map[string]bool{}
	for _, c := range old.Cards {
		oldCards[c.Name] = true
	}
	for _, c := range next.Cards {
		if !oldCards[c.Name] {
			out = append(out, "show a new card "+c.Name)
		}
	}
	if next.Voice != nil && (old.Voice == nil || !reflect.DeepEqual(old.Voice.Disclosure, next.Voice.Disclosure)) {
		out = append(out, "change the voice consent text")
	}
	sort.Strings(out)
	return out
}
