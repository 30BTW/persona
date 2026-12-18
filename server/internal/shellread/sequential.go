package shellread

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// SequentialChain reports whether line is a flat sequence of simple commands
// executed in order: top-level statements joined by newlines or ';', and lists
// joined by '&&'. It rejects pipes, '||' lists, subshells, groups, loops,
// conditionals and background/coprocess execution.
//
// When it returns true, the flattened words produced by CheckedPipeline for the
// same line preserve execution order, so a caller can propagate one effective
// working directory across literal `cd` segments. It describes control-flow
// shape only; literalness and redirection safety are still proven by
// CheckedPipeline.
func SequentialChain(line string) bool {
	if len(line) > maxCommandBytes || strings.ContainsAny(line, "\x00\r") || strings.Contains(line, "\\\n") {
		return false
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil || len(file.Stmts) == 0 {
		return false
	}
	for _, st := range file.Stmts {
		if st == nil || st.Background || st.Coprocess || !sequentialStmt(st) {
			return false
		}
	}
	return true
}

func sequentialStmt(st *syntax.Stmt) bool {
	if st == nil || st.Negated {
		// `! cmd` inverts the exit status and changes how a following && / ;
		// chain behaves; the linear cwd model cannot prove it.
		return false
	}
	switch c := st.Cmd.(type) {
	case *syntax.CallExpr:
		return true
	case *syntax.BinaryCmd:
		// Only '&&' is a guaranteed ordered same-scope chain. '||' conditionally
		// skips the right side, and pipes run each stage in a child scope.
		if c.Op != syntax.AndStmt {
			return false
		}
		return sequentialStmt(c.X) && sequentialStmt(c.Y)
	default:
		// Subshells, groups, loops, conditionals, declarations and bare redirections.
		return false
	}
}
