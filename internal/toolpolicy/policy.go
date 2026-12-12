// Package toolpolicy stores explicit approvals for exact external tool definitions.
package toolpolicy

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	// MaxIdentifierBytes bounds the UTF-8 byte length of each server, name and version identifier.
	MaxIdentifierBytes = 256
	// MaxDefinitionBytes bounds definition bytes accepted for policy checks.
	MaxDefinitionBytes = 64 << 10
	// MaxApprovals bounds the number of distinct approvals one policy retains.
	MaxApprovals = 4096
)

var (
	// ErrInvalidTool reports an invalid identifier or definition, including exceeded input limits.
	ErrInvalidTool = errors.New("toolpolicy: invalid tool identity or definition")
	// ErrApprovalLimit reports that the policy already retains its maximum number of approvals.
	ErrApprovalLimit = errors.New("toolpolicy: approval limit reached")
)

// Tool identifies one externally provided tool version and its complete definition.
type Tool struct {
	// ServerID is the stable identity assigned to the server by the caller.
	ServerID string
	// Name is the exact, case-sensitive tool name supplied by the server.
	Name string
	// Version is the version string relevant to this tool definition.
	Version string
	// Definition is the complete JSON object whose approval is being requested.
	Definition json.RawMessage
}

// Policy stores only explicit approvals; its zero value denies every tool.
// A Policy must not be copied after first use.
type Policy struct {
	mu       sync.RWMutex
	approved map[approvalKey]struct{}
}

// approvalKey binds an approval to an exact server, name, version and definition.
type approvalKey struct {
	serverID   string
	name       string
	version    string
	definition [32]byte
}

// Approve grants permission for exactly the supplied tool identity and definition.
// It returns ErrInvalidTool for invalid input and ErrApprovalLimit when the policy is full.
func (p *Policy) Approve(tool Tool) error {
	if p == nil {
		return ErrInvalidTool
	}
	key, err := keyFor(tool)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, exists := p.approved[key]; exists {
		return nil
	}
	if len(p.approved) >= MaxApprovals {
		return ErrApprovalLimit
	}
	if p.approved == nil {
		p.approved = make(map[approvalKey]struct{})
	}
	p.approved[key] = struct{}{}
	return nil
}

// Authorize reports whether this exact tool definition has an explicit approval at check time.
// The result is a point-in-time decision; callers must coordinate dispatch with revocation.
func (p *Policy) Authorize(tool Tool) bool {
	if p == nil {
		return false
	}
	key, err := keyFor(tool)
	if err != nil {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	_, ok := p.approved[key]
	return ok
}

// Revoke removes the approval for exactly the supplied tool identity and definition.
func (p *Policy) Revoke(tool Tool) bool {
	if p == nil {
		return false
	}
	key, err := keyFor(tool)
	if err != nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.approved[key]; !ok {
		return false
	}
	delete(p.approved, key)
	return true
}

// RevokeTool removes approvals for every version and definition of one named server tool.
func (p *Policy) RevokeTool(serverID, name string) int {
	if p == nil || !validIdentifier(serverID, true) || !validIdentifier(name, true) {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	removed := 0
	for key := range p.approved {
		if key.serverID == serverID && key.name == name {
			delete(p.approved, key)
			removed++
		}
	}
	return removed
}

// RevokeServer removes every approval associated with one stable server identity.
func (p *Policy) RevokeServer(serverID string) int {
	if p == nil || !validIdentifier(serverID, true) {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	removed := 0
	for key := range p.approved {
		if key.serverID == serverID {
			delete(p.approved, key)
			removed++
		}
	}
	return removed
}

// keyFor validates a tool reference and creates the exact key used for policy decisions.
func keyFor(tool Tool) (approvalKey, error) {
	definition := bytes.Trim(tool.Definition, " \t\r\n")
	if !validIdentifier(tool.ServerID, true) ||
		!validIdentifier(tool.Name, true) ||
		!validIdentifier(tool.Version, false) ||
		len(tool.Definition) > MaxDefinitionBytes ||
		!utf8.Valid(tool.Definition) ||
		len(definition) == 0 ||
		definition[0] != '{' ||
		!json.Valid(tool.Definition) {
		return approvalKey{}, ErrInvalidTool
	}
	return approvalKey{
		serverID:   strings.Clone(tool.ServerID),
		name:       strings.Clone(tool.Name),
		version:    strings.Clone(tool.Version),
		definition: sha256.Sum256(tool.Definition),
	}, nil
}

// validIdentifier enforces bounded, unambiguous UTF-8 identifiers without changing their value.
func validIdentifier(value string, required bool) bool {
	if len(value) > MaxIdentifierBytes || !utf8.ValidString(value) ||
		strings.IndexByte(value, 0) >= 0 || value != strings.TrimSpace(value) {
		return false
	}
	return !required || value != ""
}
