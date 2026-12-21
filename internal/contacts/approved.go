// This file lets other modules learn when an address becomes approved, so work
// that was held for the user's approval (such as a calendar invitation) can
// continue. Listeners are kept per database, because several Store values may
// wrap the same database and an approval through any of them must be seen.
package contacts

import (
	"database/sql"
	"sync"
)

// ApprovedFunc is called after an address has been approved and saved.
type ApprovedFunc func(identifierType, identifier string)

// hub holds the listeners of one database.
type hub struct {
	mu  sync.Mutex
	fns []ApprovedFunc
}

// hubs maps each database to its hub.
var hubs sync.Map // *sql.DB -> *hub

// hubFor returns the hub of a database, creating it on first use.
func hubFor(db *sql.DB) *hub {
	h, _ := hubs.LoadOrStore(db, &hub{})
	return h.(*hub)
}

// OnApproved registers fn to run after any address in this database becomes
// approved. fn runs on its own goroutine, so it never blocks the approval and
// may call back into the contact book.
func (s *Store) OnApproved(fn ApprovedFunc) {
	h := hubFor(s.db)
	h.mu.Lock()
	h.fns = append(h.fns, fn)
	h.mu.Unlock()
}

// notifyApproved tells the listeners about an approved address. Call it only
// after the change is committed.
func (s *Store) notifyApproved(typ, ident string) {
	h := hubFor(s.db)
	h.mu.Lock()
	fns := append([]ApprovedFunc(nil), h.fns...)
	h.mu.Unlock()
	for _, fn := range fns {
		go fn(typ, ident)
	}
}
