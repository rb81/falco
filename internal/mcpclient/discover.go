// This file discovers tools on an MCP server, validates them and records them
// in the default-deny tool policy.
package mcpclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"unicode/utf8"

	"falco/internal/toolpolicy"
)

const (
	maxNameLen        = 128
	maxDescriptionLen = 4 << 10
	maxSchemaBytes    = 32 << 10
	maxSchemaDepth    = 32
)

var toolNameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// DiscoverResult describes one discovery run.
type DiscoverResult struct {
	// Tools are the stored tools after recording, including approval state.
	Tools []toolpolicy.StoredTool
	// Rejected lists tools skipped because they failed validation.
	Rejected []Rejection
	// ProtocolVersion is the MCP version used with the server.
	ProtocolVersion string
}

// Rejection names a tool that was skipped and why.
type Rejection struct {
	Name   string
	Reason string
}

// rawTool is the neutral tool shape the plugin returns.
type rawTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type listOutput struct {
	Tools           []rawTool `json:"tools"`
	ProtocolVersion string    `json:"protocol_version"`
}

// definition is the canonical form that is stored and approved.
type definition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// Discover lists the server's tools and records them. New or changed tools are
// denied until a user approves them; tools the server no longer lists are
// removed. A partial or invalid list is never recorded.
func (c *Client) Discover(ctx context.Context, instanceID string) (DiscoverResult, error) {
	out, err := c.invoke(ctx, instanceID, "list_tools",
		map[string]any{"max_pages": maxPages, "max_tools": maxTools}, c.opts.ListTimeout)
	if err != nil {
		return DiscoverResult{}, err
	}
	var list listOutput
	if err := decodeStrict(out, &list); err != nil {
		return DiscoverResult{}, err
	}
	if len(list.Tools) > maxTools {
		return DiscoverResult{}, fmt.Errorf("%w: too many tools", ErrMalformed)
	}
	res := DiscoverResult{ProtocolVersion: list.ProtocolVersion}
	seen := map[string]bool{}
	var tools []toolpolicy.Tool
	for _, t := range list.Tools {
		if seen[t.Name] {
			return DiscoverResult{}, fmt.Errorf("%w: duplicate tool name", ErrMalformed)
		}
		seen[t.Name] = true
		tool, reason := buildTool(instanceID, t)
		if reason != "" {
			res.Rejected = append(res.Rejected, Rejection{Name: safeName(t.Name), Reason: reason})
			continue
		}
		tools = append(tools, tool)
	}
	if err := c.policy.RecordDiscovered(ctx, instanceID, tools); err != nil {
		return DiscoverResult{}, err
	}
	res.Tools, err = c.policy.List(ctx, instanceID)
	return res, err
}

// safeName returns a name that is safe to show in messages.
func safeName(n string) string {
	if toolNameRE.MatchString(n) {
		return n
	}
	return "(invalid name)"
}

// buildTool validates one raw tool and builds its policy record. A non-empty
// reason means the tool must be skipped.
func buildTool(serverID string, t rawTool) (toolpolicy.Tool, string) {
	if !toolNameRE.MatchString(t.Name) {
		return toolpolicy.Tool{}, "invalid tool name"
	}
	if len(t.Description) > maxDescriptionLen || !utf8.ValidString(t.Description) {
		return toolpolicy.Tool{}, "description too long or not UTF-8"
	}
	schema, err := canonicalSchema(t.InputSchema)
	if err != nil {
		return toolpolicy.Tool{}, "invalid input schema: " + err.Error()
	}
	def, err := json.Marshal(definition{Name: t.Name, Description: t.Description, InputSchema: schema})
	if err != nil || len(def) > toolpolicy.MaxDefinitionBytes {
		return toolpolicy.Tool{}, "definition too large"
	}
	sum := sha256.Sum256(def)
	return toolpolicy.Tool{ServerID: serverID, Name: t.Name,
		Version: "sha256:" + hex.EncodeToString(sum[:16]), Definition: def}, ""
}

// canonicalSchema checks that the schema is a bounded JSON object and returns
// it with sorted keys so equal schemas always produce equal bytes.
func canonicalSchema(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 || len(raw) > maxSchemaBytes {
		return nil, fmt.Errorf("missing or larger than %d bytes", maxSchemaBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("not JSON")
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("not an object")
	}
	if depth(obj) > maxSchemaDepth {
		return nil, fmt.Errorf("nested deeper than %d", maxSchemaDepth)
	}
	return json.Marshal(obj)
}

// depth returns the nesting depth of a decoded JSON value.
func depth(v any) int {
	max := 0
	switch x := v.(type) {
	case map[string]any:
		for _, e := range x {
			if d := depth(e); d > max {
				max = d
			}
		}
	case []any:
		for _, e := range x {
			if d := depth(e); d > max {
				max = d
			}
		}
	default:
		return 0
	}
	return max + 1
}
