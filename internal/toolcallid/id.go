// Package toolcallid validates provider IDs and creates stable local IDs for legacy calls.
// See docs/tool-call-ids.md.
package toolcallid

import (
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrCollision reports a tool-call ID that would identify more than one call.
var ErrCollision = errors.New("tool-call ID collision")

// Valid reports whether an opaque tool-call ID can be safely stored and replayed.
func Valid(id string) bool {
	if id == "" || len(id) > 256 || !utf8.ValidString(id) || strings.TrimSpace(id) == "" {
		return false
	}
	for _, character := range id {
		if unicode.IsControl(character) {
			return false
		}
	}
	return true
}

// ConversationFallback makes a legacy call ID unique to its durable transcript turn.
func ConversationFallback(turnID int64) string {
	return "falco-turn-" + strconv.FormatInt(turnID, 10)
}

// UniqueConversationFallback adds a stable suffix when a provider ID uses the fallback value.
func UniqueConversationFallback(turnID int64, used map[string]struct{}) string {
	return uniqueFallback(ConversationFallback(turnID), used)
}

// WorkerFallback makes a legacy worker call ID unique to its position in that run.
func WorkerFallback(callNumber int) string {
	return "falco-worker-call-" + strconv.Itoa(callNumber)
}

// UniqueWorkerFallback adds a stable suffix when a provider ID uses the fallback value.
func UniqueWorkerFallback(callNumber int, used map[string]struct{}) string {
	return uniqueFallback(WorkerFallback(callNumber), used)
}

// uniqueFallback preserves the familiar fallback unless it collides with an ID already in use.
func uniqueFallback(base string, used map[string]struct{}) string {
	if _, exists := used[base]; !exists {
		return base
	}
	for suffix := 1; ; suffix++ {
		candidate := base + "-local-" + strconv.Itoa(suffix)
		if _, exists := used[candidate]; !exists {
			return candidate
		}
	}
}
