// This file tests exact tool approvals, revocation and concurrent policy access.
package toolpolicy

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// testTool returns a valid tool reference for policy tests.
func testTool(serverID, name, version, definition string) Tool {
	return Tool{
		ServerID:   serverID,
		Name:       name,
		Version:    version,
		Definition: json.RawMessage(definition),
	}
}

// TestDefaultDeny verifies that an unapproved discovered tool remains denied.
func TestDefaultDeny(t *testing.T) {
	var policy Policy
	tool := testTool("server-a", "lookup", "1", `{"inputSchema":{"type":"object"}}`)
	if policy.Authorize(tool) {
		t.Fatal("new tools must be denied until explicitly approved")
	}
}

// TestApprovalBindsExactIdentity verifies that no changed identity inherits approval.
func TestApprovalBindsExactIdentity(t *testing.T) {
	policy := &Policy{}
	approved := testTool("server-a", "lookup", "1", `{"description":"Find records","inputSchema":{"type":"object"}}`)
	if err := policy.Approve(approved); err != nil {
		t.Fatal(err)
	}
	if !policy.Authorize(approved) {
		t.Fatal("approved definition should be authorized")
	}
	changed := []Tool{
		testTool("server-b", approved.Name, approved.Version, string(approved.Definition)),
		testTool(approved.ServerID, "search", approved.Version, string(approved.Definition)),
		testTool(approved.ServerID, approved.Name, "2", string(approved.Definition)),
		testTool(approved.ServerID, approved.Name, approved.Version, `{"description":"Find records","inputSchema":{"type":"string"}}`),
	}
	for _, tool := range changed {
		if policy.Authorize(tool) {
			t.Fatalf("changed tool inherited approval: %#v", tool)
		}
	}
}

// TestRevocation verifies exact, per-tool and per-server approval removal.
func TestRevocation(t *testing.T) {
	policy := &Policy{}
	first := testTool("server-a", "lookup", "1", `{"inputSchema":{"type":"object"}}`)
	secondVersion := testTool("server-a", "lookup", "2", `{"inputSchema":{"type":"object"}}`)
	otherTool := testTool("server-a", "search", "1", `{"inputSchema":{"type":"object"}}`)
	otherServer := testTool("server-b", "lookup", "1", `{"inputSchema":{"type":"object"}}`)
	for _, tool := range []Tool{first, secondVersion, otherTool, otherServer} {
		if err := policy.Approve(tool); err != nil {
			t.Fatal(err)
		}
	}

	if !policy.Revoke(first) || policy.Authorize(first) {
		t.Fatal("exact revocation did not remove the approval")
	}
	if count := policy.RevokeTool("server-a", "lookup"); count != 1 {
		t.Fatalf("RevokeTool removed %d approvals, want 1", count)
	}
	if policy.Authorize(secondVersion) || !policy.Authorize(otherTool) || !policy.Authorize(otherServer) {
		t.Fatal("tool revocation affected the wrong approvals")
	}
	if count := policy.RevokeServer("server-a"); count != 1 {
		t.Fatalf("RevokeServer removed %d approvals, want 1", count)
	}
	if policy.Authorize(otherTool) || !policy.Authorize(otherServer) {
		t.Fatal("server revocation affected the wrong approvals")
	}
}

// TestInvalidReferencesFailClosed verifies malformed or incomplete references are denied.
func TestInvalidReferencesFailClosed(t *testing.T) {
	policy := &Policy{}
	valid := testTool("server-a", "lookup", "1", `{"inputSchema":{"type":"object"}}`)
	invalid := []Tool{
		testTool("", valid.Name, valid.Version, string(valid.Definition)),
		testTool(valid.ServerID, " ", valid.Version, string(valid.Definition)),
		testTool(valid.ServerID, valid.Name, valid.Version, ""),
		testTool(valid.ServerID, valid.Name, valid.Version, `{"inputSchema":`),
		testTool(valid.ServerID, valid.Name, valid.Version, `[]`),
	}
	for _, tool := range invalid {
		if err := policy.Approve(tool); err != ErrInvalidTool {
			t.Fatalf("Approve(%#v) error = %v, want ErrInvalidTool", tool, err)
		}
		if policy.Authorize(tool) {
			t.Fatalf("invalid reference was authorized: %#v", tool)
		}
		if policy.Revoke(tool) {
			t.Fatalf("invalid reference revoked an approval: %#v", tool)
		}
	}
}

// TestInputBoundaries checks exact byte limits and rejects malformed external references.
func TestInputBoundaries(t *testing.T) {
	policy := &Policy{}
	prefix, suffix := `{"x":"`, `"}`
	definition := prefix + strings.Repeat("x", MaxDefinitionBytes-len(prefix)-len(suffix)) + suffix
	if len(definition) != MaxDefinitionBytes {
		t.Fatalf("definition size = %d, want %d", len(definition), MaxDefinitionBytes)
	}
	valid := testTool(
		strings.Repeat("s", MaxIdentifierBytes),
		strings.Repeat("n", MaxIdentifierBytes),
		strings.Repeat("v", MaxIdentifierBytes),
		definition,
	)
	if err := policy.Approve(valid); err != nil {
		t.Fatalf("exact limits should be accepted: %v", err)
	}
	if !policy.Authorize(valid) {
		t.Fatal("reference at exact limits was not authorized")
	}

	tooLong := []Tool{
		testTool(strings.Repeat("s", MaxIdentifierBytes+1), valid.Name, valid.Version, definition),
		testTool(valid.ServerID, strings.Repeat("n", MaxIdentifierBytes+1), valid.Version, definition),
		testTool(valid.ServerID, valid.Name, strings.Repeat("v", MaxIdentifierBytes+1), definition),
		testTool(valid.ServerID, valid.Name, valid.Version, definition+" "),
	}
	for i, tool := range tooLong {
		if err := policy.Approve(tool); err != ErrInvalidTool {
			t.Errorf("oversized reference %d error = %v, want ErrInvalidTool", i, err)
		}
		if policy.Authorize(tool) {
			t.Errorf("oversized reference %d was authorized", i)
		}
	}

	invalidIdentifiers := []Tool{
		testTool("server\x00id", valid.Name, valid.Version, `{"x":true}`),
		testTool(valid.ServerID, "tool\x00name", valid.Version, `{"x":true}`),
		testTool(valid.ServerID, valid.Name, "version\x00", `{"x":true}`),
		testTool(string([]byte{0xff}), valid.Name, valid.Version, `{"x":true}`),
		testTool(valid.ServerID, string([]byte{0xff}), valid.Version, `{"x":true}`),
		testTool(valid.ServerID, valid.Name, string([]byte{0xff}), `{"x":true}`),
	}
	for i, tool := range invalidIdentifiers {
		if err := policy.Approve(tool); err != ErrInvalidTool {
			t.Errorf("invalid identifier %d error = %v, want ErrInvalidTool", i, err)
		}
		if policy.Authorize(tool) {
			t.Errorf("invalid identifier %d was authorized", i)
		}
	}

	invalidUTF8Definition := testTool(
		"server-a",
		"lookup",
		"1",
		string([]byte{'{', '"', 'x', '"', ':', '"', 0xff, '"', '}'}),
	)
	if err := policy.Approve(invalidUTF8Definition); err != ErrInvalidTool {
		t.Fatalf("invalid UTF-8 definition error = %v, want ErrInvalidTool", err)
	}
	if policy.Authorize(invalidUTF8Definition) {
		t.Fatal("invalid UTF-8 definition was authorized")
	}
	invalidWhitespaceDefinition := testTool("server-a", "lookup", "1", "\u00a0"+`{"x":true}`)
	if err := policy.Approve(invalidWhitespaceDefinition); err != ErrInvalidTool {
		t.Fatalf("non-JSON whitespace definition error = %v, want ErrInvalidTool", err)
	}
	if policy.Authorize(invalidWhitespaceDefinition) {
		t.Fatal("definition with non-JSON whitespace was authorized")
	}
}

// TestApprovalLimit verifies the maximum approval count and slot reuse after revocation.
func TestApprovalLimit(t *testing.T) {
	policy := &Policy{}
	tools := make([]Tool, MaxApprovals)
	for i := range tools {
		tools[i] = testTool("server-a", fmt.Sprintf("tool-%d", i), "1", `{"x":true}`)
		if err := policy.Approve(tools[i]); err != nil {
			t.Fatalf("approval %d: %v", i, err)
		}
	}
	if err := policy.Approve(tools[0]); err != nil {
		t.Fatalf("re-approving an existing tool should be idempotent: %v", err)
	}

	extra := testTool("server-a", "one-too-many", "1", `{"x":true}`)
	if err := policy.Approve(extra); err != ErrApprovalLimit {
		t.Fatalf("approval beyond limit error = %v, want ErrApprovalLimit", err)
	}
	if policy.Authorize(extra) {
		t.Fatal("approval rejected by the limit was authorized")
	}
	if !policy.Revoke(tools[0]) {
		t.Fatal("could not revoke an approval to make room")
	}
	if err := policy.Approve(extra); err != nil {
		t.Fatalf("approval after revocation should fit: %v", err)
	}
}

// TestConcurrentApprovalLimit ensures concurrent requests cannot exceed the retention bound.
func TestConcurrentApprovalLimit(t *testing.T) {
	policy := &Policy{}
	const attempts = MaxApprovals + 16
	errs := make(chan error, attempts)
	var workers sync.WaitGroup
	for i := 0; i < attempts; i++ {
		workers.Add(1)
		go func(i int) {
			defer workers.Done()
			tool := testTool("server-a", fmt.Sprintf("parallel-%d", i), "1", `{"x":true}`)
			errs <- policy.Approve(tool)
		}(i)
	}
	workers.Wait()
	close(errs)
	approved, denied := 0, 0
	for err := range errs {
		switch err {
		case nil:
			approved++
		case ErrApprovalLimit:
			denied++
		default:
			t.Fatalf("unexpected approval error: %v", err)
		}
	}
	if approved != MaxApprovals || denied != attempts-MaxApprovals {
		t.Fatalf("approved %d and denied %d, want %d and %d", approved, denied, MaxApprovals, attempts-MaxApprovals)
	}
}

// TestConcurrentAccess verifies approvals and revocations are safe under concurrent use.
func TestConcurrentAccess(t *testing.T) {
	policy := &Policy{}
	tool := testTool("server-a", "lookup", "1", `{"inputSchema":{"type":"object"}}`)
	var workers sync.WaitGroup
	for i := 0; i < 16; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for j := 0; j < 100; j++ {
				if err := policy.Approve(tool); err != nil {
					t.Errorf("Approve: %v", err)
					return
				}
				policy.Authorize(tool)
				policy.Revoke(tool)
				policy.RevokeTool(tool.ServerID, tool.Name)
			}
		}()
	}
	workers.Wait()
	if err := policy.Approve(tool); err != nil {
		t.Fatal(err)
	}
	if !policy.Authorize(tool) {
		t.Fatal("approval after concurrent access was not retained")
	}
}
