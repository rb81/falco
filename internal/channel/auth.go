// This file holds the sender checks for received mail. A plugin may report the
// result of the provider's own SPF, DKIM and DMARC checks; the core turns them
// into one decision: verified, failed or unknown. They are signals, not proof.
package channel

import "strings"

// IncomingAuth is what a plugin reports about how the provider checked the
// sender. Each field is "pass", "fail" or "none"; anything else counts as none.
type IncomingAuth struct {
	SPF   string `json:"spf"`
	DKIM  string `json:"dkim"`
	DMARC string `json:"dmarc"`
}

// authWord limits a reported result to the three values the core understands.
func authWord(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "pass":
		return "pass"
	case "fail":
		return "fail"
	}
	return "none"
}

// authString stores the checks as one short line, or "" when the plugin said
// nothing (so old mail and plugins without checks stay "unknown").
func authString(a *IncomingAuth) string {
	if a == nil {
		return ""
	}
	return "spf=" + authWord(a.SPF) + " dkim=" + authWord(a.DKIM) + " dmarc=" + authWord(a.DMARC)
}

// authVerdict reads a stored line. Verified means DMARC passed (the sender's
// domain matches the From address), or both SPF and DKIM passed. Failed means
// DMARC failed, or SPF and DKIM both failed. Anything else is unknown.
func authVerdict(line string) (verified, failed bool) {
	got := map[string]string{}
	for _, f := range strings.Fields(line) {
		if k, v, ok := strings.Cut(f, "="); ok {
			got[k] = v
		}
	}
	if got["dmarc"] == "pass" || (got["spf"] == "pass" && got["dkim"] == "pass") {
		return true, false
	}
	return false, got["dmarc"] == "fail" || (got["spf"] == "fail" && got["dkim"] == "fail")
}
