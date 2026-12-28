package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/shellread"
)

// EvaluateOSSandboxBash evaluates a Bash tool invocation when the runtime already enforces
// an OS-level read-only filesystem sandbox (such as Landlock, Seatbelt, or Agy readonly_sandbox).
// Rather than re-running a brittle static command allowlist on top of the kernel sandbox,
// it enforces only the two non-filesystem redlines that an OS read-only mount cannot prevent:
//  1. Raw personad JSON-RPC/stdio bypass attempts (PersonadJSONRPCBypass).
//  2. Reads of protected credential/secret paths (.ssh, .aws, .persona/hub.json, .env, *.pem, etc.).
func EvaluateOSSandboxBash(toolInput json.RawMessage, cwd string, stateDirs ...string) Verdict {
	rawCmd, ok := shellread.InputCommand(toolInput, false)
	if !ok {
		return Verdict{Code: "deny_command_unproven", Subject: "Bash"}
	}
	var line string
	if json.Unmarshal(rawCmd, &line) != nil || strings.TrimSpace(line) == "" {
		return Verdict{Code: "deny_command_unproven", Subject: "Bash"}
	}
	if shellread.PersonadJSONRPCBypass(line) {
		return Verdict{Code: "deny_shell_syntax", Subject: "personad"}
	}
	// Commands already proven read-only by the AST-verified static classifier (with shell
	// globs disabled so unquoted globs on non-file utilities still hit the path scanner)
	// understand argument roles (jq field paths, search patterns, regexes, --grep) and
	// validate every actual file/redirect operand against protected and credential paths.
	if evaluateStaticForOSSandbox(toolInput, cwd, stateDirs...).Allowed {
		return Verdict{Allowed: true}
	}
	if osSandboxCommandTouchesProtected(line, cwd, stateDirs...) {
		return Verdict{Code: "deny_protected_path", Subject: "Bash"}
	}
	return Verdict{Allowed: true}
}

func evaluateStaticForOSSandbox(toolInput json.RawMessage, cwd string, stateDirs ...string) Verdict {
	policy, ok := localScope(cwd, stateDirs...)
	if !ok {
		return Verdict{Code: "deny_protected_path", Subject: "Bash"}
	}
	policy.logicalRoot = cwd
	return policy.evaluatePathsWithGlob(toolInput, policy.root, nil, func(file string) bool {
		return workspaceFile(file, policy.root)
	}, false)
}

func isHarmlessDevicePath(p string) bool {
	switch filepath.ToSlash(filepath.Clean(p)) {
	case "/dev/null", "/dev/stdin", "/dev/stdout", "/dev/stderr", "/dev/zero":
		return true
	}
	return false
}

const (
	osSandboxMaxBraceExpansions = 32
	osSandboxMaxGlobMatches     = 256
)

type osSandboxWord struct {
	text             string
	hasUnquotedGlob  bool
	hasUnquotedBrace bool
}

func isOSSandboxWordSep(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', ';', '|', '&', '(', ')', '<', '>', '`':
		return true
	}
	return false
}

// extractOSSandboxShellWords reconstructs shell words by merging adjacent quoted,
// ANSI-C ($'...'), and backslash-escaped segments so quote-splitting (.""env),
// escapes (.\env), and hex/octal $'...' sequences cannot hide protected paths.
func extractOSSandboxShellWords(line string) []osSandboxWord {
	var words []osSandboxWord
	n := len(line)
	for i := 0; i < n; {
		for i < n && isOSSandboxWordSep(line[i]) {
			i++
		}
		if i >= n {
			break
		}
		var b strings.Builder
		var w osSandboxWord
		for i < n && !isOSSandboxWordSep(line[i]) {
			c := line[i]
			switch c {
			case '\\':
				if i+1 < n {
					if line[i+1] == '\n' {
						i += 2
						continue
					}
					b.WriteByte(line[i+1])
					i += 2
				} else {
					b.WriteByte(c)
					i++
				}
			case '\'':
				i++
				for i < n && line[i] != '\'' {
					b.WriteByte(line[i])
					i++
				}
				if i < n {
					i++
				}
			case '"':
				i++
				for i < n && line[i] != '"' {
					if line[i] == '\\' && i+1 < n {
						next := line[i+1]
						if next == '"' || next == '\\' || next == '$' || next == '`' {
							b.WriteByte(next)
							i += 2
							continue
						}
						if next == '\n' {
							i += 2
							continue
						}
					}
					b.WriteByte(line[i])
					i++
				}
				if i < n {
					i++
				}
			case '$':
				if i+1 < n && line[i+1] == '\'' {
					i += 2
					i = decodeANSICQuoted(line, i, &b)
					continue
				}
				b.WriteByte(c)
				i++
			default:
				if c == '*' || c == '?' || c == '[' {
					w.hasUnquotedGlob = true
				} else if c == '{' {
					w.hasUnquotedBrace = true
				}
				b.WriteByte(c)
				i++
			}
		}
		w.text = b.String()
		if w.text != "" {
			words = append(words, w)
		}
	}
	return words
}

func decodeANSICQuoted(s string, i int, b *strings.Builder) int {
	n := len(s)
	for i < n && s[i] != '\'' {
		if s[i] != '\\' || i+1 >= n {
			b.WriteByte(s[i])
			i++
			continue
		}
		i++
		switch s[i] {
		case 'a':
			b.WriteByte('\a')
			i++
		case 'b':
			b.WriteByte('\b')
			i++
		case 'e', 'E':
			b.WriteByte(0x1b)
			i++
		case 'f':
			b.WriteByte('\f')
			i++
		case 'n':
			b.WriteByte('\n')
			i++
		case 'r':
			b.WriteByte('\r')
			i++
		case 't':
			b.WriteByte('\t')
			i++
		case 'v':
			b.WriteByte('\v')
			i++
		case '\\', '\'', '"', '?':
			b.WriteByte(s[i])
			i++
		case 'x':
			i++
			start := i
			for i < n && i-start < 2 && isHexDigit(s[i]) {
				i++
			}
			if i > start {
				if v, err := strconv.ParseUint(s[start:i], 16, 8); err == nil {
					b.WriteByte(byte(v))
				}
			} else {
				b.WriteString(`\x`)
			}
		case 'u', 'U':
			maxLen := 4
			if s[i] == 'U' {
				maxLen = 8
			}
			esc := s[i]
			i++
			start := i
			for i < n && i-start < maxLen && isHexDigit(s[i]) {
				i++
			}
			if i > start {
				if v, err := strconv.ParseUint(s[start:i], 16, 32); err == nil {
					b.WriteRune(rune(v))
				}
			} else {
				b.WriteByte('\\')
				b.WriteByte(esc)
			}
		case '0', '1', '2', '3', '4', '5', '6', '7':
			start := i
			for i < n && i-start < 3 && s[i] >= '0' && s[i] <= '7' {
				i++
			}
			if v, err := strconv.ParseUint(s[start:i], 8, 8); err == nil {
				b.WriteByte(byte(v))
			}
		default:
			b.WriteByte('\\')
			b.WriteByte(s[i])
			i++
		}
	}
	if i < n && s[i] == '\'' {
		i++
	}
	return i
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// expandOSSandboxBraces expands simple bash comma-brace expressions ({a,b}) up to
// a bounded budget so patterns like .{e,x}nv or ~/.{ssh,aws}/id_ed25519 are checked.
func expandOSSandboxBraces(word string, depth int) []string {
	if depth > 2 {
		return []string{word}
	}
	open := strings.IndexByte(word, '{')
	if open < 0 {
		return []string{word}
	}
	level := 0
	closeIdx := -1
	var parts []string
	partStart := open + 1
	for i := open; i < len(word); i++ {
		switch word[i] {
		case '{':
			level++
		case '}':
			level--
			if level == 0 {
				parts = append(parts, word[partStart:i])
				closeIdx = i
			}
		case ',':
			if level == 1 {
				parts = append(parts, word[partStart:i])
				partStart = i + 1
			}
		}
		if closeIdx >= 0 {
			break
		}
	}
	if closeIdx < 0 || len(parts) < 2 {
		return []string{word}
	}
	prefix := word[:open]
	suffix := word[closeIdx+1:]
	out := make([]string, 0, min(len(parts), osSandboxMaxBraceExpansions))
	for _, p := range parts {
		for _, expanded := range expandOSSandboxBraces(prefix+p+suffix, depth+1) {
			out = append(out, expanded)
			if len(out) >= osSandboxMaxBraceExpansions {
				return out
			}
		}
	}
	return out
}

func osSandboxCommandTouchesProtected(line, cwd string, stateDirs ...string) bool {
	policy := scope{rootHint: cwd}
	if cwd != "" {
		if loc, ok := localScope(cwd, stateDirs...); ok {
			policy = loc
		} else if readonlyGuardedDir(policy.mask(cwd)) {
			return true
		}
	}
	home, _ := os.UserHomeDir()
	checkStateDirs := func(target, phys string, hasPhys bool) bool {
		for _, dir := range stateDirs {
			if dir == "" {
				continue
			}
			resolvedDir := dir
			if p, ok := physicalPath(dir); ok {
				resolvedDir = p
			}
			inManagedRoot := policy.local() && policy.managedStateFor(policy.root) == resolvedDir
			if within(target, dir) && !(inManagedRoot && within(target, policy.root)) {
				return true
			}
			if hasPhys && within(phys, resolvedDir) && !(inManagedRoot && within(phys, policy.root)) {
				return true
			}
		}
		return false
	}
	checkResolvedPath := func(target string) bool {
		if isHarmlessDevicePath(target) {
			return false
		}
		if protected(policy.mask(target)) || readonlyGuardedDir(policy.mask(target)) {
			return true
		}
		phys, hasPhys := physicalPath(target)
		if hasPhys && !isHarmlessDevicePath(phys) && (protected(policy.mask(phys)) || readonlyGuardedDir(policy.mask(phys))) {
			return true
		}
		return checkStateDirs(target, phys, hasPhys)
	}
	checkCandidate := func(cand string, allowGlob bool) bool {
		if cand == "" || isHarmlessDevicePath(cand) {
			return false
		}
		expanded := cand
		if home != "" {
			if expanded == "~" || strings.HasPrefix(expanded, "~/") {
				expanded = filepath.Join(home, strings.TrimPrefix(expanded, "~"))
			}
			expanded = strings.ReplaceAll(expanded, "$HOME", home)
			expanded = strings.ReplaceAll(expanded, "${HOME}", home)
		}
		if cwd != "" {
			expanded = strings.ReplaceAll(expanded, "$PWD", cwd)
			expanded = strings.ReplaceAll(expanded, "${PWD}", cwd)
		}
		if isHarmlessDevicePath(expanded) {
			return false
		}
		masked := policy.mask(expanded)
		if protected(masked) || readonlyGuardedDir(masked) {
			return true
		}
		if allowGlob && strings.ContainsAny(expanded, "*?[") {
			pattern := expanded
			if !filepath.IsAbs(pattern) && cwd != "" {
				pattern = filepath.Join(cwd, pattern)
			}
			if matches, err := filepath.Glob(pattern); err == nil {
				for i, match := range matches {
					if i >= osSandboxMaxGlobMatches {
						break
					}
					if checkResolvedPath(match) {
						return true
					}
				}
			}
		}
		if strings.Contains(expanded, "/") {
			target := expanded
			if !filepath.IsAbs(target) && cwd != "" {
				target = filepath.Join(cwd, target)
			}
			return checkResolvedPath(target)
		}
		// Bare relative filename in cwd: guard symlinks pointing to protected/credential/state paths.
		if cwd != "" && !strings.HasPrefix(expanded, "-") {
			target := filepath.Join(cwd, expanded)
			if info, err := os.Lstat(target); err == nil && info.Mode()&os.ModeSymlink != 0 {
				phys, hasPhys := physicalPath(target)
				if !hasPhys {
					return true
				}
				if !isHarmlessDevicePath(phys) && (protected(policy.mask(phys)) || readonlyGuardedDir(policy.mask(phys))) {
					return true
				}
				if checkStateDirs(target, phys, hasPhys) {
					return true
				}
			}
		}
		return false
	}
	checkWithEquals := func(tok string, allowGlob bool) bool {
		if checkCandidate(tok, allowGlob) {
			return true
		}
		for rest := tok; ; {
			_, rhs, hasEq := strings.Cut(rest, "=")
			if !hasEq {
				break
			}
			if checkCandidate(rhs, allowGlob) {
				return true
			}
			rest = rhs
		}
		return false
	}

	// Pass 1: shell-aware words (merges quote splits, backslash escapes, and $'...' sequences,
	// plus bounded unquoted brace and glob expansion).
	for _, w := range extractOSSandboxShellWords(line) {
		if w.hasUnquotedBrace {
			for _, expanded := range expandOSSandboxBraces(w.text, 0) {
				if checkWithEquals(expanded, w.hasUnquotedGlob || strings.ContainsAny(expanded, "*?[")) {
					return true
				}
			}
			continue
		}
		if checkWithEquals(w.text, w.hasUnquotedGlob) {
			return true
		}
	}

	// Pass 2: conservative raw sub-token scan so credential paths embedded inside inline scripts
	// (for example `python3 -c 'open("~/.ssh/id_ed25519").read()'`) remain caught.
	tokens := strings.FieldsFunc(line, func(r rune) bool {
		switch r {
		case ' ', '\t', '\n', '\r', ';', '|', '&', '(', ')', '<', '>', '\'', '"', '`', ',', '{', '}':
			return true
		}
		return false
	})
	for _, tok := range tokens {
		if checkWithEquals(tok, false) {
			return true
		}
	}
	return false
}
