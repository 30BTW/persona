package writeboundary

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

func (c *shellCheck) invoke(words []shellWord, state *shellState, depth int) {
	if c.first.Action() != Pass || len(words) == 0 {
		return
	}
	if depth > maxShellDepth || words[0].dynamic || words[0].text == "" {
		c.refuse("unverified shell executable", words[0].text)
		return
	}
	name := strings.TrimPrefix(words[0].text, "=") // zsh's =name expands to an executable on PATH.
	executable := filepath.Base(name)
	if executable != name && !trustedExecutableLocation(filepath.Dir(name)) {
		c.refuse("unverified shell executable", name)
		return
	}
	args := words[1:]
	switch executable {
	case "git":
		if sub, ok := readOnlyGit(args); !ok {
			c.refuse("Git command can write", "git "+sub)
		}
	case "gh":
		if !readOnlyGH(args) {
			c.refuse("unverified GitHub CLI command", operation("gh", args))
		}
	case "sh", "bash", "dash", "zsh", "ksh":
		if len(args) < 2 || args[0].dynamic || args[1].dynamic || !slices.Contains([]string{"-c", "-lc", "-cl"}, args[0].text) {
			c.refuse("unverified shell script", executable)
			return
		}
		child := state.fork()
		// A new shell reads inherited environment. Local constants from the parent are not necessarily exported.
		child.vars = map[string]string{"HOME": c.home}
		if state.vars["HOME"] != c.home {
			delete(child.vars, "HOME")
		}
		c.script(args[1].text, child, depth+1)
	case "eval":
		if dynamicWords(args) {
			c.refuse("unverified shell script", executable)
			return
		}
		c.script(strings.Join(wordValues(args), " "), state, depth+1)
	case "command", "builtin", "exec", "nohup", "nice":
		if len(args) > 0 && args[0].text == "--" && !args[0].dynamic {
			args = args[1:]
		}
		if executable == "command" && len(args) > 0 && !args[0].dynamic && (args[0].text == "-v" || args[0].text == "-V") {
			return
		}
		if len(args) != 0 {
			c.invoke(args, state, depth+1)
		}
	case "env":
		c.environment(args, state, depth)
	case "cd":
		c.changeDirectory(args, state)
	case "echo", "true", "false", "test", "[", ":":
		return
	case "printf":
		if len(args) > 0 && (args[0].dynamic || strings.HasPrefix(args[0].text, "-v")) {
			c.refuse("unverified shell variable write", executable)
		}
	case "tee", "touch", "mkdir", "rmdir", "rm", "mv", "cp", "sed":
		c.fileCommand(executable, args, state)
	default:
		if !readOnlyUtility(executable, args) {
			c.refuse("unverified shell command", executable)
		}
	}
}

func trustedExecutableLocation(dir string) bool {
	return slices.Contains([]string{"/bin", "/sbin", "/usr/bin", "/usr/sbin", "/usr/local/bin", "/opt/homebrew/bin"}, dir)
}

func wordValues(words []shellWord) []string {
	values := make([]string, len(words))
	for i, word := range words {
		values[i] = word.text
	}
	return values
}

func dynamicWords(words []shellWord) bool {
	return slices.ContainsFunc(words, func(word shellWord) bool { return word.dynamic })
}

func operation(executable string, words []shellWord) string {
	var names []string
	for _, word := range words {
		if word.dynamic || strings.HasPrefix(word.text, "-") {
			break
		}
		names = append(names, word.text)
		if len(names) == 2 {
			break
		}
	}
	return strings.TrimSpace(executable + " " + strings.Join(names, " "))
}

func (c *shellCheck) environment(args []shellWord, state *shellState, depth int) {
	unsetVar := func(name string) bool {
		if !shellName.MatchString(name) {
			c.refuse("unverified environment wrapper", "env")
			return false
		}
		if name == "HOME" {
			state = state.fork()
			delete(state.vars, "HOME")
		}
		return true
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg.dynamic {
			c.refuse("unverified environment wrapper", "env")
			return
		}
		if arg.text == "--" {
			c.invoke(args[i+1:], state.fork(), depth+1)
			return
		}
		if arg.text == "-i" || arg.text == "--ignore-environment" {
			state = state.fork()
			delete(state.vars, "HOME")
			continue
		}
		if arg.text == "-u" || arg.text == "--unset" {
			if i+1 >= len(args) || args[i+1].dynamic {
				c.refuse("unverified environment wrapper", "env")
				return
			}
			i++
			if !unsetVar(args[i].text) {
				return
			}
			continue
		}
		if varName, ok := strings.CutPrefix(arg.text, "--unset="); ok {
			if !unsetVar(varName) {
				return
			}
			continue
		}
		if strings.HasPrefix(arg.text, "-u") && len(arg.text) > 2 {
			if !unsetVar(arg.text[2:]) {
				return
			}
			continue
		}
		name, _, assignment := strings.Cut(arg.text, "=")
		if assignment && shellName.MatchString(name) {
			if executableSetting(name) || name == "HOME" {
				c.refuse("shell execution configuration", name)
				return
			}
			continue
		}
		c.invoke(args[i:], state.fork(), depth+1)
		return
	}
}

var shellName = lazyre.New(`^[A-Za-z_][A-Za-z_0-9]*$`)

// readOnlyGit accepts known subcommands and declines shell/config execution and file output options even on reads.
// An unrecognized subcommand can be a configured alias, including a shell alias.
func readOnlyGit(words []shellWord) (string, bool) {
	if dynamicWords(words) {
		return "with unresolved arguments", false
	}
	args := wordValues(words)
	for len(args) > 0 {
		option, _, inline := strings.Cut(args[0], "=")
		switch option {
		case "--no-pager", "--no-optional-locks", "--no-replace-objects", "--literal-pathspecs", "--no-literal-pathspecs", "--no-lazy-fetch":
			args = args[1:]
		case "--version", "--help", "-v":
			return option, len(args) == 1
		case "-C", "--git-dir", "--work-tree", "--namespace":
			args = args[1:]
			if !inline && len(args) > 0 {
				args = args[1:]
			}
		default:
			return args[0], gitSubcommandReadOnly(args[0], args[1:])
		}
	}
	return "", true
}

type gitFlagPrefix struct {
	flag   string
	minLen int
}

var gitExecOrOutputFlags = []gitFlagPrefix{
	{"--output", len("--out")},
	{"--ext-diff", len("--ext")},
	{"--external-diff", len("--ext")},
	{"--textconv", len("--textc")},
	{"--open-files-in-pager", len("--op")},
	{"--exec", len("--exe")},
	{"--exec-path", len("--exec-p")},
}

func gitSubcommandReadOnly(sub string, args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		flag, _, _ := strings.Cut(arg, "=")
		if strings.HasPrefix(flag, "--") && slices.ContainsFunc(gitExecOrOutputFlags, func(unsafe gitFlagPrefix) bool {
			return len(flag) >= unsafe.minLen && strings.HasPrefix(unsafe.flag, flag)
		}) {
			return false
		}
		if sub == "grep" && strings.HasPrefix(flag, "-O") {
			return false
		}
	}
	switch sub {
	case "status", "log", "diff", "show", "rev-parse", "ls-files", "blame", "merge-base", "describe", "ls-tree", "grep", "rev-list":
		return true
	case "branch":
		return refList(args, []string{"-a", "--all", "-r", "--remotes", "-v", "-vv", "--verbose", "--show-current"})
	case "tag":
		return refList(args, nil)
	case "worktree":
		return len(args) > 0 && args[0] == "list"
	case "stash":
		return len(args) > 0 && (args[0] == "list" || args[0] == "show")
	}
	return false
}

func refList(args, extras []string) bool {
	list := len(args) == 0
	for _, arg := range args {
		switch arg {
		case "-l", "--list":
			list = true
		case "--":
			return list
		default:
			flag, _, inline := strings.Cut(arg, "=")
			if slices.Contains(extras, arg) {
				list = true
			} else if strings.HasPrefix(arg, "-") && !(inline && slices.Contains([]string{"--format", "--sort", "--color"}, flag)) {
				return false
			} else if !list {
				// A positional name without --list creates a ref.
				return false
			}
		}
	}
	return list
}

func readOnlyGH(words []shellWord) bool {
	if dynamicWords(words) || len(words) < 2 {
		return false
	}
	args := wordValues(words)
	for _, arg := range args[2:] {
		flag, _, _ := strings.Cut(arg, "=")
		if flag == "--web" || flag == "-w" {
			return false
		}
	}
	switch args[0] + " " + args[1] {
	case "pr view", "pr list", "pr status", "pr diff", "pr checks",
		"issue view", "issue list", "issue status", "repo view", "repo list",
		"run view", "run list", "workflow view", "workflow list", "release view", "release list":
		return true
	}
	return false
}

func readOnlyUtility(command string, args []shellWord) bool {
	switch command {
	case "cat", "head", "tail", "ls", "pwd", "wc", "nl", "cut", "tr", "basename", "dirname", "realpath",
		"stat", "file", "uname", "whoami", "id", "which", "whereis", "type", "readlink", "diff", "cmp",
		"sha1sum", "sha256sum", "sha512sum", "shasum", "md5sum", "md5", "cksum",
		"paste", "hexdump", "od", "nproc", "uptime", "free", "df", "du", "ps", "pgrep":
		return true
	case "date":
		return safeDate(args)
	}
	if dynamicWords(args) {
		return false
	}
	values := wordValues(args)
	switch command {
	case "rg", "grep", "egrep", "fgrep":
		return readOnlyGrepArgs(values)
	case "sort":
		_, ok := fileOperandsWithShortArgs(args, "bcdfghiMmnRrsuVz", "kt", []string{"--reverse", "--unique", "--numeric-sort"})
		return ok
	case "uniq":
		paths, ok := uniqReadOnlyOperands(args)
		return ok && len(paths) <= 1
	case "find":
		return lacksOptionPrefix(values, "-delete", "-exec", "-ok", "-fprint", "-fprintf", "-fls")
	case "jq":
		return lacksOptionPrefix(values, "--run-tests")
	case "tree":
		_, ok := fileOperandsWithShortArgs(args, "aAdDfFiJlnNpqQrstuUx", "LIP", nil)
		return ok
	case "column", "fold", "expand", "unexpand", "fmt", "rev", "strings", "tac", "comm":
		return true
	}
	return false
}

func uniqReadOnlyOperands(args []shellWord) ([]shellWord, bool) {
	var paths []shellWord
	options := true
	for i := 0; i < len(args); i++ {
		word := args[i]
		if word.dynamic {
			return nil, false
		}
		if options && strings.HasPrefix(word.text, "-") && word.text != "-" {
			switch {
			case word.text == "--":
				options = false
			case strings.HasPrefix(word.text, "--"):
				flag, val, inline := strings.Cut(word.text, "=")
				switch flag {
				case "--count", "--repeated", "--ignore-case", "--unique", "--zero-terminated":
					if inline {
						return nil, false
					}
				case "--all-repeated":
					if inline && val != "none" && val != "prepend" && val != "separate" {
						return nil, false
					}
				case "--skip-fields", "--skip-chars", "--check-chars":
					if inline {
						if val == "" {
							return nil, false
						}
					} else {
						if i+1 >= len(args) || args[i+1].dynamic {
							return nil, false
						}
						i++
					}
				default:
					return nil, false
				}
			default:
				flags := word.text[1:]
				for j := 0; j < len(flags); j++ {
					ch := flags[j]
					if strings.IndexByte("cdDiuz", ch) >= 0 {
						continue
					}
					if strings.IndexByte("fsw", ch) >= 0 {
						if j+1 == len(flags) {
							if i+1 >= len(args) || args[i+1].dynamic {
								return nil, false
							}
							i++
						}
						break
					}
					return nil, false
				}
			}
		} else {
			paths = append(paths, word)
		}
	}
	return paths, true
}

func readOnlyGrepArgs(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return true
		}
		if arg == "-e" || arg == "--regexp" {
			i++
			continue
		}
		flag, _, inline := strings.Cut(arg, "=")
		if flag == "--pre" || flag == "--pre-glob" || (inline && flag == "--engine") {
			return false
		}
	}
	return true
}

func safeDate(args []shellWord) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg.dynamic || arg.text == "" {
			return false
		}
		switch {
		case arg.text == "-u", arg.text == "--utc", arg.text == "--universal",
			arg.text == "-R", arg.text == "--rfc-email",
			strings.HasPrefix(arg.text, "+"):
			continue
		case strings.HasPrefix(arg.text, "-I"):
			if validDateISOFormat(strings.TrimPrefix(arg.text, "-I")) {
				continue
			}
			return false
		case arg.text == "--iso-8601":
			continue
		case strings.HasPrefix(arg.text, "--iso-8601="):
			if validDateISOFormat(strings.TrimPrefix(arg.text, "--iso-8601=")) {
				continue
			}
			return false
		case strings.HasPrefix(arg.text, "--rfc-3339="):
			switch strings.TrimPrefix(arg.text, "--rfc-3339=") {
			case "date", "seconds", "ns":
				continue
			}
			return false
		case arg.text == "--rfc-3339":
			if i+1 >= len(args) || args[i+1].dynamic {
				return false
			}
			i++
			switch args[i].text {
			case "date", "seconds", "ns":
				continue
			}
			return false
		default:
			return false
		}
	}
	return true
}

func validDateISOFormat(format string) bool {
	switch format {
	case "", "d", "date", "h", "hours", "m", "minutes", "s", "seconds", "n", "ns":
		return true
	default:
		return false
	}
}

func lacksOptionPrefix(args []string, prefixes ...string) bool {
	for _, arg := range args {
		for _, prefix := range prefixes {
			if strings.HasPrefix(arg, prefix) {
				return false
			}
		}
	}
	return true
}
