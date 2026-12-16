// This file holds reviewed packages in memory while the user decides. Nothing
// is written to disk: approving installs the package, and rejecting, waiting
// too long or restarting Falco discards it.
package pluginpkg

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

// ErrTooMany means too many packages are waiting for a decision.
var ErrTooMany = errors.New("plugin package: too many uploads are waiting; approve or reject one first")

// Staged is a reviewed package waiting for the user's decision.
type Staged struct {
	Package *Package
	Review  *Review
	Expires time.Time
}

// Staging keeps staged packages by an unguessable token.
type Staging struct {
	mu    sync.Mutex
	ttl   time.Duration
	max   int
	now   func() time.Time
	items map[string]*Staged
}

// NewStaging creates a store that keeps at most max packages for ttl each.
func NewStaging(ttl time.Duration, max int) *Staging {
	return &Staging{ttl: ttl, max: max, now: time.Now, items: map[string]*Staged{}}
}

// Put stores a package and returns its token and expiry.
func (s *Staging) Put(p *Package, r *Review) (string, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purge()
	if len(s.items) >= s.max {
		return "", time.Time{}, ErrTooMany
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	token := hex.EncodeToString(raw)
	exp := s.now().Add(s.ttl)
	s.items[token] = &Staged{Package: p, Review: r, Expires: exp}
	return token, exp, nil
}

// Take removes and returns a staged package, or false if the token is unknown
// or expired. A package can be taken once, so a decision cannot be replayed.
func (s *Staging) Take(token string) (*Staged, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purge()
	st, ok := s.items[token]
	delete(s.items, token)
	return st, ok
}

// Drop discards a staged package. Unknown tokens are ignored.
func (s *Staging) Drop(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, token)
}

// purge removes expired packages. The caller holds the lock.
func (s *Staging) purge() {
	for k, v := range s.items {
		if !v.Expires.After(s.now()) {
			delete(s.items, k)
		}
	}
}
