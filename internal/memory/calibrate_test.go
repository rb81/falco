// This test measures how well the suggestion threshold separates relevant from
// unrelated messages, using the real embedding engine and the default model.
// It runs only when FALCO_TEST_LLAMA and FALCO_TEST_MODEL name them, and it
// prints the scores so the threshold can be chosen from evidence. Every text
// here is invented.
package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"

	"falco/internal/embed"
)

// TestCalibrateThreshold embeds fixture memories and messages and checks that
// DefaultThreshold keeps relevant pairs and drops unrelated ones.
func TestCalibrateThreshold(t *testing.T) {
	bin, path := os.Getenv("FALCO_TEST_LLAMA"), os.Getenv("FALCO_TEST_MODEL")
	if bin == "" || path == "" {
		t.Skip("set FALCO_TEST_LLAMA and FALCO_TEST_MODEL to run against the real engine")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	srv := embed.NewServer(embed.ServerConfig{Binary: bin, ModelPath: path, ModelSHA256: hex.EncodeToString(sum[:]), Threads: 2})
	t.Cleanup(srv.Stop)
	model, _ := embed.Lookup(embed.DefaultModelID())

	mems := []Memory{
		{Title: "Coffee preference", Description: "The owner drinks oat-milk flat whites and dislikes sugar.", RecallWhen: "ordering drinks or planning a cafe meeting"},
		{Title: "Sister's birthday", Description: "Anna's birthday is on 3 March; she likes books.", RecallWhen: "gift ideas or planning in early March"},
		{Title: "Report format", Description: "Weekly reports go to the board as a one-page PDF with a summary on top.", RecallWhen: "writing or sending a report"},
		{Title: "Travel rule", Description: "Book aisle seats and avoid flights before 8 am.", RecallWhen: "booking flights or trips"},
		{Title: "Backup habit", Description: "Back up the laptop to the external disk every Friday evening.", RecallWhen: "talk of backups or end of the week"},
	}
	type probe struct {
		text string
		want int // index of the relevant memory, or -1 for none
	}
	probes := []probe{
		{"Can you order me a coffee for the meeting tomorrow?", 0},
		{"I need a present idea for my sister", 1},
		{"Draft this week's report for the board", 2},
		{"Find me a flight to Berlin next month", 3},
		{"Did I back up my laptop this week?", 4},
		{"What is the capital of Australia?", -1},
		{"Explain how a binary search works", -1},
		{"Convert 12 miles to kilometres", -1},
		{"Write a haiku about autumn rain", -1},
		{"Thanks, that looks good", -1},
	}
	var docs []string
	for _, m := range mems {
		docs = append(docs, model.Prepare(embed.Document, m.Title, m.text()))
	}
	var qs []string
	for _, p := range probes {
		qs = append(qs, model.Prepare(embed.Query, "", p.text))
	}
	dv, err := srv.Embed(context.Background(), docs)
	if err != nil {
		t.Fatal(err)
	}
	qv, err := srv.Embed(context.Background(), qs)
	if err != nil {
		t.Fatal(err)
	}
	var missed, extra int
	for i, p := range probes {
		q, _ := embed.Shorten(qv[i], model.DefaultDims)
		scores := make([]float32, len(mems))
		var sum float32
		for j := range mems {
			d, _ := embed.Shorten(dv[j], model.DefaultDims)
			scores[j] = embed.Dot(q, d)
			sum += scores[j]
		}
		mean := sum / float32(len(mems))
		var shown []int
		for j, sc := range scores {
			if sc >= DefaultThreshold && sc-mean >= MinLift {
				shown = append(shown, j)
			}
		}
		t.Logf("%q suggests %v (want %d)", p.text, shown, p.want)
		for _, j := range shown {
			if j != p.want {
				extra++
			}
		}
		if p.want >= 0 && !(len(shown) > 0 && contains(shown, p.want)) {
			missed++
		}
	}
	t.Logf("missed %d of 5 relevant; %d wrong suggestions over %d probes", missed, extra, len(probes))
	if missed > 1 || extra > 3 {
		t.Errorf("rule too weak for this model: missed %d, wrong %d", missed, extra)
	}
}

// contains reports whether list holds v.
func contains(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
