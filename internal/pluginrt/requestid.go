// This file manages cryptographically random 128-bit request correlation IDs.
package pluginrt

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

const (
	requestIDBytes   = 16 // 128 bits
	maxActiveEntries = 4096
)

type requestState int

const (
	requestLive requestState = iota
	requestAnswered
)

type requestRecord struct {
	pluginID   string
	instanceID string
	operation  string
	expiresAt  time.Time
	state      requestState
}

// RequestRegistry tracks live, unanswered plugin calls by 128-bit random ID.
// It rejects unknown, expired, reused, or mismatched-plugin/instance completions.
type RequestRegistry struct {
	mu      sync.Mutex
	now     func() time.Time
	records map[string]*requestRecord
}

// NewRequestRegistry constructs an empty correlation registry.
func NewRequestRegistry() *RequestRegistry {
	return &RequestRegistry{
		now:     time.Now,
		records: make(map[string]*requestRecord),
	}
}

// Register allocates a fresh 128-bit request ID bound to one plugin, instance and operation.
func (r *RequestRegistry) Register(pluginID, instanceID, operation string, ttl time.Duration) (string, error) {
	if r == nil || pluginID == "" || operation == "" || ttl <= 0 {
		return "", ErrInvalidCall
	}
	raw := make([]byte, requestIDBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw)

	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneExpiredLocked(now)
	if len(r.records) >= maxActiveEntries {
		return "", ErrHelperLimit
	}
	r.records[id] = &requestRecord{
		pluginID:   pluginID,
		instanceID: instanceID,
		operation:  operation,
		expiresAt:  now.Add(ttl),
		state:      requestLive,
	}
	return id, nil
}

// Complete verifies that id is live, unexpired, unanswered and matches the caller's identity,
// then marks it answered so any replay is rejected.
func (r *RequestRegistry) Complete(id, pluginID, instanceID, operation string) error {
	if r == nil || !validRequestID(id) {
		return ErrRequestID
	}
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.records[id]
	if !ok {
		return ErrRequestID
	}
	if rec.state != requestLive || !now.Before(rec.expiresAt) {
		return ErrRequestID
	}
	if rec.pluginID != pluginID || rec.instanceID != instanceID || rec.operation != operation {
		return ErrRequestID
	}
	rec.state = requestAnswered
	return nil
}

// Cancel marks a live request ID closed when an invocation aborts before completing.
func (r *RequestRegistry) Cancel(id string) {
	if r == nil || !validRequestID(id) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec, ok := r.records[id]; ok {
		rec.state = requestAnswered
	}
}

func (r *RequestRegistry) pruneExpiredLocked(now time.Time) {
	for id, rec := range r.records {
		if !now.Before(rec.expiresAt) || (rec.state == requestAnswered && len(r.records) >= maxActiveEntries/2) {
			delete(r.records, id)
		}
	}
}

func validRequestID(id string) bool {
	if len(id) != requestIDBytes*2 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}
