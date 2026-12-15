// This file holds the bundled list of places offered as suggestions for the
// user's location. The list is compiled into the program so it works offline.
// It only helps the user pick; any short plain text is still a valid location.
package nowctx

import (
	_ "embed"
	"strings"
)

//go:embed places.txt
var placesText string

// Places returns the bundled places, one "City, Country" entry each, in
// order of the file. The slice is new on every call.
func Places() []string {
	var out []string
	for _, line := range strings.Split(placesText, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}
