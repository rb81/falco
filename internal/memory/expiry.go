// This file reads the end of a memory. The agent may write "forever", a length
// of time such as "30 days", "2 weeks", "1 month" or "1 year", or a calendar
// date (YYYY-MM-DD, or a full RFC 3339 time). The result is one UTC moment, or
// nil for "never ends". Keeping the wording loose here means the agent can
// write what the owner said without doing date arithmetic.
package memory

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// MaxLifetime is the longest end date a memory may be given. Use "forever" for
// a memory that should not end.
const MaxLifetime = 10 * 366 * 24 * time.Hour

const expiryHelp = `invalid expires: use "forever", a length like "30 days" or "1 month", or a date like 2027-03-01`

var durationPattern = regexp.MustCompile(`^(\d{1,4})\s*(d|day|days|w|week|weeks|mo|month|months|y|year|years)$`)

// ParseExpiry turns the agent's wording into an end time. "" and "forever"
// (also "never") give nil: the memory does not end. A time in the past, or
// further than MaxLifetime away, is refused with a message that says what to fix.
func ParseExpiry(text string, now time.Time) (*time.Time, error) {
	text = strings.ToLower(strings.TrimSpace(text))
	switch text {
	case "", "forever", "never":
		return nil, nil
	}
	now = now.UTC()
	var end time.Time
	if m := durationPattern.FindStringSubmatch(text); m != nil {
		n, _ := strconv.Atoi(m[1])
		if n < 1 {
			return nil, errors.New(expiryHelp)
		}
		switch m[2] {
		case "d", "day", "days":
			end = now.AddDate(0, 0, n)
		case "w", "week", "weeks":
			end = now.AddDate(0, 0, 7*n)
		case "mo", "month", "months":
			end = now.AddDate(0, n, 0)
		default:
			end = now.AddDate(n, 0, 0)
		}
	} else if t, err := time.Parse(time.RFC3339, strings.ToUpper(text)); err == nil {
		end = t.UTC()
	} else if t, err := time.Parse("2006-01-02", text); err == nil {
		// A bare date lasts through that whole day.
		end = t.UTC().AddDate(0, 0, 1)
	} else {
		return nil, errors.New(expiryHelp)
	}
	if !end.After(now) {
		return nil, fmt.Errorf("invalid expires: %s is already in the past", text)
	}
	if end.Sub(now) > MaxLifetime {
		return nil, errors.New(`invalid expires: at most about 10 years; use "forever" for a memory that should not end`)
	}
	return &end, nil
}
