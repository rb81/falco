// This file defines the access levels an instance of a plugin can be given.
//
// Access levels are decided per adapter, not per plugin. An adapter whose
// operations all follow the same risk pattern (for example calendars: read,
// write, delete) lists its levels here, and every plugin of that adapter
// shares them. An adapter whose tools differ widely (MCP) has no levels and
// relies on per-tool approval instead.
//
// A level only names which classes of operation an instance may use. The
// adapter decides which operation belongs to which class, and the core
// enforces the level when it exposes tools and again when it runs them.
package pluginmeta

// Classes of operation. Every operation of a level-based adapter has exactly
// one class, which keeps the levels the same across adapters.
const (
	// ClassRead operations only look at data.
	ClassRead = "read"
	// ClassWrite operations create or change data.
	ClassWrite = "write"
	// ClassSend operations deliver something to another person or system.
	ClassSend = "send"
	// ClassDelete operations remove data and cannot easily be undone.
	ClassDelete = "delete"
)

// Access level names shared by level-based adapters.
const (
	AccessRead      = "read"
	AccessReadWrite = "read_write"
	AccessFull      = "full"
	// AccessSend is the most a channel instance can have.
	AccessSend = "send"
)

// AccessLevel is one choice of access for an instance.
type AccessLevel struct {
	// Name is the stored value.
	Name string
	// Label and Description are shown to the user next to the choice.
	Label       string
	Description string
	// Allows lists the operation classes this level permits.
	Allows []string
}

// adapterAccess maps an adapter to its levels, ordered from least to most
// access. The first level is the default for new instances.
var adapterAccess = map[string][]AccessLevel{
	"channel": {
		{Name: AccessRead, Label: "Read only", Description: "The agent can look at contacts and sent messages but cannot send anything.",
			Allows: []string{ClassRead}},
		{Name: AccessReadWrite, Label: "Read and write", Description: "The agent can also use this channel's non-sending features, but still cannot send messages.",
			Allows: []string{ClassRead, ClassWrite}},
		{Name: AccessSend, Label: "Read, write and send", Description: "The agent can also send messages to contacts you have approved. Messages to anyone else wait for your approval.",
			Allows: []string{ClassRead, ClassWrite, ClassSend}},
	},
	"calendar": {
		{Name: AccessRead, Label: "Read only", Description: "The agent can look at calendars and events but not change anything.",
			Allows: []string{ClassRead}},
		{Name: AccessReadWrite, Label: "Read and write", Description: "The agent can also add and edit events, but not delete them.",
			Allows: []string{ClassRead, ClassWrite}},
		{Name: AccessFull, Label: "Full access", Description: "The agent can also delete events.",
			Allows: []string{ClassRead, ClassWrite, ClassDelete}},
	},
	"files": {
		{Name: AccessRead, Label: "Read only", Description: "The agent can list, search and read files but cannot change them.",
			Allows: []string{ClassRead}},
		{Name: AccessReadWrite, Label: "Read and write", Description: "The agent can also create, replace and move files, but cannot delete them.",
			Allows: []string{ClassRead, ClassWrite}},
		{Name: AccessFull, Label: "Full access", Description: "The agent can also delete files.",
			Allows: []string{ClassRead, ClassWrite, ClassDelete}},
	},
	"reading": {
		{Name: AccessRead, Label: "Read only", Description: "The agent can read web pages through addresses you approve. Every address needs your approval first.",
			Allows: []string{ClassRead}},
	},
}

// AccessLevels returns the levels of an adapter, least access first, or nil
// when the adapter has no access levels. The result is a copy.
func AccessLevels(adapter string) []AccessLevel {
	levels := adapterAccess[adapter]
	out := make([]AccessLevel, len(levels))
	for i, l := range levels {
		l.Allows = append([]string(nil), l.Allows...)
		out[i] = l
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// DefaultAccess returns the level new instances start with: the least access
// the adapter offers. It is empty for adapters without levels.
func DefaultAccess(adapter string) string {
	if levels := adapterAccess[adapter]; len(levels) > 0 {
		return levels[0].Name
	}
	return ""
}

// ValidAccess reports whether level is one of the adapter's levels.
func ValidAccess(adapter, level string) bool {
	for _, l := range adapterAccess[adapter] {
		if l.Name == level {
			return true
		}
	}
	return false
}

// AccessAllows reports whether the level permits operations of the class.
// Unknown adapters, unknown levels and unknown classes are all denied.
func AccessAllows(adapter, level, class string) bool {
	for _, l := range adapterAccess[adapter] {
		if l.Name != level {
			continue
		}
		for _, c := range l.Allows {
			if c == class {
				return true
			}
		}
	}
	return false
}
