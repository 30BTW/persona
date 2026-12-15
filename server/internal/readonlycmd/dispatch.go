package readonlycmd

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
)

// Only exact, standalone queries on known tools. Git topic help can launch
// an external viewer, so it is deliberately outside this grammar.
func metadataOnly(words []string) bool {
	if len(words) != 2 {
		return false
	}
	switch words[0] {
	case "git":
		if words[1] == "version" {
			return true
		}
	case "gh", "rg", "grep", "egrep", "fgrep", "find", "ls", "cat", "head", "tail", "wc":
	default:
		return false
	}
	return words[1] == "--version" || words[1] == "--help"
}

func isReadonlyPersonaTool(name string) bool {
	switch name {
	case "report_to_supervisor", "a2a_report", "a2a_get", "expand_event":
		return true
	default:
		return false
	}
}

// safeReadonlyPersonaTool allows CLI-form invocations of internal Persona reporting tools that
// capabilityadapt classifies as InteractionReport(), keeping CLI and MCP read-only rules aligned (#32217).
func (policy scope) safeReadonlyPersonaTool(args []string, cwd string) bool {
	if len(args) < 2 || args[0] != "tool" {
		return false
	}
	rest := args[1:]
	if len(rest) == 2 && (rest[0] == "--schema" || rest[0] == "--example") {
		return isReadonlyPersonaTool(rest[1])
	}
	if !isReadonlyPersonaTool(rest[0]) {
		return false
	}
	toolArgs := rest[1:]
	switch len(toolArgs) {
	case 0:
		return true
	case 1:
		arg := toolArgs[0]
		if arg == "--schema" || arg == "--example" || arg == "-" {
			return true
		}
		if pathArg, ok := strings.CutPrefix(arg, "--json-file="); ok {
			return pathArg == "-" || policy.readPath(pathArg, cwd, false) && policy.inWorkspace(pathArg, cwd)
		}
		if strings.HasPrefix(arg, "-") {
			return false
		}
		var obj map[string]any
		return json.Unmarshal([]byte(arg), &obj) == nil && obj != nil
	case 2:
		if toolArgs[0] != "--json-file" {
			return false
		}
		pathArg := toolArgs[1]
		return pathArg == "-" || policy.readPath(pathArg, cwd, false) && policy.inWorkspace(pathArg, cwd)
	default:
		return false
	}
}

// Parse a small common BSD/GNU find grammar. Unknown actions, output files,
// follow modes and execution predicates never become path operands.
func (policy scope) safeFind(args []string, cwd string) bool {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") || args[0] == "!" || args[0] == "(" {
		if !policy.readPath(".", cwd, true) {
			return false
		}
	}
	depth := 0
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if args[0] == "!" || args[0] == "(" {
			break
		}
		if args[0] == ")" || !policy.readPath(args[0], cwd, true) {
			return false
		}
		args = args[1:]
	}
	for len(args) > 0 {
		switch args[0] {
		case "(":
			depth++
		case ")":
			depth--
			if depth < 0 {
				return false
			}
		case "-print", "-print0", "-empty", "-a", "-o", "!":
		case "-name", "-iname", "-path", "-ipath", "-type", "-mindepth", "-maxdepth":
			if len(args) < 2 || strings.HasPrefix(args[1], "-") {
				return false
			}
			args = args[1:]
		default:
			return false
		}
		args = args[1:]
	}
	return depth == 0
}

// The zero scope is a permission card. Only the executing node can
// interpret symlinks, home and state directories on its own filesystem.
type scope struct {
	root, home, space string
	state             []string
}

func (policy scope) local() bool { return policy.root != "" }

// SafeForDispatch checks a read-only invocation against the node's local
// filesystem. Callers can supply additional runtime state directories.
func SafeForDispatch(raw json.RawMessage, cwd string, stateDirs ...string) bool {
	if !filepath.IsAbs(cwd) || protected(cwd) {
		return false
	}
	root, ok := physicalPath(cwd)
	if !ok || protected(root) {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	h, ok := physicalPath(home)
	if !ok {
		return false
	}
	policy := scope{root: root, home: h, space: identity.SpaceAt(root)}
	if len(stateDirs) == 0 {
		stateDirs = []string{identity.DataDir(home)}
	}
	for _, dir := range stateDirs {
		if dir == "" {
			continue
		}
		resolved, ok := physicalPath(dir)
		if !ok || within(root, resolved) {
			return false
		}
		policy.state = append(policy.state, resolved)
	}
	return policy.safe(raw, root)
}

// Resolve before cleaning: link/.. is relative to the link's destination.
// Peel only genuinely missing components, never a dangling link or a
// parent traversal. The suffix cannot escape the resolved ancestor.
func physicalPath(name string) (string, bool) {
	if !filepath.IsAbs(name) {
		return "", false
	}
	var missing []string
	for {
		resolved, err := filepath.EvalSymlinks(name)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return resolved, true
		}
		if !os.IsNotExist(err) || len(missing) >= 128 {
			return "", false
		}
		name = strings.TrimRight(name, string(filepath.Separator))
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			return "", false
		}
		parent, leaf := filepath.Split(name)
		if leaf == ".." || leaf == "" || parent == "" {
			return "", false
		}
		missing = append(missing, leaf)
		name = parent
	}
}

func within(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && filepath.IsLocal(rel)
}

func protected(name string) bool {
	if readonlyGuardedDir(name) {
		return true
	}
	p := strings.ToLower(filepath.ToSlash(filepath.Clean(name))) + "/"
	for _, prefix := range []string{"/proc/", "/sys/", "/dev/", "/etc/", "/private/etc/", "/run/", "/var/run/", "/private/var/run/", "/boot/", "/root/"} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	for _, part := range []string{"/.config/op/", "/library/keychains/", "/.zsh_history/", "/.bash_history/", "/.local/share/fish/fish_history/"} {
		if strings.Contains(p, part) {
			return true
		}
	}
	return false
}

func (policy scope) resolve(arg, cwd string) (string, bool) {
	if strings.ContainsRune(arg, '\\') {
		return "", false
	}
	target := arg
	if !filepath.IsAbs(arg) {
		target = cwd + string(filepath.Separator) + arg
	}
	if protected(target) {
		return "", false
	}
	physical, ok := physicalPath(target)
	if !ok || protected(physical) {
		return "", false
	}
	if sp := identity.SpaceAt(physical); sp != "" && sp != policy.space {
		return "", false
	}
	for _, dir := range policy.state {
		if within(physical, dir) {
			return "", false
		}
	}
	if info, err := os.Stat(physical); err != nil {
		if !os.IsNotExist(err) {
			return "", false
		}
	} else if !info.IsDir() && !info.Mode().IsRegular() {
		return "", false
	}
	return physical, true
}

// Git revisions and file operands have different lexical grammars but share
// containment. Cards cannot resolve paths on another machine.
func (policy scope) inWorkspace(arg, cwd string) bool {
	if !policy.local() {
		return !filepath.IsAbs(arg) || filepath.IsAbs(cwd) && within(arg, cwd)
	}
	target, ok := policy.resolve(arg, cwd)
	return ok && within(target, cwd)
}

func (policy scope) readPath(arg, cwd string, recursive bool) bool {
	if !policy.local() {
		return policy.workspacePath(arg, cwd)
	}
	if !validPathSyntax(arg, cwd, true) {
		return false
	}
	target, ok := policy.resolve(arg, cwd)
	if !ok || !recursive {
		return ok
	}
	if within(policy.home, target) || within(filepath.Join(policy.home, ".config", "gh"), target) || within(filepath.Join(policy.home, "Library", "Keychains"), target) || filepath.Dir(target) == target {
		return false
	}
	for _, dir := range policy.state {
		if within(dir, target) {
			return false
		}
	}
	if within(target, policy.root) {
		// A custom space may be nested under an otherwise ordinary workspace.
		for dir, sp := range identity.TrackDirs() {
			if sp != "" && sp != policy.space && within(dir, target) {
				return false
			}
		}
		return true
	}
	info, err := os.Stat(target)
	if err != nil {
		return false
	}
	if !info.IsDir() {
		return true
	}
	remaining := 5000
	return inspectTree(target, policy.space, &remaining, 0)
}

// Limit both directory fan-out and depth. Never treat a partial scan,
// a special file or a symlink inside an external tree as proof of safety.
func inspectTree(dir, ownSpace string, remaining *int, depth int) bool {
	if depth > 64 {
		return false
	}
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer f.Close()
	for {
		entries, err := f.ReadDir(128)
		if err == io.EOF {
			return true
		}
		if err != nil {
			return false
		}
		*remaining -= len(entries)
		if *remaining < 0 {
			return false
		}
		for _, entry := range entries {
			name := filepath.Join(dir, entry.Name())
			if protected(name) {
				return false
			}
			if sp := identity.SpaceOf(name); sp != "" && sp != ownSpace {
				return false
			}
			if entry.IsDir() {
				if !inspectTree(name, ownSpace, remaining, depth+1) {
					return false
				}
			} else if !entry.Type().IsRegular() {
				return false
			}
		}
	}
}
