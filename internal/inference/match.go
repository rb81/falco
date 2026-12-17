// This file matches a model name used with some provider to the closest entry
// in the reference model list. Providers spell the same model differently
// (vendor prefixes, "4.1" versus "4-1", ":free" suffixes, date stamps), so the
// match compares word-like tokens rather than exact text. A match is a guess
// and is reported with its score so the screen can say so.
package inference

import (
	"sort"
	"strings"
	"unicode"
)

// MinMatchScore is the lowest similarity (0 to 1) accepted as a match.
const MinMatchScore = 0.7

// Match is the best list entry for a model name and how close it is.
type Match struct {
	Model Model   `json:"model"`
	Score float64 `json:"score"`
	// Exact is true when every word matched, so the guess is very likely right.
	Exact bool `json:"exact"`
	// FromProvider is true when the provider's own list supplied the entry.
	FromProvider bool `json:"from_provider,omitempty"`
}

// tokens lowercases a model name, drops a leading "~", any vendor prefix and
// any ":variant" suffix, and splits the rest on anything that is not a letter
// or digit. "deepseek/deepseek-v4.1-flash:free" gives deepseek, v4, 1, flash.
func tokens(name string) []string {
	name = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(name), "~"))
	if i := strings.IndexByte(name, ':'); i >= 0 {
		name = name[:i]
	}
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	return strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// similarity is the Dice coefficient of two token lists: 1 when identical,
// lower as words are missing or extra.
func similarity(a, b []string) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	count := map[string]int{}
	for _, t := range b {
		count[t]++
	}
	shared := 0
	for _, t := range a {
		if count[t] > 0 {
			count[t]--
			shared++
		}
	}
	return 2 * float64(shared) / float64(len(a)+len(b))
}

// Candidates returns every list entry that scores at least MinMatchScore for
// name, best first (ties: plain over variant, then shorter id). It is what the
// screen offers when a name has no exact entry and several near ones.
func Candidates(list []Model, name string) []Match {
	want := tokens(name)
	var out []Match
	for _, m := range list {
		if score := similarity(want, tokens(m.ID)); score >= MinMatchScore {
			out = append(out, Match{Model: m, Score: score, Exact: score == 1})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		av, bv := strings.Contains(a.Model.ID, ":"), strings.Contains(b.Model.ID, ":")
		if av != bv {
			return bv
		}
		return len(a.Model.ID) < len(b.Model.ID)
	})
	return out
}

// BestMatch finds the list entry closest to name. Ties go to the plain model
// over a ":free", ":batch" or similar variant, then to the shorter id. It
// returns false when nothing scores at least MinMatchScore.
func BestMatch(list []Model, name string) (Match, bool) {
	want := tokens(name)
	var best Match
	found := false
	for _, m := range list {
		score := similarity(want, tokens(m.ID))
		if score < MinMatchScore {
			continue
		}
		better := !found || score > best.Score
		if !better && score == best.Score {
			cv, bv := strings.Contains(m.ID, ":"), strings.Contains(best.Model.ID, ":")
			better = (bv && !cv) || (cv == bv && len(m.ID) < len(best.Model.ID))
		}
		if better {
			best, found = Match{Model: m, Score: score}, true
		}
	}
	best.Exact = found && best.Score == 1
	return best, found
}
