// This file defines the calendar adapter's operations: their names, risk
// classes, descriptions and input schemas. The list is fixed here, in the
// adapter, so a calendar server or plugin can never add or reword a tool.
package calendar

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"falco/internal/pluginmeta"
	"falco/internal/toolpolicy"
)

// Operation names. They are also the tool names workers see (prefixed with the
// instance by workertools).
const (
	OpListCalendars = "list_calendars"
	OpListEvents    = "list_events"
	OpGetEvent      = "get_event"
	OpCreateEvent   = "create_event"
	OpUpdateEvent   = "update_event"
	OpDeleteEvent   = "delete_event"
	OpListChanges   = "list_changes"
)

// operation describes one calendar operation.
type operation struct {
	name  string
	class string // a pluginmeta.Class* value
	desc  string
	// props and required describe the input schema.
	props    map[string]any
	required []string
}

// Shared schema fragments, so every tool describes the same fields the same way.
var (
	// rangeTimeDesc describes times in search ranges, where a local time is
	// read as UTC (a range is only a filter, so slack is harmless).
	rangeTimeDesc = "Local time as YYYY-MM-DDTHH:MM:SS, UTC as YYYY-MM-DDTHH:MM:SSZ, " +
		"or an all-day date as YYYY-MM-DD. Times without an offset or Z are read as UTC in " +
		"search ranges, so add the user's UTC offset (for example +01:00) when it matters."
	// writeTimeDesc describes times on create_event and update_event, where
	// the instant must be unambiguous: an offset, a date, or a named zone.
	writeTimeDesc = "RFC 3339 with a UTC offset, for example 2026-12-22T10:00:00+04:00 or " +
		"2026-12-22T06:00:00Z, or an all-day date as YYYY-MM-DD. A local time without an " +
		"offset must come with the timezone parameter and is read in that zone; with neither " +
		"offset nor timezone the call is refused — a write never guesses a time zone."
	idProp   = map[string]any{"type": "string", "description": "Event id from list_events or get_event."}
	calProp  = map[string]any{"type": "string", "description": "Calendar id from list_calendars."}
	etagProp = map[string]any{"type": "string",
		"description": "Optional etag from get_event; the change is refused if the event changed since."}
	attendeesProp = map[string]any{"type": "array", "maxItems": MaxAttendees,
		"description": "People to invite. A person the user has not approved as a contact yet holds the action until the user approves them; a blocked contact stops it.",
		"items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"email"},
			"properties": map[string]any{
				"email": map[string]any{"type": "string", "description": "Email address."},
				"name":  map[string]any{"type": "string", "maxLength": maxAttendeeName},
			}}}
	eventProps = map[string]any{
		"title": map[string]any{"type": "string", "maxLength": MaxTitle},
		"start": map[string]any{"type": "string", "description": "Start. " + writeTimeDesc},
		"end":   map[string]any{"type": "string", "description": "End (exclusive for all-day). Same form as start."},
		"timezone": map[string]any{"type": "string",
			"description": "IANA zone such as Asia/Dubai. Required for local times without an offset, which are read in this zone; refused with times that carry Z or an offset and with all-day dates."},
		"location":    map[string]any{"type": "string", "maxLength": MaxLocation},
		"description": map[string]any{"type": "string", "maxLength": MaxDescription},
		"recurrence":  map[string]any{"type": "string", "description": "iCalendar RRULE value, e.g. FREQ=WEEKLY;BYDAY=MO."},
		"status":      map[string]any{"type": "string", "enum": []string{"confirmed", "tentative", "cancelled"}},
		"attendees":   attendeesProp,
	}
)

// operations is the full table, in the order tools are listed.
var operations = []operation{
	{name: OpListCalendars, class: pluginmeta.ClassRead,
		desc:  "List the calendars available in this account.",
		props: map[string]any{}},
	{name: OpListEvents, class: pluginmeta.ClassRead,
		desc: "List events in a time range. Recurring events appear once with their recurrence rule.",
		props: map[string]any{
			"calendar_id": calProp,
			"start":       map[string]any{"type": "string", "description": "Range start. " + rangeTimeDesc},
			"end":         map[string]any{"type": "string", "description": "Range end. Same form. At most 400 days after start."},
			"limit":       map[string]any{"type": "integer", "minimum": 1, "maximum": MaxListLimit},
		},
		required: []string{"calendar_id", "start", "end"}},
	{name: OpGetEvent, class: pluginmeta.ClassRead,
		desc:     "Get one event with its full details, etag and attendees with their replies (needs_action, accepted, declined, tentative).",
		props:    map[string]any{"id": idProp},
		required: []string{"id"}},
	{name: OpCreateEvent, class: pluginmeta.ClassWrite,
		desc: "Create an event. If you give attendees, invitations are sent for you once every attendee is an approved contact; " +
			"never email invitations yourself. The result says if the action is held waiting for approval.",
		props:    withProps(map[string]any{"calendar_id": calProp}, eventProps),
		required: []string{"calendar_id", "title", "start", "end"}},
	{name: OpUpdateEvent, class: pluginmeta.ClassWrite,
		desc: "Change fields of an existing event. Give only the fields to change; if start or end changes, give both. " +
			"Attendees, when given, replace the whole list and updated invitations are sent automatically; a new or unapproved attendee holds the action until the user approves them.",
		props: map[string]any{"id": idProp, "etag": etagProp,
			"changes": map[string]any{"type": "object", "properties": eventProps, "additionalProperties": false}},
		required: []string{"id", "changes"}},
	{name: OpDeleteEvent, class: pluginmeta.ClassDelete,
		desc:     "Permanently delete an event. Attendees are told it is cancelled.",
		props:    map[string]any{"id": idProp, "etag": etagProp},
		required: []string{"id"}},
	{name: OpListChanges, class: pluginmeta.ClassRead,
		desc: "List recent changes noticed in this calendar: events removed or changed elsewhere, attendees who accepted or declined, " +
			"and what happened to actions that were waiting for contact approval. Newest first.",
		props: map[string]any{"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": MaxListLimit}}},
}

// withProps merges two property maps into a new one.
func withProps(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// find returns the operation with the given name.
func find(name string) (operation, bool) {
	for _, op := range operations {
		if op.name == name {
			return op, true
		}
	}
	return operation{}, false
}

// Tools returns the tools an instance exposes at an access level. Unknown
// levels expose nothing. The instance name is added to each description so the
// model can choose between several calendars.
func Tools(instanceID, instanceName, level string) ([]toolpolicy.Tool, error) {
	var tools []toolpolicy.Tool
	for _, op := range operations {
		if !pluginmeta.AccessAllows(Adapter, level, op.class) {
			continue
		}
		schema := map[string]any{"type": "object", "properties": op.props, "additionalProperties": false}
		if len(op.required) > 0 {
			schema["required"] = op.required
		}
		def, err := json.Marshal(map[string]any{
			"name":         op.name,
			"description":  fmt.Sprintf("[Calendar %q] %s", instanceName, op.desc),
			"input_schema": schema,
		})
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(def)
		tools = append(tools, toolpolicy.Tool{ServerID: instanceID, Name: op.name,
			Version: "sha256:" + hex.EncodeToString(sum[:16]), Definition: def})
	}
	return tools, nil
}
