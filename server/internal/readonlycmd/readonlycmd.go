// Package readonlycmd classifies Bash inspections for permission cards and read-only dispatches.
//
//persona:layer library
package readonlycmd

import (
	"encoding/json"
	"path"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// Safe reports whether a Bash permission request is a
// strictly read-only inspection command (for example git show/diff/log, gh pr view/diff, rg/grep/cat
// within the task workspace). It fails closed on any unparseable syntax, command substitution,
// output redirection, inline environment override, mutating subcommand, dangerous flag, or credential path.
func Safe(raw json.RawMessage, cwd string) bool {
	return scope{}.safe(raw, cwd)
}

func (policy scope) safe(raw json.RawMessage, cwd string) bool {
	if len(raw) == 0 {
		return false
	}
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return false
	}
	cmd := strings.Trim(in.Command, " \t\n")
	if cmd == "" {
		return false
	}
	segs, ok := shellcmd.Split(cmd)
	if !ok || len(segs) == 0 {
		return false
	}
	for _, seg := range segs {
		if len(seg.Words) == 0 || seg.Subst || seg.ArgSubst || len(seg.Nested) > 0 {
			return false
		}
		if hasUnsafeReadonlyShellExpansion(seg.Text) {
			return false
		}
		if !safeReadonlyRedirect(seg.Redirect) {
			return false
		}
		// Reject inline VAR=val overrides (GIT_PAGER, GIT_EXTERNAL_DIFF, etc.) and wrappers (env/exec/command).
		if shellcmd.CommandIndex(seg.Words, map[string]string{}) != 0 {
			return false
		}
		if !policy.safeReadonlySegment(seg.Words, cwd) {
			return false
		}
	}
	return true
}

func safeReadonlyRedirect(redirect string) bool {
	if redirect == "" {
		return true
	}
	for _, tok := range strings.Split(redirect, " ") {
		switch tok {
		case "2>&1", "1>&2", ">&2", ">/dev/null", "1>/dev/null", "2>/dev/null", "&>/dev/null":
		default:
			return false
		}
	}
	return true
}

// hasUnsafeReadonlyShellExpansion reports whether text contains shell expansions or line
// continuations that Bash evaluates before executing parsed words: unquoted/double-quoted
// parameter expansion ($VAR, ${VAR}, $'...'), line continuations (\<newline>), unquoted
// brace expansion ({...}), or unquoted pathname globs (*, ?, [).
func hasUnsafeReadonlyShellExpansion(text string) bool {
	r := []rune(text)
	const (
		quoteNone = iota
		quoteSingle
		quoteDouble
	)
	mode := quoteNone
	for i := 0; i < len(r); i++ {
		c := r[i]
		switch mode {
		case quoteSingle:
			if c == '\'' {
				mode = quoteNone
			}
		case quoteDouble:
			switch c {
			case '\\':
				if i+1 < len(r) {
					if r[i+1] == '\n' || r[i+1] == '\r' {
						return true
					}
					if strings.ContainsRune("\"\\$`", r[i+1]) {
						i++
					}
				}
			case '"':
				mode = quoteNone
			case '$':
				return true
			}
		default:
			switch c {
			case '\\':
				if i+1 < len(r) {
					if r[i+1] == '\n' || r[i+1] == '\r' {
						return true
					}
					i++
				}
			case '\'':
				mode = quoteSingle
			case '"':
				mode = quoteDouble
			case '$', '{', '}', '*', '?', '[':
				return true
			}
		}
	}
	return false
}

// matchesLongFlagPrefix reports whether flag (without any =value suffix) is an unambiguous
// prefix of blocked with at least minLen characters (matching getopt_long / git parse_options).
func matchesLongFlagPrefix(flag, blocked string, minLen int) bool {
	return len(flag) >= minLen && strings.HasPrefix(blocked, flag)
}

func (policy scope) safeReadonlySegment(words []string, cwd string) bool {
	if metadataOnly(words) && (policy.local() || words[0] != "find") {
		return true
	}
	if words[0] == "find" {
		return policy.local() && policy.safeFind(words[1:], cwd)
	}
	switch words[0] {
	case "git":
		return policy.safeReadonlyGit(words[1:], cwd)
	case "gh":
		return safeReadonlyGH(words[1:])
	case "personad":
		return policy.safeReadonlyPersonaTool(words[1:], cwd)
	case "rg":
		return policy.safeReadonlySearch(words[1:], cwd, true)
	case "grep", "egrep", "fgrep":
		return policy.safeReadonlySearch(words[1:], cwd, false)
	case "sort":
		return policy.safeReadonlySort(words[1:], cwd)
	case "uniq":
		return policy.safeReadonlyUniq(words[1:], cwd)
	case "cut":
		return policy.safeReadonlyCut(words[1:], cwd)
	case "tr":
		return safeReadonlyTr(words[1:])
	case "nl":
		return policy.safeReadonlyNl(words[1:], cwd)
	case "diff":
		return policy.safeReadonlyDiff(words[1:], cwd)
	case "cmp":
		return policy.safeReadonlyCmp(words[1:], cwd)
	case "comm":
		return policy.safeReadonlyComm(words[1:], cwd)
	case "paste":
		return policy.safeReadonlyPaste(words[1:], cwd)
	case "tac":
		return policy.safeReadonlyTac(words[1:], cwd)
	case "rev":
		return policy.safeReadonlyStrictFileTool(words[1:], cwd, "", "", nil, nil, -1)
	case "fold":
		return policy.safeReadonlyFold(words[1:], cwd)
	case "fmt":
		return policy.safeReadonlyFmt(words[1:], cwd)
	case "expand":
		return policy.safeReadonlyExpand(words[1:], cwd)
	case "unexpand":
		return policy.safeReadonlyUnexpand(words[1:], cwd)
	case "stat":
		return policy.safeReadonlyStat(words[1:], cwd)
	case "file":
		return policy.safeReadonlyFile(words[1:], cwd)
	case "sha1sum", "sha256sum", "sha512sum", "md5sum":
		return policy.safeReadonlyChecksum(words[1:], cwd, false)
	case "shasum":
		return policy.safeReadonlyChecksum(words[1:], cwd, true)
	case "basename", "dirname":
		return safeReadonlyPathNameUtil(words[0], words[1:])
	case "uname":
		return safeReadonlyUname(words[1:])
	case "whoami", "uptime", "nproc":
		return safeReadonlySysInfo(words[0], words[1:])
	case "date":
		return safeReadonlyDate(words[1:])
	case "hostname":
		return safeReadonlyHostname(words[1:])
	case "id":
		return safeReadonlyID(words[1:])
	case "echo":
		return safeReadonlyEcho(words[1:])
	case "printf":
		return safeReadonlyPrintf(words[1:])
	case "true", "false":
		return len(words) == 1
	case "cat":
		return policy.safeReadonlyFileTool(words[1:], cwd, false, false, false, nil)
	case "head":
		return policy.safeReadonlyFileTool(words[1:], cwd, false, false, false, map[string]bool{
			"-n": true, "-c": true, "--lines": true, "--bytes": true,
		})
	case "tail":
		return policy.safeReadonlyFileTool(words[1:], cwd, true, false, false, map[string]bool{
			"-n": true, "-c": true, "--lines": true, "--bytes": true,
		})
	case "ls":
		// Do not include --color (optional =WHEN only, never consumes the next token) or -w / -I
		// (take no argument on BSD/macOS ls). Reject -L/-H/--dereference symlink following.
		return policy.safeReadonlyFileTool(words[1:], cwd, false, false, true, map[string]bool{
			"--ignore": true, "--time-style": true, "--sort": true, "--format": true, "--width": true,
		})
	case "wc":
		return policy.safeReadonlyFileTool(words[1:], cwd, false, true, false, nil)
	case "pwd":
		for _, a := range words[1:] {
			if a != "-L" && a != "-P" {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func (policy scope) safeReadonlyGit(args []string, cwd string) bool {
	if readonlyGuardedDir(cwd) {
		return false
	}
	curCwd := cwd
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--no-pager" || a == "-P" || a == "--no-optional-locks" || a == "--literal-pathspecs" {
			i++
			continue
		}
		if a == "-C" {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return false
			}
			next := args[i+1]
			base := curCwd
			if filepath.IsAbs(next) {
				base = cwd
			}
			if !validPathSyntax(next, base, false) {
				return false
			}
			if policy.local() {
				resolved, ok := policy.resolve(next, base)
				if !ok || !within(resolved, base) {
					return false
				}
				curCwd = resolved
			} else {
				if !policy.inWorkspace(next, base) {
					return false
				}
				curCwd = filepath.Clean(next)
				if !filepath.IsAbs(next) {
					curCwd = filepath.Join(base, filepath.FromSlash(normalizeReadonlySlash(next)))
				}
			}
			i += 2
			continue
		}
		if strings.HasPrefix(a, "-") {
			// Reject -c, --config-env, --exec-path, --git-dir, --work-tree, --paginate, etc.
			return false
		}
		break
	}
	if i >= len(args) {
		return false
	}
	sub := args[i]
	if len(args) > i+1 && args[i+1] == "--help" {
		return false
	}
	switch sub {
	case "branch":
		return policy.safeReadonlyGitBranch(args[i+1:], curCwd)
	case "tag":
		return policy.safeReadonlyGitTag(args[i+1:], curCwd)
	case "symbolic-ref":
		return policy.safeReadonlyGitSymbolicRef(args[i+1:], curCwd)
	case "remote":
		return policy.safeReadonlyGitRemote(args[i+1:], curCwd)
	case "stash":
		return policy.safeReadonlyGitStash(args[i+1:], curCwd)
	case "worktree":
		return safeReadonlyGitWorktree(args[i+1:])
	case "reflog":
		return policy.safeReadonlyGitReflog(args[i+1:], curCwd)
	case "show", "diff", "diff-tree", "diff-index", "diff-files", "log", "status", "rev-parse", "rev-list", "merge-base", "ls-files", "ls-tree", "cat-file", "grep", "blame", "describe", "shortlog", "show-ref", "name-rev", "for-each-ref", "cherry":
	default:
		return false
	}
	rest := args[i+1:]
	afterDashDash := false
	grepHasPattern := false
	grepLongValueFlags := map[string]bool{
		"--after-context": true, "--before-context": true, "--context": true,
		"--max-count": true, "--max-depth": true, "--threads": true,
	}
	for j := 0; j < len(rest); j++ {
		a := rest[j]
		if !afterDashDash {
			if a == "--" {
				afterDashDash = true
				continue
			}
			if sub == "grep" && a == "-e" {
				if j+1 >= len(rest) {
					return false
				}
				grepHasPattern = true
				j++
				continue
			}
			if strings.HasPrefix(a, "--") {
				flag, _, hasVal := strings.Cut(a, "=")
				if flag == "--help" || matchesLongFlagPrefix(flag, "--ext-diff", len("--ext")) ||
					matchesLongFlagPrefix(flag, "--textconv", len("--textc")) ||
					matchesLongFlagPrefix(flag, "--no-index", len("--no-i")) ||
					matchesLongFlagPrefix(flag, "--output", len("--out")) ||
					matchesLongFlagPrefix(flag, "--exec", len("--exe")) ||
					matchesLongFlagPrefix(flag, "--paginate", len("--pag")) ||
					matchesLongFlagPrefix(flag, "--batch-command", len("--batch-co")) ||
					matchesLongFlagPrefix(flag, "--write-commit-graph", len("--write-c")) {
					return false
				}
				switch sub {
				case "cat-file":
					if matchesLongFlagPrefix(flag, "--textconv", len("--t")) ||
						matchesLongFlagPrefix(flag, "--filters", len("--fi")) {
						return false
					}
				case "blame":
					if matchesLongFlagPrefix(flag, "--contents", len("--con")) ||
						matchesLongFlagPrefix(flag, "--ignore-revs-file", len("--ignore-r")) {
						return false
					}
				case "ls-files":
					if matchesLongFlagPrefix(flag, "--exclude-from", len("--exclude-f")) ||
						matchesLongFlagPrefix(flag, "--exclude-per-directory", len("--exclude-p")) {
						return false
					}
				case "rev-parse":
					if matchesLongFlagPrefix(flag, "--resolve-git-dir", len("--resolve-g")) {
						return false
					}
				case "diff", "diff-tree", "diff-index", "diff-files":
					if flag == "--word-diff-regex" && !hasVal {
						if j+1 >= len(rest) {
							return false
						}
						j++
					}
				case "log", "shortlog", "show":
					// On git shortlog, --committer (-c) is a boolean grouping flag (not a pattern filter) and shortlog has no diff output.
					switch flag {
					case "--grep", "--author", "--since", "--after", "--until", "--before", "--max-count", "--skip", "--date":
						if !hasVal {
							if j+1 >= len(rest) {
								return false
							}
							j++
						}
					case "--committer", "--word-diff-regex":
						if sub != "shortlog" && !hasVal {
							if j+1 >= len(rest) {
								return false
							}
							j++
						}
					}
				case "rev-list":
					switch flag {
					case "--grep", "--author", "--committer", "--since", "--after", "--until", "--before", "--format", "--max-count", "--skip":
						if !hasVal {
							if j+1 >= len(rest) {
								return false
							}
							j++
						}
					}
				case "for-each-ref":
					switch flag {
					case "--format", "--sort", "--contains", "--no-contains", "--points-at", "--count", "--exclude":
						if !hasVal {
							if j+1 >= len(rest) {
								return false
							}
							j++
						}
					}
				case "name-rev":
					switch flag {
					case "--refs", "--exclude":
						if !hasVal {
							if j+1 >= len(rest) {
								return false
							}
							j++
						}
					}
				case "grep":
					if matchesLongFlagPrefix(flag, "--file", len("--fil")) ||
						matchesLongFlagPrefix(flag, "--open-files-in-pager", len("--op")) ||
						matchesLongFlagPrefix(flag, "--untracked", len("--u")) ||
						matchesLongFlagPrefix(flag, "--no-exclude-standard", len("--no-ex")) {
						return false
					}
					if grepLongValueFlags[flag] && !hasVal {
						if j+1 >= len(rest) {
							return false
						}
						j++
					}
				}
				continue
			}
			if strings.HasPrefix(a, "-") && len(a) > 1 {
				if (sub != "grep" && strings.HasPrefix(a, "-o")) || strings.HasPrefix(a, "-x") {
					return false
				}
				switch sub {
				case "diff", "diff-tree", "diff-index", "diff-files", "show", "log", "rev-list":
					bundle := a[1:]
					for k := 0; k < len(bundle); k++ {
						ch := bundle[k]
						if ch == 'o' || ch == 'O' || ch == 'x' {
							return false
						}
						if ch == 'G' || ch == 'S' {
							if k == len(bundle)-1 {
								if j+1 >= len(rest) {
									return false
								}
								j++
							}
							break
						}
						if strings.ContainsRune("nULMCBl", rune(ch)) {
							break
						}
					}
				case "ls-files":
					bundle := a[1:]
					for k := 0; k < len(bundle); k++ {
						ch := bundle[k]
						if ch == 'o' || ch == 'x' || ch == 'X' {
							return false
						}
					}
				case "blame":
					bundle := a[1:]
					for k := 0; k < len(bundle); k++ {
						ch := bundle[k]
						if ch == 'S' || ch == 'o' || ch == 'x' {
							return false
						}
						if ch == 'L' || ch == 'C' || ch == 'M' {
							break
						}
					}
				case "grep":
					bundle := a[1:]
					for k := 0; k < len(bundle); k++ {
						ch := bundle[k]
						if ch == 'f' || ch == 'O' || ch == 'x' {
							return false
						}
						if ch == 'e' {
							grepHasPattern = true
							if k == len(bundle)-1 {
								if j+1 >= len(rest) {
									return false
								}
								j++
							}
							break
						}
						if ch == 'A' || ch == 'B' || ch == 'C' || ch == 'm' {
							if k == len(bundle)-1 {
								if j+1 >= len(rest) {
									return false
								}
								j++
							}
							break
						}
					}
				}
				continue
			}
			if sub == "grep" && !grepHasPattern {
				grepHasPattern = true
				continue
			}
		}
		if !policy.safeReadonlyGitArg(a, curCwd) {
			return false
		}
	}
	return true
}

func (policy scope) safeReadonlyGitBranch(args []string, curCwd string) bool {
	hasList := false
	posCount := 0
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--list":
				if inline {
					return false
				}
				hasList = true
			case "--all", "--remotes", "--verbose", "--show-current",
				"--color", "--no-color", "--abbrev", "--no-abbrev",
				"--column", "--no-column", "--ignore-case", "--omit-empty":
			case "--merged", "--no-merged":
				hasList = true
				if inline && val != "" && !policy.safeReadonlyGitArg(val, curCwd) {
					return false
				}
			case "--contains", "--no-contains", "--points-at":
				hasList = true
				if inline {
					if val != "" && !policy.safeReadonlyGitArg(val, curCwd) {
						return false
					}
				} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
					if !policy.safeReadonlyGitArg(args[i], curCwd) {
						return false
					}
				}
			case "--sort", "--format":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'l':
					hasList = true
				case 'a', 'r', 'v', 'i':
				default:
					return false
				}
			}
			continue
		}
		if !policy.safeReadonlyGitArg(arg, curCwd) {
			return false
		}
		posCount++
	}
	return posCount == 0 || hasList
}

func (policy scope) safeReadonlyGitTag(args []string, curCwd string) bool {
	if len(args) == 0 {
		return true
	}
	hasList := false
	posCount := 0
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--list":
				if inline {
					return false
				}
				hasList = true
			case "--color", "--no-color", "--column", "--no-column", "--ignore-case":
			case "--merged", "--no-merged":
				hasList = true
				if inline && val != "" && !policy.safeReadonlyGitArg(val, curCwd) {
					return false
				}
			case "--contains", "--no-contains", "--points-at":
				hasList = true
				if inline {
					if val != "" && !policy.safeReadonlyGitArg(val, curCwd) {
						return false
					}
				} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
					if !policy.safeReadonlyGitArg(args[i], curCwd) {
						return false
					}
				}
			case "--sort", "--format":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'l':
					hasList = true
				case 'i':
				case 'n':
					for k := j + 1; k < len(arg); k++ {
						if arg[k] < '0' || arg[k] > '9' {
							return false
						}
					}
					hasList = true
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		if !policy.safeReadonlyGitArg(arg, curCwd) {
			return false
		}
		posCount++
	}
	return posCount == 0 || hasList
}

func (policy scope) safeReadonlyGitSymbolicRef(args []string, curCwd string) bool {
	posCount := 0
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") {
			switch arg {
			case "-q", "--quiet", "--short", "--no-recurse", "--recurse":
			default:
				return false
			}
			continue
		}
		if !policy.safeReadonlyGitArg(arg, curCwd) {
			return false
		}
		posCount++
	}
	return posCount <= 1
}

func (policy scope) safeReadonlyGitRemote(args []string, curCwd string) bool {
	if len(args) == 0 {
		return true
	}
	if args[0] == "get-url" {
		posCount := 0
		afterEnd := false
		for _, arg := range args[1:] {
			if !afterEnd && arg == "--" {
				afterEnd = true
				continue
			}
			if !afterEnd && strings.HasPrefix(arg, "-") {
				if arg != "--push" && arg != "--all" {
					return false
				}
				continue
			}
			if !policy.safeReadonlyGitArg(arg, curCwd) {
				return false
			}
			posCount++
		}
		return posCount == 1
	}
	for _, arg := range args {
		if arg != "-v" && arg != "--verbose" {
			return false
		}
	}
	return true
}

func (policy scope) safeReadonlyGitStash(args []string, curCwd string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "list":
		return policy.safeReadonlyGit(append([]string{"log"}, args[1:]...), curCwd)
	case "show":
		return policy.safeReadonlyGit(append([]string{"diff"}, args[1:]...), curCwd)
	default:
		return false
	}
}

func safeReadonlyGitWorktree(args []string) bool {
	if len(args) == 0 || args[0] != "list" {
		return false
	}
	for _, arg := range args[1:] {
		switch arg {
		case "-v", "--verbose", "--porcelain", "-z":
		default:
			return false
		}
	}
	return true
}

func (policy scope) safeReadonlyGitReflog(args []string, curCwd string) bool {
	if len(args) == 0 {
		return true
	}
	switch args[0] {
	case "list":
		return len(args) == 1
	case "exists":
		return len(args) == 2 && !strings.HasPrefix(args[1], "-") && policy.safeReadonlyGitArg(args[1], curCwd)
	case "expire", "delete", "drop", "write":
		return false
	case "show":
		args = args[1:]
	}
	return policy.safeReadonlyGit(append([]string{"log"}, args...), curCwd)
}

func gitArgEmbeddedPaths(arg string) []string {
	var out []string
	add := func(p string) {
		if p != "" {
			out = append(out, p)
		}
	}
	if strings.HasPrefix(arg, ":") {
		s := arg[1:]
		if strings.HasPrefix(s, "(") {
			if end := strings.IndexByte(s, ')'); end >= 0 {
				add(s[end+1:])
			}
		} else {
			// Short pathspec magic (:!, :^, :/) or stage syntax (:0:path).
			trimmed := strings.TrimLeft(s, "!^/")
			add(trimmed)
		}
	}
	for i := 0; i < len(arg); i++ {
		if arg[i] != ':' {
			continue
		}
		after := arg[i+1:]
		if after == "" {
			continue
		}
		if strings.HasPrefix(after, "(") {
			if end := strings.IndexByte(after, ')'); end >= 0 {
				add(after[end+1:])
				continue
			}
		}
		if i == 0 && strings.HasPrefix(after, "/") {
			add(strings.TrimLeft(after, "/"))
			continue
		}
		add(after)
	}
	return out
}

// safeReadonlyGitArg validates a non-flag git argument (revision, pathspec, or diff operand)
// so implicit --no-index paths (such as `git diff /dev/null /etc/passwd` or `.env`) and
// tilde/traversal/credential paths cannot escape the task workspace, while allowing quoted
// tracked-only git pathspecs (such as `git diff -- '*.go'`).
func (policy scope) safeReadonlyGitArg(arg, cwd string) bool {
	if arg == "" || strings.ContainsRune(arg, '\x00') || strings.HasPrefix(arg, "~") || strings.ContainsRune(arg, '$') {
		return false
	}
	if strings.ContainsRune(arg, '\\') || isUnsafeCrossOSOrUNCPath(arg) || hasWindowsDrivePrefix(arg) || readonlyGuardedTarget(arg, cwd) {
		return false
	}
	for _, seg := range strings.Split(normalizeReadonlySlash(arg), "/") {
		if seg == ".." || readonlyCredentialSegment(seg) {
			return false
		}
	}
	for _, sub := range gitArgEmbeddedPaths(arg) {
		if policy.local() && !policy.inWorkspace(sub, cwd) {
			return false
		}
		if strings.HasPrefix(sub, "~") || strings.ContainsRune(sub, '\\') || isUnsafeCrossOSOrUNCPath(sub) || hasWindowsDrivePrefix(sub) || readonlyGuardedTarget(sub, cwd) {
			return false
		}
		for _, seg := range strings.Split(normalizeReadonlySlash(sub), "/") {
			if seg == ".." || readonlyCredentialSegment(seg) {
				return false
			}
		}
	}
	return policy.inWorkspace(arg, cwd)
}

func ghShortValueFlags(cmd, sub string) string {
	switch cmd + " " + sub {
	case "pr view", "pr status", "issue view", "issue status":
		return "Rqt"
	case "pr diff":
		return "Re"
	case "pr list":
		return "RqtAaBHlLSs"
	case "pr checks":
		return "Rqti"
	case "issue list":
		return "RqtAalLSsm"
	case "repo view":
		return "qtb"
	case "repo list":
		return "qlLt"
	case "label list":
		return "RqLSt"
	case "search code", "search commits", "search issues", "search repos":
		return "RqLt"
	case "search prs":
		return "RqLBHt"
	case "run view":
		return "Rqtaj"
	case "run list":
		return "RqtbceLsuw"
	case "release list":
		return "RqtLO"
	case "release view":
		return "Rqt"
	case "workflow list":
		return "RqtL"
	case "workflow view":
		return "Rr"
	default:
		return ""
	}
}

func safeReadonlyGHStatus(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-e" || a == "-o" || a == "--exclude" || a == "--org":
			if i+1 >= len(args) {
				return false
			}
			i++
		case strings.HasPrefix(a, "--exclude=") || strings.HasPrefix(a, "--org="):
		case (strings.HasPrefix(a, "-e") || strings.HasPrefix(a, "-o")) && len(a) > 2:
		default:
			return false
		}
	}
	return true
}

func safeReadonlyGH(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if args[0] == "status" {
		return safeReadonlyGHStatus(args[1:])
	}
	if len(args) < 2 {
		return false
	}
	switch args[0] {
	case "pr":
		switch args[1] {
		case "view", "diff", "list", "status", "checks":
		default:
			return false
		}
	case "issue":
		switch args[1] {
		case "view", "list", "status":
		default:
			return false
		}
	case "repo":
		switch args[1] {
		case "view", "list":
		default:
			return false
		}
	case "label":
		if args[1] != "list" {
			return false
		}
	case "search":
		switch args[1] {
		case "code", "commits", "issues", "prs", "repos":
		default:
			return false
		}
	case "run", "release", "workflow":
		switch args[1] {
		case "view", "list":
		default:
			return false
		}
	default:
		return false
	}
	isRunList := args[0] == "run" && args[1] == "list"
	valFlags := ghShortValueFlags(args[0], args[1])
	for j := 2; j < len(args); j++ {
		a := args[j]
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "--") {
			flag, _, _ := strings.Cut(a, "=")
			if flag == "--web" || flag == "--output" || flag == "--watch" {
				return false
			}
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			short, _, _ := strings.Cut(a[1:], "=")
			for k := 0; k < len(short); k++ {
				ch := short[k]
				if (ch == 'w' && !isRunList) || ch == 'o' {
					return false
				}
				// Stop scanning only when a short flag actually takes a value for this subcommand
				// so boolean flags (e.g. `gh run view -e`) cannot skip a following --web/-w/--watch.
				if strings.ContainsRune(valFlags, rune(ch)) {
					if k == len(short)-1 && !strings.ContainsRune(a, '=') {
						if j+1 >= len(args) {
							return false
						}
						j++
					}
					break
				}
			}
		}
	}
	return true
}

func (policy scope) safeReadonlySearch(args []string, cwd string, isRG bool) bool {
	if readonlyGuardedDir(cwd) {
		return false
	}
	valueFlags := map[string]bool{
		"-e": true, "--regexp": true,
		"-A": true, "--after-context": true,
		"-B": true, "--before-context": true,
		"-C": true,
		"-m": true, "--max-count": true,
		"--label": true, "--binary-files": true,
		"-d": true, "--directories": true,
	}
	shortValueFlags := map[byte]bool{
		'A': true, 'B': true, 'C': true, 'm': true, 'd': true,
	}
	if isRG {
		for _, f := range []string{
			"-g", "--glob", "--iglob", "-t", "--type", "-T", "--type-not", "--type-add", "--type-clear",
			"--max-depth", "--maxdepth", "--max-columns", "--max-filesize", "--sort", "--sortr",
			"-j", "--threads", "--engine", "-E", "--encoding", "--color", "--colors", "--context", "--replace",
			"--field-context-separator", "--field-match-separator", "--context-separator", "--path-separator",
		} {
			valueFlags[f] = true
		}
		for _, ch := range []byte{'g', 't', 'T', 'E', 'r', 'M', 'j'} {
			shortValueFlags[ch] = true
		}
	} else {
		for _, f := range []string{"--include", "--exclude", "--exclude-dir", "--devices"} {
			valueFlags[f] = true
		}
		shortValueFlags['D'] = true
	}
	hasPatternFlag := false
	filesMode := false
	typeListMode := false
	var pos []string
	endOfFlags := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endOfFlags {
			if a == "--" {
				endOfFlags = true
				continue
			}
			if strings.HasPrefix(a, "--") {
				flag, _, hasVal := strings.Cut(a, "=")
				if isRG && (flag == "--files" || flag == "--type-list") {
					if hasVal {
						return false
					}
					if flag == "--files" {
						filesMode = true
					} else {
						typeListMode = true
					}
					continue
				}
				if matchesLongFlagPrefix(flag, "--file", len("--fil")) ||
					matchesLongFlagPrefix(flag, "--pre", len("--pre")) ||
					matchesLongFlagPrefix(flag, "--pre-glob", len("--pre-g")) ||
					matchesLongFlagPrefix(flag, "--search-zip", len("--search-z")) ||
					matchesLongFlagPrefix(flag, "--ignore-file", len("--ignore-f")) ||
					matchesLongFlagPrefix(flag, "--ignore-file-case-insensitive", len("--ignore-file-c")) ||
					matchesLongFlagPrefix(flag, "--exclude-from", len("--exclude-f")) ||
					matchesLongFlagPrefix(flag, "--hostname-bin", len("--hostname-b")) {
					return false
				}
				if isRG && (matchesLongFlagPrefix(flag, "--follow", len("--fol")) ||
					matchesLongFlagPrefix(flag, "--hidden", len("--hid")) ||
					matchesLongFlagPrefix(flag, "--no-ignore", len("--no-ig")) ||
					strings.HasPrefix(flag, "--no-ignore-") ||
					matchesLongFlagPrefix(flag, "--unrestricted", len("--unr"))) {
					return false
				}
				if !isRG && (matchesLongFlagPrefix(flag, "--file", len("--fi")) ||
					matchesLongFlagPrefix(flag, "--dereference-recursive", len("--der"))) {
					return false
				}
				if !isRG && flag != "--regexp" && matchesLongFlagPrefix(flag, "--regexp", 3) {
					return false
				}
				if flag == "--regexp" {
					hasPatternFlag = true
					if !hasVal {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					continue
				}
				if valueFlags[flag] && !hasVal {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
				continue
			}
			if strings.HasPrefix(a, "-") && len(a) > 1 {
				if a == "-e" {
					if i+1 >= len(args) {
						return false
					}
					hasPatternFlag = true
					i++
					continue
				}
				if valueFlags[a] {
					if i+1 >= len(args) {
						return false
					}
					i++
					continue
				}
				// Short flag bundle (e.g. -ni, -nE); stop at the first value-taking short flag
				// so attached flag values (e.g. -Tmake, -g'*.feature') are not misparsed as flags.
				bundle := a[1:]
				for j := 0; j < len(bundle); j++ {
					ch := bundle[j]
					if ch == 'f' || (isRG && (ch == 'z' || ch == 'L' || ch == 'u' || ch == '.')) || (!isRG && ch == 'R') {
						return false
					}
					if ch == 'e' {
						hasPatternFlag = true
						if j == len(bundle)-1 {
							if i+1 >= len(args) {
								return false
							}
							i++
						}
						break
					}
					if shortValueFlags[ch] {
						if j == len(bundle)-1 {
							if i+1 >= len(args) {
								return false
							}
							i++
						}
						break
					}
				}
				continue
			}
		}
		pos = append(pos, a)
	}
	if !filesMode && !typeListMode && !hasPatternFlag {
		if len(pos) == 0 {
			return false
		}
		pos = pos[1:]
	}
	if len(pos) == 0 && policy.local() {
		return policy.readPath(".", cwd, true)
	}
	for _, p := range pos {
		if !policy.readPath(p, cwd, true) {
			return false
		}
	}
	return true
}

func (policy scope) safeReadonlyFileTool(args []string, cwd string, noFollow, rejectFiles0, noDeref bool, valueFlags map[string]bool) bool {
	if readonlyGuardedDir(cwd) {
		return false
	}
	// GNU ls accepts recursive flags after paths. Collect all operands
	// before applying one traversal policy to the entire invocation.
	var operands []string
	recursive := false
	endOfFlags := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endOfFlags {
			if a == "--" {
				endOfFlags = true
				continue
			}
			if strings.HasPrefix(a, "--") {
				flag, _, hasVal := strings.Cut(a, "=")
				if noDeref && matchesLongFlagPrefix(flag, "--recursive", 3) {
					recursive = true
				}
				if noFollow && (matchesLongFlagPrefix(flag, "--follow", len("--f")) || matchesLongFlagPrefix(flag, "--pid", len("--p"))) {
					return false
				}
				if rejectFiles0 && matchesLongFlagPrefix(flag, "--files0-from", len("--f")) {
					return false
				}
				if noDeref && (strings.HasPrefix(flag, "--dereference") || matchesLongFlagPrefix(flag, "--dereference", len("--de"))) {
					return false
				}
				if valueFlags[flag] && !hasVal {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
				continue
			}
			if strings.HasPrefix(a, "-") && len(a) > 1 {
				if noFollow && strings.ContainsAny(a[1:], "fF") {
					return false
				}
				if noDeref && strings.Contains(a[1:], "R") {
					recursive = true
				}
				// -I and -w take a value on GNU ls but not on every BSD.
				// Do not let an ambiguous value hide the next option.
				if noDeref && strings.ContainsAny(a[1:], "Iw") && i+1 < len(args) && args[i+1] == "--" {
					return false
				}
				if noDeref && strings.ContainsAny(a[1:], "LH") {
					return false
				}
				if valueFlags[a] {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
				continue
			}
		}
		operands = append(operands, a)
	}
	for _, a := range operands {
		if !policy.readPath(a, cwd, recursive) {
			return false
		}
	}
	return !recursive || len(operands) > 0 || policy.readPath(".", cwd, true)
}

func (policy scope) safeReadonlyStrictFileTool(args []string, cwd, shortBool, shortVal string, longFlags, longInlineOK map[string]bool, maxFiles int) bool {
	if readonlyGuardedDir(cwd) {
		return false
	}
	type fileOperand struct {
		val      string
		afterEnd bool
	}
	var files []fileOperand
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			takesVal, ok := longFlags[key]
			if !ok {
				return false
			}
			if takesVal {
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			} else if inline && !longInlineOK[key] {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				ch := rune(arg[j])
				if strings.ContainsRune(shortBool, ch) {
					continue
				}
				if strings.ContainsRune(shortVal, ch) {
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					break
				}
				return false
			}
			continue
		}
		seenOperand = true
		files = append(files, fileOperand{val: arg, afterEnd: afterEnd})
	}
	if maxFiles >= 0 && len(files) > maxFiles {
		return false
	}
	for _, f := range files {
		if (f.afterEnd || f.val != "-") && !policy.workspacePath(f.val, cwd) {
			return false
		}
	}
	return true
}

func (policy scope) safeReadonlySort(args []string, cwd string) bool {
	// Rejects -o/--output, --compress-program, --files0-from, -T/--temporary-directory, --random-source.
	return policy.safeReadonlyStrictFileTool(args, cwd, "bdfgiMhnRrVcCmsuz", "ktS", map[string]bool{
		"--ignore-leading-blanks": false, "--dictionary-order": false, "--ignore-case": false,
		"--general-numeric-sort": false, "--ignore-nonprinting": false, "--month-sort": false,
		"--human-numeric-sort": false, "--numeric-sort": false, "--random-sort": false,
		"--reverse": false, "--version-sort": false, "--check": false, "--merge": false,
		"--stable": false, "--unique": false, "--zero-terminated": false,
		"--key": true, "--field-separator": true, "--buffer-size": true,
		"--batch-size": true, "--parallel": true, "--sort": true,
	}, map[string]bool{"--check": true}, -1)
}

func (policy scope) safeReadonlyUniq(args []string, cwd string) bool {
	// At most 1 positional operand: a second operand is an output file path.
	return policy.safeReadonlyStrictFileTool(args, cwd, "cdDiuz", "fsw", map[string]bool{
		"--count": false, "--repeated": false, "--all-repeated": false, "--group": false,
		"--ignore-case": false, "--unique": false, "--zero-terminated": false,
		"--skip-fields": true, "--skip-chars": true, "--check-chars": true,
	}, map[string]bool{"--all-repeated": true, "--group": true}, 1)
}

func (policy scope) safeReadonlyCut(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "nsz", "bcfd", map[string]bool{
		"--complement": false, "--only-delimited": false, "--zero-terminated": false,
		"--bytes": true, "--characters": true, "--fields": true, "--delimiter": true, "--output-delimiter": true,
	}, nil, -1)
}

func safeReadonlyTr(args []string) bool {
	posCount := 0
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			switch arg {
			case "--complement", "--delete", "--squeeze-repeats", "--truncate-set1":
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'c', 'C', 'd', 's', 't':
				default:
					return false
				}
			}
			continue
		}
		if strings.ContainsRune(arg, '\x00') {
			return false
		}
		seenOperand = true
		posCount++
	}
	return posCount >= 1 && posCount <= 2
}

func (policy scope) safeReadonlyNl(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "p", "bdfhilnsvw", map[string]bool{
		"--body-numbering": true, "--section-delimiter": true, "--footer-numbering": true,
		"--header-numbering": true, "--line-increment": true, "--join-blank-lines": true,
		"--number-format": true, "--no-renumber": false, "--number-separator": true,
		"--starting-line-number": true, "--number-width": true,
	}, nil, -1)
}

func (policy scope) safeReadonlyDiff(args []string, cwd string) bool {
	// File-to-file non-recursive diff only: rejects -r/--recursive, --from-file, --to-file, -X/--exclude-from.
	return policy.safeReadonlyStrictFileTool(args, cwd, "abBcdeEinpNqstuwyZ", "CUWLFI", map[string]bool{
		"--brief": false, "--report-identical-files": false, "--unified": false, "--context": false,
		"--minimal": false, "--ignore-case": false, "--ignore-space-change": false,
		"--ignore-all-space": false, "--ignore-blank-lines": false, "--ignore-trailing-space": false,
		"--ignore-tab-expansion": false, "--new-file": false,
		"--strip-trailing-cr": false, "--show-c-function": false, "--side-by-side": false,
		"--suppress-common-lines": false, "--text": false, "--expand-tabs": false,
		"--no-dereference": false, "--color": false,
		"--width": true, "--label": true, "--show-function-line": true, "--ignore-matching-lines": true,
		"--tabsize": true,
	}, map[string]bool{"--unified": true, "--context": true, "--color": true}, 2)
}

func (policy scope) safeReadonlyCmp(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "bls", "in", map[string]bool{
		"--print-bytes": false, "--verbose": false, "--quiet": false, "--silent": false,
		"--ignore-initial": true, "--bytes": true,
	}, nil, 2)
}

func (policy scope) safeReadonlyComm(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "123iz", "", map[string]bool{
		"--check-order": false, "--nocheck-order": false, "--total": false,
		"--zero-terminated": false, "--output-delimiter": true,
	}, nil, 2)
}

func (policy scope) safeReadonlyPaste(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "sz", "d", map[string]bool{
		"--serial": false, "--zero-terminated": false, "--delimiters": true,
	}, nil, -1)
}

func (policy scope) safeReadonlyTac(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "br", "s", map[string]bool{
		"--before": false, "--regex": false, "--separator": true,
	}, nil, -1)
}

func (policy scope) safeReadonlyFold(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "bs", "w", map[string]bool{
		"--bytes": false, "--spaces": false, "--width": true,
	}, nil, -1)
}

func (policy scope) safeReadonlyFmt(args []string, cwd string) bool {
	// Reject -p fail-closed: BSD/macOS fmt -p is boolean while GNU fmt -p takes a prefix argument; --prefix remains available.
	return policy.safeReadonlyStrictFileTool(args, cwd, "cstu", "wg", map[string]bool{
		"--crown-margin": false, "--split-only": false, "--tagged-paragraph": false, "--uniform-spacing": false,
		"--width": true, "--goal": true, "--prefix": true,
	}, nil, -1)
}

func (policy scope) safeReadonlyExpand(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "i", "t", map[string]bool{
		"--initial": false, "--tabs": true,
	}, nil, -1)
}

func (policy scope) safeReadonlyUnexpand(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "a", "t", map[string]bool{
		"--all": false, "--first-only": false, "--tabs": true,
	}, nil, -1)
}

func (policy scope) safeReadonlyStat(args []string, cwd string) bool {
	// Rejects -L/--dereference (symlink following) as well as -f and -t (whose arity differs between GNU and BSD/macOS stat).
	return policy.safeReadonlyStrictFileTool(args, cwd, "xsrln", "c", map[string]bool{
		"--format": true, "--printf": true, "--terse": false, "--file-system": false,
	}, nil, -1)
}

func (policy scope) safeReadonlyFile(args []string, cwd string) bool {
	// Rejects -L/--dereference, -f/--files-from, -m/--magic-file, -z/-Z/--uncompress, and -s/--special-files.
	return policy.safeReadonlyStrictFileTool(args, cwd, "biIhkN0", "", map[string]bool{
		"--brief": false, "--mime": false, "--mime-type": false, "--mime-encoding": false,
		"--no-dereference": false, "--keep-going": false, "--no-pad": false, "--print0": false,
	}, nil, -1)
}

func (policy scope) safeReadonlyChecksum(args []string, cwd string, isShasum bool) bool {
	// Hashing workspace files only: rejects -c/--check (which reads paths from inside the checksum file).
	if isShasum {
		return policy.safeReadonlyStrictFileTool(args, cwd, "btU0", "a", map[string]bool{
			"--algorithm": true, "--binary": false, "--text": false,
			"--UNIVERSAL": false, "--01": false, "--tag": false,
		}, nil, -1)
	}
	return policy.safeReadonlyStrictFileTool(args, cwd, "btz", "", map[string]bool{
		"--binary": false, "--text": false, "--tag": false, "--zero": false,
	}, nil, -1)
}

func safeReadonlyPathNameUtil(cmd string, args []string) bool {
	multi := false
	posCount := 0
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--zero":
				if inline {
					return false
				}
			case "--multiple":
				if cmd != "basename" || inline {
					return false
				}
				multi = true
			case "--suffix":
				if cmd != "basename" {
					return false
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
				multi = true
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'z':
				case 'a':
					if cmd != "basename" {
						return false
					}
					multi = true
				case 's':
					if cmd != "basename" {
						return false
					}
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					multi = true
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		if strings.ContainsRune(arg, '\x00') {
			return false
		}
		seenOperand = true
		posCount++
	}
	if posCount == 0 {
		return false
	}
	if cmd == "basename" && !multi && posCount > 2 {
		return false
	}
	return true
}

func safeReadonlyUname(args []string) bool {
	for _, arg := range args {
		if strings.HasPrefix(arg, "--") {
			switch arg {
			case "--all", "--kernel-name", "--nodename", "--kernel-release",
				"--kernel-version", "--machine", "--processor",
				"--hardware-platform", "--operating-system":
			default:
				return false
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				if !strings.ContainsRune("asnrvmpio", rune(arg[j])) {
					return false
				}
			}
			continue
		}
		return false
	}
	return true
}

func safeReadonlySysInfo(cmd string, args []string) bool {
	switch cmd {
	case "whoami":
		return len(args) == 0
	case "uptime":
		for _, arg := range args {
			if strings.HasPrefix(arg, "--") {
				if arg != "--pretty" && arg != "--since" {
					return false
				}
				continue
			}
			if strings.HasPrefix(arg, "-") && len(arg) > 1 {
				for j := 1; j < len(arg); j++ {
					if arg[j] != 'p' && arg[j] != 's' {
						return false
					}
				}
				continue
			}
			return false
		}
		return true
	case "nproc":
		for i := 0; i < len(args); i++ {
			arg := args[i]
			if arg == "--all" {
				continue
			}
			if key, val, inline := strings.Cut(arg, "="); key == "--ignore" {
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val == "" {
					return false
				}
				for j := 0; j < len(val); j++ {
					if val[j] < '0' || val[j] > '9' {
						return false
					}
				}
				continue
			}
			return false
		}
		return true
	default:
		return false
	}
}

func safeReadonlyDate(args []string) bool {
	seenFormat := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.ContainsRune(a, '\x00') {
			return false
		}
		switch {
		case strings.HasPrefix(a, "+"):
			if seenFormat {
				return false
			}
			seenFormat = true
		case a == "-u" || a == "-R" || a == "--utc" || a == "--universal" || a == "--rfc-email":
		case a == "-I" || a == "--iso-8601":
		case strings.HasPrefix(a, "-I"):
			switch strings.TrimPrefix(a, "-I") {
			case "date", "hours", "minutes", "seconds", "ns":
			default:
				return false
			}
		case strings.HasPrefix(a, "--iso-8601="):
			switch strings.TrimPrefix(a, "--iso-8601=") {
			case "date", "hours", "minutes", "seconds", "ns":
			default:
				return false
			}
		case strings.HasPrefix(a, "--rfc-3339="):
			switch strings.TrimPrefix(a, "--rfc-3339=") {
			case "date", "seconds", "ns":
			default:
				return false
			}
		case a == "--rfc-3339":
			if i+1 >= len(args) {
				return false
			}
			i++
			switch args[i] {
			case "date", "seconds", "ns":
			default:
				return false
			}
		default:
			return false
		}
	}
	return true
}

func safeReadonlyHostname(args []string) bool {
	if len(args) == 0 {
		return true
	}
	if len(args) != 1 {
		return false
	}
	switch args[0] {
	case "-s", "-f", "-d", "-i", "-I", "-a",
		"--short", "--fqdn", "--domain", "--ip-address", "--all-ip-addresses", "--alias":
		return true
	default:
		return false
	}
}

func safeReadonlyID(args []string) bool {
	for _, arg := range args {
		if strings.HasPrefix(arg, "--") {
			switch arg {
			case "--user", "--group", "--groups", "--name", "--real":
			default:
				return false
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				if !strings.ContainsRune("ugGnr", rune(arg[j])) {
					return false
				}
			}
			continue
		}
		return false
	}
	return true
}

func safeReadonlyEcho(args []string) bool {
	for _, a := range args {
		if strings.ContainsRune(a, '\x00') {
			return false
		}
	}
	return true
}

func safeReadonlyPrintf(args []string) bool {
	if len(args) == 0 {
		return false
	}
	for _, a := range args {
		if strings.ContainsRune(a, '\x00') {
			return false
		}
	}
	if args[0] == "--" {
		args = args[1:]
		if len(args) == 0 {
			return false
		}
	} else if strings.HasPrefix(args[0], "-") && args[0] != "-" {
		// Reject any leading option (including bash/zsh -v variable assignment and zsh -s/-u/-p flags).
		return false
	}
	fmtStr := args[0]
	var specs []byte
	for i := 0; i < len(fmtStr); i++ {
		if fmtStr[i] == '\\' {
			i++
			if i >= len(fmtStr) {
				return false
			}
			switch fmtStr[i] {
			case '\\', 'a', 'b', 'f', 'n', 'r', 't', 'v', 'e', 'E', '"', '\'':
				continue
			default:
				// Reject \u, \U, \x, octal \0-\7, \c, etc. (zsh/ksh expand \u0025/\U00000025 to '%' before directive parsing).
				return false
			}
		}
		if fmtStr[i] != '%' {
			continue
		}
		i++
		if i >= len(fmtStr) {
			return false
		}
		if fmtStr[i] == '%' {
			continue
		}
		for i < len(fmtStr) && strings.IndexByte("-+ #0", fmtStr[i]) >= 0 {
			i++
		}
		for i < len(fmtStr) && fmtStr[i] >= '0' && fmtStr[i] <= '9' {
			i++
		}
		if i < len(fmtStr) && fmtStr[i] == '.' {
			i++
			for i < len(fmtStr) && fmtStr[i] >= '0' && fmtStr[i] <= '9' {
				i++
			}
		}
		if i >= len(fmtStr) {
			return false
		}
		switch fmtStr[i] {
		case 's', 'b', 'c', 'q', 'd', 'i', 'o', 'u', 'x', 'X', 'e', 'E', 'f', 'F', 'g', 'G':
			specs = append(specs, fmtStr[i])
		default:
			// Reject %n (variable write/RCE in zsh/ksh), dynamic * width/precision, %m$ positional args, and unknown specifiers.
			return false
		}
	}
	if len(specs) == 0 {
		return true
	}
	for idx, arg := range args[1:] {
		switch specs[idx%len(specs)] {
		case 's', 'b', 'c', 'q':
		case 'd', 'i', 'o', 'u', 'x', 'X':
			if !isPlainNumberLiteral(arg, false) {
				return false
			}
		default:
			if !isPlainNumberLiteral(arg, true) {
				return false
			}
		}
	}
	return true
}

func isPlainNumberLiteral(s string, allowDot bool) bool {
	if s == "" {
		return false
	}
	i := 0
	if s[0] == '+' || s[0] == '-' {
		i++
	}
	digits := 0
	seenDot := false
	for ; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			digits++
			continue
		}
		if allowDot && c == '.' && !seenDot {
			seenDot = true
			continue
		}
		return false
	}
	return digits > 0
}

func normalizeReadonlySlash(p string) string {
	return strings.ReplaceAll(filepath.ToSlash(p), "\\", "/")
}

func hasWindowsDrivePrefix(p string) bool {
	return len(p) >= 2 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':'
}

func isUnsafeCrossOSOrUNCPath(arg string) bool {
	if strings.HasPrefix(arg, `\`) {
		return true
	}
	norm := normalizeReadonlySlash(arg)
	if strings.HasPrefix(norm, "//") {
		return true
	}
	if strings.HasPrefix(norm, "/") && !filepath.IsAbs(arg) {
		return true
	}
	return false
}

func readonlyGuardedTarget(arg, cwd string) bool {
	normArg := normalizeReadonlySlash(arg)
	if readonlyGuardedDir(normArg) {
		return true
	}
	if cwd != "" && !filepath.IsAbs(arg) && !strings.HasPrefix(normArg, "/") {
		if readonlyGuardedDir(normalizeReadonlySlash(cwd) + "/" + normArg) {
			return true
		}
	}
	return false
}

func validPathSyntax(arg, cwd string, allowParent bool) bool {
	if arg == "" || strings.ContainsRune(arg, '\x00') {
		return false
	}
	if strings.HasPrefix(arg, "~") || strings.ContainsAny(arg, "*?[]{}$") || hasWindowsDrivePrefix(arg) || isUnsafeCrossOSOrUNCPath(arg) {
		return false
	}
	if readonlyGuardedDir(cwd) || readonlyGuardedTarget(arg, cwd) {
		return false
	}
	for _, seg := range strings.Split(normalizeReadonlySlash(arg), "/") {
		if (!allowParent && seg == "..") || readonlyCredentialSegment(seg) {
			return false
		}
	}
	return true
}

func (policy scope) workspacePath(arg, cwd string) bool {
	return validPathSyntax(arg, cwd, false) && policy.inWorkspace(arg, cwd)
}

func readonlyGuardedDir(dir string) bool {
	if dir == "" {
		return false
	}
	slash := strings.ToLower(path.Clean(normalizeReadonlySlash(dir)))
	if slash == ".config/gh" || strings.HasPrefix(slash, ".config/gh/") ||
		strings.HasSuffix(slash, "/.config/gh") || strings.Contains(slash, "/.config/gh/") ||
		slash == ".config/gcloud" || strings.HasPrefix(slash, ".config/gcloud/") ||
		strings.HasSuffix(slash, "/.config/gcloud") || strings.Contains(slash, "/.config/gcloud/") {
		return true
	}
	for _, seg := range strings.Split(slash, "/") {
		if readonlyCredentialSegment(seg) {
			return true
		}
	}
	return false
}

func readonlyCredentialSegment(seg string) bool {
	n := strings.ToLower(seg)
	switch {
	case n == "", n == ".":
		return false
	case n == ".env", strings.HasPrefix(n, ".env."), strings.HasSuffix(n, ".env"),
		strings.HasSuffix(n, ".cred"), strings.HasSuffix(n, ".creds"),
		strings.HasSuffix(n, ".pem"), strings.HasSuffix(n, ".key"),
		strings.HasSuffix(n, ".p12"), strings.HasSuffix(n, ".pfx"),
		strings.HasSuffix(n, ".keychain"), strings.HasSuffix(n, ".keychain-db"),
		strings.HasPrefix(n, "id_rsa"), strings.HasPrefix(n, "id_ed25519"), strings.HasPrefix(n, "id_ecdsa"),
		n == "hub.json", n == "credentials.json", n == "auth.json", n == "secrets.json", n == "admin.cred",
		n == ".netrc", n == ".npmrc", n == ".pypirc", n == ".git-credentials", n == "hosts.yml",
		n == ".ssh", n == ".aws", n == ".gnupg", n == ".docker", n == ".kube",
		n == ".persona", n == compat.StateDir, n == ".claude", n == ".codex", n == ".claude.json",
		strings.Contains(n, "launcher-settings"):
		return true
	}
	return false
}
