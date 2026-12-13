// These tests check that provider model names find the right OpenRouter entry.
package inference

import "testing"

func TestBestMatch(t *testing.T) {
	list := []Model{
		{ID: "openai/gpt-4o-mini"}, {ID: "openai/gpt-4o:extended"}, {ID: "openai/gpt-4o"},
		{ID: "deepseek/deepseek-v4.1-flash-1017"}, {ID: "deepseek/deepseek-v4.1-flash:batch"}, {ID: "deepseek/deepseek-v4.1-flash"},
		{ID: "~anthropic/claude-sonnet-latest"},
	}
	cases := []struct{ name, want string }{
		{"gpt-4o", "openai/gpt-4o"},
		{"OpenAI/GPT-4o", "openai/gpt-4o"},
		{"deepseek-v4-1-flash", "deepseek/deepseek-v4.1-flash"},
		{"deepseek-v4.1-flash:free", "deepseek/deepseek-v4.1-flash"},
		{"gpt-4o-mini", "openai/gpt-4o-mini"},
	}
	for _, c := range cases {
		m, ok := BestMatch(list, c.name)
		if !ok || m.Model.ID != c.want || !m.Exact {
			t.Errorf("%q matched %q exact=%v ok=%v, want %q", c.name, m.Model.ID, m.Exact, ok, c.want)
		}
	}
	if _, ok := BestMatch(list, "totally-unknown-model"); ok {
		t.Error("an unrelated name must not match")
	}
	if m, ok := BestMatch(list, "gpt-4o-mini-2024"); !ok || m.Exact || m.Model.ID != "openai/gpt-4o-mini" {
		t.Errorf("near match = %+v ok=%v, want inexact gpt-4o-mini", m, ok)
	}
}
