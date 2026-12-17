// These tests check how a model's context window is found: the user's value,
// the provider's list, the public list, and the cases where we must not guess.
package inference

import "testing"

func TestResolveWindow(t *testing.T) {
	provider := []Model{{ID: "deepseek-v4-1-flash", ContextLength: 1048576}, {ID: "small-model"}}
	reference := []Model{
		{ID: "deepseek/deepseek-v4.1-flash", ContextLength: 1048576},
		{ID: "acme/nova-2-1214", ContextLength: 100000}, {ID: "acme/nova-2-0801", ContextLength: 200000},
		{ID: "zed/quark-7", ContextLength: 32768},
		{ID: "acme/echo-3-1214", ContextLength: 64000}, {ID: "acme/echo-3-0801", ContextLength: 64000},
	}
	cases := []struct {
		name, model string
		override    int64
		options     string
		tokens      int64
		source      string
		choices     int
	}{
		{"provider list wins", "deepseek-v4-1-flash", 0, "", 1048576, WindowProvider, 0},
		{"reference list when the provider is silent", "quark-7", 0, "", 32768, WindowReference, 0},
		{"user value beats everything", "deepseek-v4-1-flash", 4096, "", 4096, WindowOverride, 0},
		{"options value is honoured", "nothing-like-it", 0, `{"context_window":50000}`, 50000, WindowOverride, 0},
		{"near matches that agree are trusted", "echo-3", 0, "", 64000, WindowGuess, 0},
		{"near matches that disagree are not guessed", "nova-2", 0, "", 0, WindowUnknown, 2},
		{"no match at all", "totally-unknown-model", 0, "", 0, WindowUnknown, 0},
	}
	for _, c := range cases {
		w := ResolveWindow(provider, reference, c.model, c.override, []byte(c.options))
		if w.Tokens != c.tokens || w.Source != c.source || len(w.Candidates) != c.choices {
			t.Errorf("%s: got %+v, want tokens %d source %s and %d candidates", c.name, w, c.tokens, c.source, c.choices)
		}
	}
}

func TestCandidatesOrder(t *testing.T) {
	list := []Model{{ID: "a/m-1-flash-1017"}, {ID: "a/m-1-flash:batch"}, {ID: "a/m-1-flash"}, {ID: "b/other"}}
	got := Candidates(list, "m-1-flash")
	if len(got) != 3 || got[0].Model.ID != "a/m-1-flash" || !got[0].Exact {
		t.Fatalf("candidates = %+v", got)
	}
}
