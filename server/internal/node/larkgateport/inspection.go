package larkgateport

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"mvdan.cc/sh/v3/syntax"
)

// GateIndex is the gate whose command or script name is, -1 for none.
func GateIndex(gates []proto.CommandGate, name string) int {
	// zsh's `=cmd` runs the resolved command (`=ex …` is the gate); classify the word by what it names.
	name = strings.TrimPrefix(name, "=")
	for i, g := range gates {
		if g.Command != "" && name == g.Command || g.Script != "" && (name == g.Script || strings.HasSuffix(name, "/"+g.Script)) {
			return i
		}
	}
	return -1
}

// ReadFormattingPipeline proves the narrow command an Inbox default conversation may allow (#11991):
// one literal configured GET/HEAD under an optional timeout, then only the fixed output filters below. The AST must
// be one pipeline, so an appended command, substitution, assignment or file redirect is not formatting. Interpreters
// are not filters: even apparently inert Python may evaluate a string through a standard-library API. The caller
// separately requires one classified, rule-allowed read; this helper never executes it.
func ReadFormattingPipeline(cmd string, gates []proto.CommandGate, validTimeout func(string) bool) bool {
	tree, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil || len(tree.Stmts) != 1 {
		return false
	}
	var statements []*syntax.Stmt
	var walk func(*syntax.Stmt) bool
	walk = func(st *syntax.Stmt) bool {
		if st.Background || st.Coprocess || st.Negated {
			return false
		}
		switch c := st.Cmd.(type) {
		case *syntax.CallExpr:
			statements = append(statements, st)
			return true
		case *syntax.BinaryCmd:
			return (c.Op == syntax.Pipe || c.Op == syntax.PipeAll) && walk(c.X) && walk(c.Y)
		}
		return false
	}
	if !walk(tree.Stmts[0]) || len(statements) < 2 {
		return false
	}
	for i, st := range statements {
		call := st.Cmd.(*syntax.CallExpr)
		if len(call.Assigns) != 0 || len(call.Args) == 0 {
			return false
		}
		for _, redirect := range st.Redirs {
			// Only stdout/stderr duplication such as 2>&1 is inert. An inherited descriptor may name a file or socket,
			// so neither an arbitrary target (>&3) nor an inherited input (<&3) belongs in this exception.
			if redirect.Op != syntax.DplOut || redirect.Word == nil {
				return false
			}
			fd, dynamic, _ := shellcmd.DecodeWord(redirect.Word, nil)
			if dynamic || fd != "1" && fd != "2" {
				return false
			}
			if redirect.N != nil && redirect.N.Value != "1" && redirect.N.Value != "2" {
				return false
			}
		}
		words := make([]string, len(call.Args))
		for j, arg := range call.Args {
			var dynamic bool
			if words[j], dynamic, _ = shellcmd.DecodeWord(arg, nil); dynamic {
				return false
			}
		}
		if i > 0 {
			// Do not inherit larkFilters: sort/uniq have output paths, and this exception never includes interpreters or
			// general-purpose print commands. Only these fixed stdin/stdout filters qualify.
			switch words[0] {
			case "jq", "head", "tail", "grep", "cut", "tr", "wc", "column":
				continue
			default:
				return false
			}
		}
		if words[0] == "timeout" {
			if len(words) <= 2 || !validTimeout(words[1]) {
				return false
			}
			words = words[2:]
		}
		if len(words) != 3 || GateIndex(gates, words[0]) < 0 || words[1] != "GET" && words[1] != "HEAD" ||
			!strings.HasPrefix(words[2], "/") {
			return false
		}
	}
	return true
}

// ArgsHaveShellExpansion reports whether the argument words of one split
// segment's command text contain an expansion the shell performs before the
// interpreter runs the inline code: a parameter expansion ($VAR, ${VAR}, $5),
// a command substitution ($(…), `…`) or a process substitution (<(…), >(…)).
// Unlike a scan of the quote-stripped Words, the parsed AST keeps single-quoted
// parts literal: '$' and backticks inside a single-quoted Python string are data
// the shell passes through unchanged. The walk visits every CallExpr, so a
// wrapper statement such as `time python3 -c "$CODE"` (a *syntax.TimeClause
// whose inner call is not the top-level statement) is inspected too. A segment
// the parser cannot read falls back to the quote-stripped word scan the guard
// used before, so classification never becomes more permissive on an
// unparseable shape.
func ArgsHaveShellExpansion(segmentText string, decodedWords []string) bool {
	tree, err := syntax.NewParser().Parse(strings.NewReader(segmentText), "")
	if err != nil {
		return decodedWordsContainExpansion(decodedWords)
	}
	found := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		if found {
			return false
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok {
			return true
		}
		for _, word := range call.Args[1:] { // argv[0] is the command spelling
			if wordHasShellExpansion(word) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// decodedWordsContainExpansion is the pre-AST guard scan over quote-stripped
// splitter words (used only when the segment text does not parse).
func decodedWordsContainExpansion(decodedWords []string) bool {
	if len(decodedWords) <= 1 {
		return false
	}
	return strings.ContainsAny(strings.Join(decodedWords[1:], " "), "$`")
}

// wordHasShellExpansion walks one parsed shell word for expansion nodes. A
// *syntax.SglQuoted part has no expansion children: even $'…' ANSI-C quoting
// only processes backslash escapes, never $ or backticks. $((…)) arithmetic
// expansion is its own *syntax.ArithmExp word part (it can read/assign shell
// variables), so it must be detected like a parameter expansion.
func wordHasShellExpansion(word *syntax.Word) bool {
	found := false
	syntax.Walk(word, func(node syntax.Node) bool {
		if found {
			return false
		}
		switch node.(type) {
		case *syntax.ParamExp, *syntax.CmdSubst, *syntax.ProcSubst, *syntax.ArithmExp:
			found = true
			return false
		}
		return true
	})
	return found
}

// LocalQuery accepts only literal, environment-free status queries for the known CLI.
func LocalQuery(command string, args, env []string, literal func(int) bool) bool {
	if command != "ol" || len(env) != 0 || literal == nil {
		return false
	}
	if len(args) == 1 {
		return literal(0) && slices.Contains([]string{"status", "events", "help", "--help", "--version"}, args[0])
	}
	return slices.Equal(args, []string{"events", "list"}) && literal(0) && literal(1)
}

// SafeUniqArgs rejects uniq invocations with a second positional operand, which uniq writes to as its output file.
func SafeUniqArgs(args []string) bool {
	operands := 0
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if !strings.Contains(arg, "=") {
				switch arg {
				case "--skip-fields", "--skip-chars", "--check-chars":
					i++
				}
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'f', 's', 'w':
					if j+1 == len(arg) {
						i++
					}
					j = len(arg)
				}
			}
			continue
		}
		operands++
		if operands > 1 {
			return false
		}
	}
	return true
}
