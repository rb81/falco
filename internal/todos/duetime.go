// This file resolves a due time given as a local wall time and an IANA zone to
// the stored UTC instant. Clock-change gaps are rejected; a repeated wall time
// needs an explicit "first" or "second" choice. Unlike timers, a to-do may be
// due in the past, so there is no future or horizon check here.
package todos

import (
	"fmt"
	"sort"
	"time"
)

// LocalResolution is the instant chosen for a wall-clock time and every instant
// that time represents in its zone.
type LocalResolution struct {
	LocalTime  string
	TimeZone   string
	Fold       string
	DueAt      time.Time
	Candidates []time.Time
}

// ResolveLocal resolves a strict local date and minute (YYYY-MM-DDTHH:MM) in an
// IANA zone. An empty zone means UTC.
func ResolveLocal(localText, zoneName, fold string) (LocalResolution, error) {
	const layout = "2006-01-02T15:04"
	if zoneName == "" {
		zoneName = "UTC"
	}
	result := LocalResolution{LocalTime: localText, TimeZone: zoneName, Fold: fold}
	if fold != "" && fold != "first" && fold != "second" {
		return result, fmt.Errorf("%w: fold must be first or second", ErrInvalid)
	}
	if zoneName == "Local" {
		return result, fmt.Errorf("%w: due_zone must be an IANA time zone", ErrInvalid)
	}
	loc, err := time.LoadLocation(zoneName)
	if err != nil {
		return result, fmt.Errorf("%w: unknown IANA time zone %q", ErrInvalid, zoneName)
	}
	wall, err := time.Parse(layout, localText)
	if err != nil || wall.Format(layout) != localText {
		return result, fmt.Errorf("%w: due_local must use YYYY-MM-DDTHH:MM", ErrInvalid)
	}
	// Candidate UTC instants are the wall-clock fields interpreted as UTC,
	// shifted by each zone offset around that date; reconstructing the fields
	// filters offsets that do not actually apply at the candidate instant.
	offsets := make(map[int]struct{})
	limit := wall.Add(72 * time.Hour)
	for probe := wall.Add(-72 * time.Hour); !probe.After(limit); {
		local := probe.In(loc)
		_, offset := local.Zone()
		offsets[offset] = struct{}{}
		_, end := local.ZoneBounds()
		if end.IsZero() || end.After(limit) {
			break
		}
		if !end.After(probe) {
			return result, fmt.Errorf("%w: invalid time zone transitions", ErrInvalid)
		}
		probe = end
	}
	for offset := range offsets {
		candidate := wall.Add(-time.Duration(offset) * time.Second)
		local := candidate.In(loc)
		if local.Format(layout) == localText {
			result.Candidates = append(result.Candidates, local)
		}
	}
	sort.Slice(result.Candidates, func(i, j int) bool { return result.Candidates[i].Before(result.Candidates[j]) })
	if len(result.Candidates) == 0 {
		return result, fmt.Errorf("%w: %s does not exist in %s (a clock change)", ErrInvalid, localText, zoneName)
	}
	if len(result.Candidates) > 2 {
		return result, fmt.Errorf("%w: more than two instants match %s in %s", ErrInvalid, localText, zoneName)
	}
	selected := 0
	switch {
	case len(result.Candidates) == 1 && fold != "":
		return result, fmt.Errorf("%w: fold is only valid for an ambiguous local time", ErrInvalid)
	case len(result.Candidates) == 2 && fold == "":
		return result, fmt.Errorf("%w: %s happens twice in %s; choose first (%s) or second (%s)",
			ErrInvalid, localText, zoneName, result.Candidates[0].UTC().Format(time.RFC3339), result.Candidates[1].UTC().Format(time.RFC3339))
	case len(result.Candidates) == 2 && fold == "second":
		selected = 1
	}
	result.DueAt = result.Candidates[selected]
	return result, nil
}
