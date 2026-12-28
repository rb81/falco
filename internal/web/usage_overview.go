// This file serves the Usage tab of the settings: tokens, estimated cost and
// tool calls for the agent and for each worker. It reuses the pricing used by
// the chat screen, so figures are estimates from the reference model list.
package web

import (
	"net/http"

	"falco/internal/inference"
	"falco/internal/nowctx"
	"falco/internal/usage"
)

// priceModels prices each model's totals and sums the ones that could be
// priced. priced is false when no model had a known price.
func priceModels(uses []usage.ModelUse, own, list []inference.Model) (models []usageModel, total float64, priced bool) {
	models = make([]usageModel, 0, len(uses))
	for _, u := range uses {
		m := usageModel{info: describe(own, list, u.Model), Calls: u.Calls, Input: u.Input, Output: u.Output}
		if m.Matched && (m.InputPerM > 0 || m.OutputPerM > 0) {
			c := (float64(u.Input)*m.InputPerM + float64(u.Output)*m.OutputPerM) / 1e6
			m.Cost = &c
			total += c
			priced = true
		}
		models = append(models, m)
	}
	return models, total, priced
}

// partyUsage is one actor's priced use. CostUSD is null when nothing was priced.
type partyUsage struct {
	Models    []usageModel `json:"models"`
	Calls     int64        `json:"calls"`
	Input     int64        `json:"input_tokens"`
	Output    int64        `json:"output_tokens"`
	ToolCalls int64        `json:"tool_calls"`
	CostUSD   *float64     `json:"cost_usd"`
}

// workerUsageRow is a worker's priced use with its goal and status.
type workerUsageRow struct {
	ID     string `json:"id"`
	Goal   string `json:"goal"`
	Status string `json:"status"`
	partyUsage
}

// priceParty prices one actor and adds up its calls and tokens.
func priceParty(p usage.Party, own, list []inference.Model) partyUsage {
	models, total, priced := priceModels(p.Models, own, list)
	out := partyUsage{Models: models, ToolCalls: p.ToolCalls}
	for _, m := range p.Models {
		out.Calls += m.Calls
		out.Input += m.Input
		out.Output += m.Output
	}
	if priced {
		out.CostUSD = &total
	}
	return out
}

// usageOverview answers GET /api/usage with the agent's and workers' use and
// the per-day totals of the chart window for the usage chart.
func (s *Server) usageOverview(w http.ResponseWriter, r *http.Request) {
	out := struct {
		Agent        partyUsage        `json:"agent"`
		Workers      []workerUsageRow  `json:"workers"`
		WorkersTotal int               `json:"workers_total"`
		TotalCostUSD *float64          `json:"total_cost_usd"`
		Daily        usage.DailyWindow `json:"daily"`
	}{Agent: partyUsage{Models: []usageModel{}}, Workers: []workerUsageRow{}, Daily: usage.DailyWindow{Days: []usage.DayUse{}}}
	if s.d.Usage == nil {
		s.json(w, http.StatusOK, out)
		return
	}
	ov, err := s.d.Usage.Overview(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read usage")
		return
	}
	daily, err := s.d.Usage.Daily(r.Context(), 30)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read daily usage")
		return
	}
	out.Daily = daily
	list, _ := s.catalogList(r.Context())
	own := s.allProviderModels(r.Context())
	out.Agent = priceParty(ov.Agent, own, list)
	out.WorkersTotal = ov.WorkersTotal
	var total float64
	priced := out.Agent.CostUSD != nil
	if priced {
		total = *out.Agent.CostUSD
	}
	for _, wk := range ov.Workers {
		// The goal is agent-written text, so it is redacted like every other
		// worker text the API returns.
		row := workerUsageRow{ID: wk.ID, Goal: s.redact(wk.Goal), Status: wk.Status, partyUsage: priceParty(wk.Party, own, list)}
		if row.CostUSD != nil {
			total += *row.CostUSD
			priced = true
		}
		out.Workers = append(out.Workers, row)
	}
	if priced {
		out.TotalCostUSD = &total
	}
	s.json(w, http.StatusOK, out)
}

// places answers GET /api/places with the bundled list of suggested locations.
func (s *Server) places(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusOK, map[string]any{"places": nowctx.Places()})
}
