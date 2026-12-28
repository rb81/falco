// Tests for the Usage tab endpoints: pricing, the empty state and places.
package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"falco/internal/inference"
	"falco/internal/redact"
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
	red, err := redact.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	s.d.Usage = st
	s.d.Redactor = func() *redact.Redactor { return red }
	rec = httptest.NewRecorder()
	s.usageOverview(rec, httptest.NewRequest(http.MethodGet, "/api/usage", nil))
	var got struct {
		Agent   partyUsage        `json:"agent"`
		Workers []workerUsageRow  `json:"workers"`
		Daily   usage.DailyWindow `json:"daily"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Agent.Input != 10 || got.Agent.ToolCalls != 1 || len(got.Workers) != 1 || got.Workers[0].Goal != "look up" || got.Workers[0].Output != 3 {
		t.Fatalf("reply: %s", rec.Body)
	}
	// Both calls landed today, so the chart window is that one day.
	today := time.Now().UTC().Format("2006-01-02")
	if got.Daily.Start != today || got.Daily.End != today || len(got.Daily.Days) != 1 || got.Daily.Days[0].Calls != 2 {
		t.Fatalf("daily window: %s", rec.Body)
	}
}

// TestUsageOverviewRedactsWorkerGoal checks that a worker goal quoting a known
// secret never reaches the reply in clear text, and that a missing redactor
// withholds the goal instead of showing it raw.
func TestUsageOverviewRedactsWorkerGoal(t *testing.T) {
	newServer := func(t *testing.T, red *redact.Redactor) *Server {
		t.Helper()
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = db.Close() })
		for _, q := range []string{
			`CREATE TABLE conversation_turns (id INTEGER PRIMARY KEY, kind TEXT)`,
			`CREATE TABLE workers (queue_order INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT, goal TEXT, status TEXT)`,
			`CREATE TABLE worker_call_logs (id INTEGER PRIMARY KEY, worker_id TEXT, kind TEXT)`,
			`INSERT INTO workers(id, goal, status) VALUES ('w1', 'mail the hunter2 password', 'completed')`,
		} {
			if _, err := db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		st, err := usage.New(context.Background(), db)
		if err != nil {
			t.Fatal(err)
		}
		_ = st.Record(context.Background(), "c", "w1", "m", 7, 3)
		s := &Server{d: Deps{Usage: st}}
		s.d.Redactor = func() *redact.Redactor { return red }
		return s
	}
	goalOf := func(t *testing.T, s *Server) string {
		t.Helper()
		rec := httptest.NewRecorder()
		s.usageOverview(rec, httptest.NewRequest(http.MethodGet, "/api/usage", nil))
		var got struct {
			Workers []workerUsageRow `json:"workers"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Workers) != 1 {
			t.Fatalf("reply: %d %s", rec.Code, rec.Body)
		}
		return got.Workers[0].Goal
	}

	red, err := redact.New([]string{"hunter2"})
	if err != nil {
		t.Fatal(err)
	}
	if goal := goalOf(t, newServer(t, red)); strings.Contains(goal, "hunter2") || !strings.Contains(goal, redact.Marker) {
		t.Fatalf("secret goal not redacted: %q", goal)
	}
	if goal := goalOf(t, newServer(t, nil)); goal != withheld {
		t.Fatalf("goal without a redactor must be withheld, got %q", goal)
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
