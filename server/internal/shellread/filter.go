package shellread

import (
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Static checks the shell grammar independently of a caller's narrower argv policy.
func Static(line string) bool {
	if len(line) > maxCommandBytes || strings.ContainsRune(line, 0) {
		return false
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil || len(f.Stmts) == 0 {
		return false
	}
	ok := true
	syntax.Walk(f, func(n syntax.Node) bool {
		switch v := n.(type) {
		case *syntax.Stmt:
			if v.Background || v.Coprocess {
				ok = false
			}
			switch v.Cmd.(type) {
			case *syntax.CallExpr, *syntax.BinaryCmd:
			default:
				ok = false
			}
		case *syntax.CallExpr:
			if len(v.Assigns) != 0 || len(v.Args) == 0 {
				ok = false
			}
		case *syntax.Redirect:
			if !redirectReads(v) {
				ok = false
			}
		case *syntax.CmdSubst, *syntax.ProcSubst, *syntax.ParamExp, *syntax.ArithmExp:
			ok = false
		}
		return ok
	})
	return ok
}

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
	case "grep", "egrep", "rg":
		for len(a) > 1 && match("-[iqvncFw]+", a[0]) {
			a = a[1:]
		}
		return len(a) == 1 && a[0] != "" && !strings.HasPrefix(a[0], "-") && !strings.ContainsAny(a[0], "*?[")
	case "jq":
		if len(a) > 1 && match("-[rceM]+", a[0]) {
			a = a[1:]
		}
		return len(a) == 1 && match(`[.][a-zA-Z0-9_.]*(\[([0-9]+)?\][a-zA-Z0-9_.]*)*( *[|] *(length|keys|[.][a-zA-Z0-9_.]+))*`, a[0])
	case "sed":
		return len(a) == 2 && a[0] == "-n" && match("[0-9]+(,[0-9]+)?p", a[1])
	case "awk":
		return len(a) == 1 && match(`\{ *print +\$[0-9]+ *\}`, a[0])
	}
	return false
}

// ProcessQuery is a closed set of process summaries, without environment dumps.
func ProcessQuery(w []string) bool {
	return len(w) > 0 && (w[0] == "ps" && (len(w) == 1 || len(w) == 2 && slices.Contains([]string{"-e", "-A", "-ef", "aux"}, w[1])) ||
		len(w) >= 2 && w[0] == "docker" && w[1] == "ps" && (len(w) == 2 || len(w) == 3 && slices.Contains([]string{"-a", "--all", "-q", "--quiet"}, w[2])))
}
