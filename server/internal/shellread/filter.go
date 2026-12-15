package shellread

import (
	"regexp"
	"strings"
)

// StreamFilter accepts only projections over stdin. No file operands, programs,
// module imports, environment lookups or options taking external inputs.
func StreamFilter(w []string) bool {
	if len(w) == 0 {
		return false
	}
	match := func(pattern, value string) bool { ok, _ := regexp.MatchString("^("+pattern+")$", value); return ok }
	a := w[1:]
	switch w[0] {
	case "cat":
		return len(a) == 0
	case "wc":
		return len(a) == 0 || len(a) == 1 && match("-[clwm]+", a[0])
	case "head", "tail":
		return len(a) == 0 || len(a) == 2 && a[0] == "-n" && match("[0-9]+", a[1]) || len(a) == 1 && match("-n?[0-9]+", a[0])
	case "grep", "egrep", "fgrep", "rg":
		for len(a) > 1 && match("-[iqvncFEw]+", a[0]) {
			a = a[1:]
		}
		return len(a) == 1 && a[0] != "" && !strings.HasPrefix(a[0], "-")
	case "jq":
		return stdinJq(a)
	case "sed":
		return len(a) == 2 && a[0] == "-n" && match("([0-9]+(,([0-9]+|[$]))?)?[pq]", a[1])
	case "awk":
		return len(a) == 1 && match("\\{ *print +[$][0-9]+( *, *[$][0-9]+)* *\\}", a[0])
	}
	return false
}
