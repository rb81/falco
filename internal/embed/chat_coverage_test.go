// These tests check truthful coverage during failures and retries.
package embed

import (
	"context"
	"testing"

	"falco/internal/inbox"
)

// TestChatCoverageStates reports missing source text and failed vectors until
// both indexing stages have successfully completed.
func TestChatCoverageStates(t *testing.T) {
	ctx := context.Background()
	s, _, engine := fixture(t)
	chat, err := inbox.CreateConversation(ctx, s.db)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.db.Exec(`INSERT INTO conversation_turns(conversation_id,kind,content,created_at) VALUES(?,'user',?,'d')`, chat, string([]byte{0xff}))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := inbox.IndexChatsBatch(ctx, s.db); err != nil {
		t.Fatal(err)
	}
	if st := s.MeaningStatus(ctx); st.State != MeaningBuilding || st.Failed != 1 {
		t.Fatalf("source failure: %+v", st)
	}
	if _, err := s.db.Exec(`UPDATE conversation_turns SET content='reject me' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if st := s.MeaningStatus(ctx); st.State != MeaningBuilding || st.Pending == 0 {
		t.Fatalf("source pending: %+v", st)
	}
	if _, err := inbox.IndexChatsBatch(ctx, s.db); err != nil {
		t.Fatal(err)
	}
	engine.rejected = "reject"
	drain(t, s)
	if st := s.MeaningStatus(ctx); st.State != MeaningBuilding || st.Failed != 1 {
		t.Fatalf("vector failure: %+v", st)
	}
	engine.rejected = ""
	if err := s.RetryFailed(ctx); err != nil {
		t.Fatal(err)
	}
	drain(t, s)
	if st := s.MeaningStatus(ctx); st.State != MeaningReady {
		t.Fatalf("recovered coverage: %+v", st)
	}
	if _, err := s.db.Exec(`UPDATE embed_settings SET provider='inference',provider_instance='test',provider_model='model',provider_dims=2,provider_consent='old',provider_consent_at=1`); err != nil {
		t.Fatal(err)
	}
	if st := s.MeaningStatus(ctx); st.State != MeaningUnavailable {
		t.Fatalf("old consent: %+v", st)
	}
}
