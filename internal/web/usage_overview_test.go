// Tests for the Usage tab endpoints: pricing, the empty state and places.
package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"falco/internal/inference"
	"falco/internal/usage"

	_ "modernc.org/sqlite"
)

// TestPriceModelsLeavesUnknownUnpriced checks that only models with a known
// price add to the total, so an unknown model never shows as free.
func TestPriceModelsLeavesUnknownUnpriced(t *testing.T) {
	list := []inference.Model{{ID: "vendor/cheap", PromptPrice: 1e-6, CompletionPrice: 2e-6}}
	models, total, priced := priceModels([]usage.ModelUse{
		{Model: "vendor/cheap", Calls: 1, Input: 1000000, Output: 1000000},
		{Model: "mystery", Calls: 1, Input: 5, Output: 5},
	}, nil, list)
	if !priced || total < 2.99 || total > 3.01 {
		t.Fatalf("total = %v priced = %v", total, priced)
	}
	if models[0].Cost == nil || models[1].Cost != nil {
		t.Fatalf("costs = %+v", models)
	}
	if _, _, priced := priceModels(nil, nil, list); priced {
		t.Fatal("nothing to price must not report a cost")
	}
}

// TestUsageOverviewEndpoint checks the empty reply without a ledger and the
// totals with one.
func TestUsageOverviewEndpoint(t *testing.T) {
	var s Server
	rec := httptest.NewRecorder()
	s.usageOverview(rec, httptest.NewRequest(http.MethodGet, "/api/usage", nil))
	var empty struct {
		Workers []any    `json:"workers"`
		Total   *float64 `json:"total_cost_usd"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &empty); err != nil || rec.Code != 200 || empty.Workers == nil || empty.Total != nil {
		t.Fatalf("empty reply: %d %s", rec.Code, rec.Body)
	}

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE conversation_turns (id INTEGER PRIMARY KEY, kind TEXT)`,
		`CREATE TABLE workers (queue_order INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT, goal TEXT, status TEXT)`,
		`CREATE TABLE worker_call_logs (id INTEGER PRIMARY KEY, worker_id TEXT, kind TEXT)`,
		`INSERT INTO conversation_turns(kind) VALUES ('call')`,
		`INSERT INTO workers(id, goal, status) VALUES ('w1', 'look up', 'completed')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st, err := usage.New(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Record(context.Background(), "c", "", "m", 10, 5)
	_ = st.Record(context.Background(), "c", "w1", "m", 7, 3)
	s.d.Usage = st
	rec = httptest.NewRecorder()
	s.usageOverview(rec, httptest.NewRequest(http.MethodGet, "/api/usage", nil))
	var got struct {
		Agent   partyUsage       `json:"agent"`
		Workers []workerUsageRow `json:"workers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Agent.Input != 10 || got.Agent.ToolCalls != 1 || len(got.Workers) != 1 || got.Workers[0].Goal != "look up" || got.Workers[0].Output != 3 {
		t.Fatalf("reply: %s", rec.Body)
	}
}

// TestPlacesEndpoint checks that the bundled list is served.
func TestPlacesEndpoint(t *testing.T) {
	rec := httptest.NewRecorder()
	(&Server{}).places(rec, httptest.NewRequest(http.MethodGet, "/api/places", nil))
	var got struct {
		Places []string `json:"places"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Places) < 100 {
		t.Fatalf("reply: %d %.80s", rec.Code, rec.Body)
	}
}
