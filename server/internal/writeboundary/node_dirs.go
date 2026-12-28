package writeboundary

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// KnownAgyDirs returns unique cleaned Antigravity CLI state directories from the node's data root and home.
func KnownAgyDirs(agyDataRoot, home string) []string {
	var agy []string
	add := func(p string) {
		if p = proto.ExpandHome(strings.TrimSpace(p), home); p != "" && filepath.IsAbs(p) {
			p = filepath.Clean(p)
			if !slices.Contains(agy, p) {
				agy = append(agy, p)
			}
		}
	}
	add(agyDataRoot)
	if home != "" {
		add(filepath.Join(home, ".gemini", "antigravity-cli"))
	}
	return agy
}

// AgyEngineRoots returns the writable Antigravity engine subdirectories inside the sandbox.
func AgyEngineRoots(agyDirs []string) []string {
	var engineRoots []string
	for _, dir := range agyDirs {
		for _, name := range []string{"brain", "conversations", "logs", "tmp"} {
			engineRoots = append(engineRoots, filepath.Join(dir, name))
		}
	}
	return engineRoots
}

// CheckCodexSandboxRootLinks verifies none of the sensitive dot-directories under roots are symlinks.
func CheckCodexSandboxRootLinks(roots []string, onSymlink func(name string) error) error {
	for _, root := range roots {
		for _, name := range []string{".aws", ".codex", ".agents", ".git"} {
			info, err := os.Lstat(filepath.Join(root, name))
			if err == nil && info.Mode()&os.ModeSymlink != 0 {
				return onSymlink(name)
			}
		}
	}
	return nil
}

// ValidateCodexBoundaryRoots canonicalizes boundaryRoots, ensures cwd lies inside one of them,
// and checks for dangerous dot-directory symlinks.
func ValidateCodexBoundaryRoots(home, cwd string, boundaryRoots []string, onSymlink func(name string) error) ([]string, error) {
	roots := CanonicalRoots(home, boundaryRoots)
	realCwd, err := filepath.EvalSymlinks(cwd)
	if err != nil || !slices.ContainsFunc(roots, func(root string) bool {
		return realCwd == root || strings.HasPrefix(realCwd, root+string(filepath.Separator))
	}) {
		return nil, errors.New("main conversation must start from a writable assistant directory")
	}
	return roots, CheckCodexSandboxRootLinks(roots, onSymlink)
}

// CodexGuardConfigPaths returns ordered Codex config.toml paths from user home down to cwd.
func CodexGuardConfigPaths(codexHomeEnv, cwd, home string) []string {
	codexHome := proto.ExpandHome(codexHomeEnv, home)
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	paths := []string{filepath.Join(codexHome, "config.toml")}
	var project []string
	for dir := cwd; dir != ""; dir = filepath.Dir(dir) {
		file := filepath.Join(dir, ".codex", "config.toml")
		if file != paths[0] {
			project = append(project, file)
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	for i := len(project) - 1; i >= 0; i-- {
		paths = append(paths, project[i])
	}
	return paths
}

// CodexConfigWritableRoots extracts sandbox_workspace_write.writable_roots from a Codex TOML body,
// supporting standard `[sandbox_workspace_write]` headers (with optional spaces, quotes, or inline
// comments), root-level dotted keys (`sandbox_workspace_write.writable_roots = [...]`), and
// root-level inline tables (`sandbox_workspace_write = { writable_roots = [...] }`).
func CodexConfigWritableRoots(body string, parseScalar func(string) (any, bool)) []string {
	const (
		sectionRoot      = ""
		sectionWorkspace = "sandbox_workspace_write"
		sectionOther     = "other"
	)
	section := sectionRoot
	lines := strings.Split(body, "\n")
	for i, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if segs, ok := parseTOMLTableHeader(line, parseScalar); ok && len(segs) == 1 && segs[0] == sectionWorkspace {
				section = sectionWorkspace
			} else {
				section = sectionOther
			}
			continue
		}
		keyRaw, value, ok := splitTOMLKeyValue(line)
		if !ok {
			continue
		}
		keySegs, ok := parseTOMLKeySegments(keyRaw, parseScalar)
		if !ok {
			continue
		}
		switch {
		case section == sectionWorkspace && len(keySegs) == 1 && keySegs[0] == "writable_roots":
			if roots := parseMultilineTOMLPathArray(value, lines[i+1:], parseScalar); roots != nil {
				return roots
			}
		case section == sectionRoot && len(keySegs) == 2 && keySegs[0] == sectionWorkspace && keySegs[1] == "writable_roots":
			if roots := parseMultilineTOMLPathArray(value, lines[i+1:], parseScalar); roots != nil {
				return roots
			}
		case section == sectionRoot && len(keySegs) == 1 && keySegs[0] == sectionWorkspace && strings.HasPrefix(strings.TrimSpace(value), "{"):
			if roots := parseMultilineTOMLInlineTableWritableRoots(value, lines[i+1:], parseScalar); roots != nil {
				return roots
			}
		}
	}
	return nil
}

func parseMultilineTOMLPathArray(initial string, rest []string, parseScalar func(string) (any, bool)) []string {
	value := initial
	for j := 0; ; j++ {
		if roots := TOMLPathArray(value, parseScalar); roots != nil {
			return roots
		}
		if j >= len(rest) {
			return nil
		}
		value += "\n" + rest[j]
	}
}

func parseMultilineTOMLInlineTableWritableRoots(initial string, rest []string, parseScalar func(string) (any, bool)) []string {
	value := initial
	for j := 0; ; j++ {
		if roots, complete := parseTOMLInlineTableWritableRoots(value, parseScalar); complete {
			return roots
		}
		if j >= len(rest) {
			return nil
		}
		value += "\n" + rest[j]
	}
}

func stripTOMLComment(s string) string {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			end := scanTOMLQuotedEnd(s, i)
			if end < 0 {
				return strings.TrimSpace(s)
			}
			i = end
		case '\'':
			end := scanTOMLQuotedEnd(s, i)
			if end < 0 {
				return strings.TrimSpace(s)
			}
			i = end
		case '#':
			return strings.TrimSpace(s[:i])
		}
	}
	return strings.TrimSpace(s)
}

func scanTOMLQuotedEnd(s string, start int) int {
	quote := s[start]
	for i := start + 1; i < len(s); i++ {
		if quote == '"' && s[i] == '\\' {
			i++
			continue
		}
		if s[i] == quote {
			return i
		}
	}
	return -1
}

func parseTOMLTableHeader(line string, parseScalar func(string) (any, bool)) ([]string, bool) {
	s := stripTOMLComment(line)
	if !strings.HasPrefix(s, "[") || strings.HasPrefix(s, "[[") || !strings.HasSuffix(s, "]") {
		return nil, false
	}
	return parseTOMLKeySegments(s[1:len(s)-1], parseScalar)
}

func splitTOMLKeyValue(line string) (string, string, bool) {
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '"', '\'':
			end := scanTOMLQuotedEnd(line, i)
			if end < 0 {
				return "", "", false
			}
			i = end
		case '#':
			return "", "", false
		case '=':
			return strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:]), true
		}
	}
	return "", "", false
}

func isTOMLBareKeyByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func parseTOMLKeySegments(raw string, parseScalar func(string) (any, bool)) ([]string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, false
	}
	var segs []string
	for {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, false
		}
		var seg string
		if s[0] == '"' || s[0] == '\'' {
			end := scanTOMLQuotedEnd(s, 0)
			if end < 0 {
				return nil, false
			}
			val, ok := parseScalar(s[:end+1])
			str, isStr := val.(string)
			if !ok || !isStr {
				return nil, false
			}
			seg = str
			s = strings.TrimSpace(s[end+1:])
		} else {
			end := 0
			for end < len(s) && isTOMLBareKeyByte(s[end]) {
				end++
			}
			if end == 0 {
				return nil, false
			}
			seg = s[:end]
			s = strings.TrimSpace(s[end:])
		}
		segs = append(segs, seg)
		if s == "" {
			return segs, true
		}
		if s[0] != '.' {
			return nil, false
		}
		s = s[1:]
	}
}

func parseTOMLInlineTableWritableRoots(raw string, parseScalar func(string) (any, bool)) ([]string, bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "{") {
		return nil, true
	}
	braceDepth, bracketDepth := 0, 0
	endIdx := -1
	var entries []string
	entryStart := 1
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"', '\'':
			end := scanTOMLQuotedEnd(s, i)
			if end < 0 {
				return nil, false
			}
			i = end
		case '{':
			braceDepth++
		case '}':
			braceDepth--
			if braceDepth == 0 && bracketDepth == 0 {
				entries = append(entries, s[entryStart:i])
				endIdx = i
				goto done
			}
			if braceDepth < 0 {
				return nil, true
			}
		case '[':
			bracketDepth++
		case ']':
			bracketDepth--
			if bracketDepth < 0 {
				return nil, true
			}
		case ',':
			if braceDepth == 1 && bracketDepth == 0 {
				entries = append(entries, s[entryStart:i])
				entryStart = i + 1
			}
		}
	}
done:
	if endIdx < 0 {
		return nil, false
	}
	for _, entry := range entries {
		keyRaw, val, ok := splitTOMLKeyValue(strings.TrimSpace(entry))
		if !ok {
			continue
		}
		segs, ok := parseTOMLKeySegments(keyRaw, parseScalar)
		if !ok || len(segs) != 1 || segs[0] != "writable_roots" {
			continue
		}
		if roots := TOMLPathArray(val, parseScalar); roots != nil {
			return roots, true
		}
	}
	return nil, true
}

// TOMLPathArray parses a TOML string array using basic or literal scalars.
func TOMLPathArray(raw string, parseScalar func(string) (any, bool)) []string {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "[") {
		return nil
	}
	raw = strings.TrimSpace(raw[1:])
	paths := []string{}
	skip := func() {
		raw = strings.TrimSpace(raw)
		for strings.HasPrefix(raw, "#") {
			_, rest, ok := strings.Cut(raw, "\n")
			if !ok {
				raw = ""
				return
			}
			raw = strings.TrimSpace(rest)
		}
	}
	skip()
	for !strings.HasPrefix(raw, "]") {
		if raw == "" || raw[0] != '\'' && raw[0] != '"' {
			return nil
		}
		quote, end := raw[0], 1
		for end < len(raw) {
			if quote == '"' && raw[end] == '\\' {
				end += 2
				continue
			}
			if raw[end] == quote {
				break
			}
			end++
		}
		if end >= len(raw) {
			return nil
		}
		value, ok := parseScalar(raw[:end+1])
		path, isString := value.(string)
		if !ok || !isString {
			return nil
		}
		paths = append(paths, path)
		raw = strings.TrimSpace(raw[end+1:])
		skip()
		if strings.HasPrefix(raw, ",") {
			raw = strings.TrimSpace(raw[1:])
			skip()
		} else if !strings.HasPrefix(raw, "]") {
			return nil
		}
	}
	return paths
}
