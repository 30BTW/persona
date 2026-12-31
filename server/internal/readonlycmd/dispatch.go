package readonlycmd

import (
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func isReadonlyPersonaTool(name string) bool {
	return assistantwire.IsReadonlyReportTool(name)
}

func safeScratchRel(rel string) bool {
	if rel == "" || rel == "." || !filepath.IsLocal(rel) {
		return false
	}
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if readonlyCredentialSegment(seg) || strings.HasPrefix(strings.ToLower(seg), "manager.json") {
			return false
		}
	}
	return true
}

// safePersonaScratchJSONFile permits a read-only internal tool --json-file operand pointing strictly
// inside a Persona scratch directory, while keeping every other .persona file (such as hub.json or
// admin.cred), symlink escapes, traversal segments, and credential names denied.
func (policy scope) safePersonaScratchJSONFile(pathArg, cwd string) bool {
	if pathArg == "" || strings.ContainsRune(pathArg, '\\') || strings.ContainsRune(pathArg, '\x00') || hasDotDotSegment(pathArg) {
		return false
	}
	if !policy.local() {
		for _, stateDir := range []string{".persona", compat.StateDir} {
			prefix := "~/" + stateDir + "/" + scratchDirName + "/"
			if rel, ok := strings.CutPrefix(pathArg, prefix); ok {
				return safeScratchRel(filepath.FromSlash(rel))
			}
		}
		return false
	}
	target := pathArg
	if strings.HasPrefix(target, "~/") {
		if policy.home == "" {
			return false
		}
		target = filepath.Join(policy.home, target[2:])
	} else if !filepath.IsAbs(target) {
		target = filepath.Join(cwd, target)
	}
	physical, ok := physicalPath(target)
	if !ok {
		return false
	}
	var scratchRoots []string
	for _, dir := range policy.state {
		if dir != "" {
			scratchRoots = append(scratchRoots, filepath.Join(dir, scratchDirName))
		}
	}
	if policy.home != "" {
		scratchRoots = append(scratchRoots,
			filepath.Join(policy.home, ".persona", scratchDirName),
			filepath.Join(policy.home, compat.StateDir, scratchDirName),
		)
	}
	for _, scratchRoot := range scratchRoots {
		realRoot, ok := physicalPath(scratchRoot)
		if !ok || realRoot != scratchRoot {
			continue
		}
		rel, err := filepath.Rel(scratchRoot, physical)
		if err != nil || !safeScratchRel(rel) {
			continue
		}
		if info, err := os.Stat(physical); err != nil {
			return os.IsNotExist(err)
		} else {
			return info.Mode().IsRegular()
		}
	}
	return false
}

// safeReadonlyPersonaTool allows CLI-form invocations of internal Persona reporting tools that
// capabilityadapt classifies as InteractionReport(), keeping CLI and MCP read-only rules aligned (#32217).
func (policy scope) safeReadonlyPersonaTool(args []string, cwd string) bool {
	if len(args) == 1 && args[0] == "version" || len(args) == 2 && args[0] == "node" && args[1] == "doctor" {
		return true
	}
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
	// A report retry must pass the same payload and file checks as the initial submission.
	if rest[0] == "report_to_supervisor" && len(toolArgs) >= 3 && toolArgs[0] == "--op-id" {
		if !nodeproto.ValidReportOpID(toolArgs[1]) {
			return false
		}
		toolArgs = toolArgs[2:]
	}
	switch len(toolArgs) {
	case 0:
		return true
	case 1:
		arg := toolArgs[0]
		if arg == "--schema" || arg == "--example" || arg == "-" {
			return true
		}
		if pathArg, ok := strings.CutPrefix(arg, "--json-file="); ok {
			return pathArg == "-" || policy.readPath(pathArg, cwd, false) && policy.inWorkspace(pathArg, cwd) || policy.safePersonaScratchJSONFile(pathArg, cwd)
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
		return pathArg == "-" || policy.readPath(pathArg, cwd, false) && policy.inWorkspace(pathArg, cwd) || policy.safePersonaScratchJSONFile(pathArg, cwd)
	default:
		return false
	}
}

var (
	findOptLevelRe  = lazyre.New(`^-O[0-3]$`)
	findSignedNumRe = lazyre.New(`^[+-]?[0-9]+$`)
	findSizeRe      = lazyre.New(`^[+-]?[0-9]+[bcwkMGTP]?$`)
	findPermRe      = lazyre.New(`^[-/+]?(?:[0-7]{1,4}|[ugoa]*(?:=[rwxXstugo]*|[+-][rwxXstugo]+)(?:,[ugoa]*(?:=[rwxXstugo]*|[+-][rwxXstugo]+))*)$`)
)

// Parse a small common BSD/GNU find grammar. Unknown actions, output files,
// follow modes and execution predicates never become path operands.
func (policy scope) safeFind(args []string, cwd string) bool {
	// Reject -L / -H symlink-following flags; allow only -P (no-follow), -E (BSD extended regex), and -O[0-3].
	for len(args) > 0 && (args[0] == "-P" || args[0] == "-E" || findOptLevelRe.MatchString(args[0])) {
		args = args[1:]
	}
	hasPath := false
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if args[0] == "!" || args[0] == "(" || args[0] == "," {
			break
		}
		if args[0] == ")" || !policy.readPath(args[0], cwd, true) {
			return false
		}
		hasPath = true
		args = args[1:]
	}
	if !hasPath {
		if !policy.readPath(".", cwd, true) {
			return false
		}
	}
	depth := 0
	for len(args) > 0 {
		switch args[0] {
		case "(":
			depth++
		case ")":
			depth--
			if depth < 0 {
				return false
			}
		case "-print", "-print0", "-ls", "-empty", "-a", "-and", "-o", "-or", "!", "-not", ",",
			"-prune", "-quit", "-depth", "-mount", "-xdev",
			"-readable", "-writable", "-executable", "-true", "-false",
			"-daystart", "-noleaf", "-nowarn", "-warn",
			"-ignore_readdir_race", "-noignore_readdir_race",
			"-nogroup", "-nouser":
		case "-name", "-iname", "-path", "-ipath", "-wholename", "-iwholename",
			"-lname", "-ilname", "-regex", "-iregex", "-regextype",
			"-type", "-xtype", "-mindepth", "-maxdepth",
			"-user", "-group", "-fstype", "-printf":
			if len(args) < 2 || strings.HasPrefix(args[1], "-") {
				return false
			}
			args = args[1:]
		case "-newermt", "-newerat", "-newerct", "-newerBt":
			if len(args) < 2 || args[1] == "" {
				return false
			}
			args = args[1:]
		case "-mtime", "-mmin", "-atime", "-amin", "-ctime", "-cmin",
			"-links", "-inum", "-uid", "-gid", "-used":
			if len(args) < 2 || !findSignedNumRe.MatchString(args[1]) {
				return false
			}
			args = args[1:]
		case "-size":
			if len(args) < 2 || !findSizeRe.MatchString(args[1]) {
				return false
			}
			args = args[1:]
		case "-perm":
			if len(args) < 2 || !findPermRe.MatchString(args[1]) {
				return false
			}
			args = args[1:]
		case "-samefile", "-newer", "-anewer", "-cnewer":
			if len(args) < 2 || args[1] == "" || strings.HasPrefix(args[1], "-") || !policy.readPath(args[1], cwd, false) {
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
	stdinOnly, strictWorkspace, stateChecked bool
	root, home, space, rootHint              string
	// logicalRoot is the caller-supplied cwd before physical resolution. cd -L
	// processes ".." against this logical (PWD) path; root is the physical cwd.
	logicalRoot string
	// scratchState and scratchLexState record the verified physical and lexical
	// Persona state directories owning a managed scratch cwd (<state>/scratch/<id>).
	scratchState, scratchLexState string
	denied                        *bool
	state                         []string
}

const scratchDirName = "scratch"

func (policy scope) local() bool { return policy.root != "" }

// SafeForDispatch checks a read-only invocation against the node's local
// filesystem. Callers can supply additional runtime state directories.
func SafeForDispatch(raw json.RawMessage, cwd string, stateDirs ...string) bool {
	return EvaluateForDispatch(raw, cwd, nil, stateDirs...).Allowed
}

// Only the worktree ancestor of the actual root is exempt. Check every
// other component, including the worktree name and nested credential dirs.
func (policy scope) mask(name string) string {
	root := policy.root
	if root == "" {
		root = policy.rootHint
	}
	if !filepath.IsAbs(root) || !filepath.IsAbs(name) {
		return name
	}
	if state := managedState(root); state != "" && within(name, root) {
		// Mask only the owning state component. Nested state and credential
		// directories in the project remain protected.
		rel, _ := filepath.Rel(state, name)
		name = filepath.Join(filepath.Dir(state), "managed", rel)
		rel, _ = filepath.Rel(state, root)
		root = filepath.Join(filepath.Dir(state), "managed", rel)
	} else if state, ok := policy.scratchMaskState(name, root); ok {
		rel, _ := filepath.Rel(state, name)
		name = filepath.Join(filepath.Dir(state), "managed", rel)
		if within(root, state) {
			rel, _ = filepath.Rel(state, root)
			root = filepath.Join(filepath.Dir(state), "managed", rel)
		}
	}
	rootPrefix, tail, ok := strings.Cut(filepath.ToSlash(filepath.Clean(root)), "/.claude/worktrees/")
	if !ok || tail == "" {
		return name
	}
	slash := filepath.ToSlash(name)
	if within(name, root) {
		return strings.Replace(slash, rootPrefix+"/.claude/worktrees/", rootPrefix+"/worktrees/", 1)
	}
	if !policy.local() {
		return name
	}
	// A lexical or aliased path (for example via /var -> /private/var on macOS or a
	// symlinked workspace mount) may reach the same physical worktree root under a
	// different prefix before symlink resolution.
	namePrefix, _, hasWT := strings.Cut(slash, "/.claude/worktrees/")
	if !hasWT {
		return name
	}
	candRoot := filepath.FromSlash(namePrefix + "/.claude/worktrees/" + tail)
	if !within(name, candRoot) {
		return name
	}
	if resolved, ok := physicalPath(candRoot); ok && resolved == policy.root {
		return strings.Replace(slash, namePrefix+"/.claude/worktrees/", namePrefix+"/worktrees/", 1)
	}
	return name
}
func EvaluateForDispatch(raw json.RawMessage, cwd string, external ExternalClassifier, stateDirs ...string) Verdict {
	policy, ok := localScope(cwd, stateDirs...)
	if !ok {
		return Verdict{Code: "deny_protected_path", Subject: "Bash"}
	}
	policy.logicalRoot = cwd
	return policy.evaluate(raw, policy.root, external)
}

// managedState identifies only the work subtree of a built-in space.
// A directory merely named work cannot create an exemption.
func managedState(root string) string {
	for d := filepath.Clean(root); filepath.Dir(d) != d; d = filepath.Dir(d) {
		if filepath.Base(d) != "work" {
			continue
		}
		space := filepath.Dir(d)
		if identity.SpaceOf(space) == "" {
			continue
		}
		parent := filepath.Dir(space)
		if identity.IsManagerDirName(filepath.Base(space), identity.SpaceHealth) {
			return parent
		}
		if identity.IsManagerDirName(filepath.Base(parent), "tracks") && identity.ValidTrackSlug(filepath.Base(space)) {
			return filepath.Dir(parent)
		}
	}
	return ""
}

func hasDotDotSegment(p string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isNamedPersonaState(dir string) bool {
	base := filepath.Base(filepath.Clean(dir))
	return strings.EqualFold(base, ".persona") || strings.EqualFold(base, compat.StateDir)
}

// scratchRootUnder reports whether target is a Persona-managed scratch workspace
// (<state>/scratch/<valid-id>) or a subdirectory inside it, returning the
// scratch workspace root (<state>/scratch/<valid-id>).
func scratchRootUnder(target, state string) (string, bool) {
	if !filepath.IsAbs(target) || !filepath.IsAbs(state) || hasDotDotSegment(target) {
		return "", false
	}
	cleanTarget := filepath.Clean(target)
	cleanState := filepath.Clean(state)
	rel, err := filepath.Rel(cleanState, cleanTarget)
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) < 2 || parts[0] != scratchDirName || !nodeproto.ValidScratchID(parts[1]) {
		return "", false
	}
	return filepath.Join(cleanState, scratchDirName, parts[1]), true
}

// managedScratchState identifies a Persona-managed scratch workspace under a
// named Persona state directory for non-local checks that lack explicit stateDirs.
func managedScratchState(root string) (state, scratchRoot string, ok bool) {
	if !filepath.IsAbs(root) || hasDotDotSegment(root) {
		return "", "", false
	}
	clean := filepath.Clean(root)
	for d := clean; ; {
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		if isNamedPersonaState(parent) {
			if sr, valid := scratchRootUnder(clean, parent); valid {
				state, scratchRoot, ok = parent, sr, true
			}
		}
		d = parent
	}
	return state, scratchRoot, ok
}

// verifyLocalScratch checks that cwd resolves inside a real (non-symlinked)
// Persona-managed scratch workspace under resolvedState, returning the lexical
// state directory prefix of cwd when valid.
func verifyLocalScratch(cwd, root, resolvedState string) (lexState string, ok bool) {
	if hasDotDotSegment(cwd) {
		return "", false
	}
	scratchRoot, ok := scratchRootUnder(root, resolvedState)
	if !ok {
		return "", false
	}
	scratchParent := filepath.Join(resolvedState, scratchDirName)
	if p, ok := physicalPath(scratchParent); !ok || p != scratchParent {
		return "", false
	}
	if p, ok := physicalPath(scratchRoot); !ok || p != scratchRoot {
		return "", false
	}
	relFromScratch, err := filepath.Rel(scratchRoot, root)
	if err != nil || !filepath.IsLocal(relFromScratch) {
		return "", false
	}
	depth := 0
	if relFromScratch != "." {
		depth = len(strings.Split(filepath.ToSlash(relFromScratch), "/"))
	}
	lexScratchRoot := filepath.Clean(cwd)
	for range depth {
		lexScratchRoot = filepath.Dir(lexScratchRoot)
	}
	lexScratchParent := filepath.Dir(lexScratchRoot)
	if filepath.Base(lexScratchParent) != scratchDirName || filepath.Base(lexScratchRoot) != filepath.Base(scratchRoot) {
		return "", false
	}
	lexState = filepath.Dir(lexScratchParent)
	if p, ok := physicalPath(lexState); !ok || p != resolvedState {
		return "", false
	}
	if p, ok := physicalPath(lexScratchParent); !ok || p != scratchParent {
		return "", false
	}
	if p, ok := physicalPath(lexScratchRoot); !ok || p != scratchRoot {
		return "", false
	}
	return lexState, true
}

// traversesStateDir reports whether any lexical ancestor of cwd resolves to
// resolvedState (for example <state>/scratch/sym_outside -> /tmp/outside).
func traversesStateDir(cwd, resolvedState string) bool {
	for d := filepath.Clean(cwd); ; {
		if p, ok := physicalPath(d); ok && p == resolvedState {
			return true
		}
		parent := filepath.Dir(d)
		if parent == d {
			return false
		}
		d = parent
	}
}

func (policy scope) scratchMaskState(name, root string) (string, bool) {
	if policy.stateChecked {
		if policy.scratchState == "" {
			return "", false
		}
		if within(name, policy.root) {
			return policy.scratchState, true
		}
		if policy.logicalRoot != "" && policy.scratchLexState != "" && within(name, policy.logicalRoot) {
			return policy.scratchLexState, true
		}
		return policy.scratchAliasState(name)
	}
	if state, _, ok := managedScratchState(root); ok && within(name, root) {
		return state, true
	}
	return "", false
}

// scratchAliasState recognizes an alternate lexical alias (such as macOS /var -> /private/var
// combined with a symlinked $HOME, or a second symlink to the same home directory) that resolves
// physically to both the verified policy.scratchState and policy.root.
func (policy scope) scratchAliasState(name string) (string, bool) {
	if !policy.local() || policy.scratchState == "" || !filepath.IsAbs(name) || hasDotDotSegment(name) {
		return "", false
	}
	relRoot, err := filepath.Rel(policy.scratchState, policy.root)
	if err != nil || !filepath.IsLocal(relRoot) || relRoot == "." {
		return "", false
	}
	cleanName := filepath.Clean(name)
	slash := filepath.ToSlash(cleanName)
	needle := "/" + filepath.ToSlash(relRoot)
	for off := 0; off < len(slash); {
		rel := strings.Index(slash[off:], needle)
		if rel < 0 {
			return "", false
		}
		idx := off + rel
		end := idx + len(needle)
		if end == len(slash) || slash[end] == '/' {
			candState := filepath.FromSlash(slash[:idx])
			candRoot := filepath.Join(candState, relRoot)
			if candState != "" && filepath.IsAbs(candState) && within(cleanName, candRoot) {
				if physState, ok := physicalPath(candState); ok && physState == policy.scratchState {
					if physRoot, ok := physicalPath(candRoot); ok && physRoot == policy.root {
						return candState, true
					}
				}
			}
		}
		off = idx + 1
	}
	return "", false
}

func (policy scope) managedStateFor(root string) string {
	if state := managedState(root); state != "" {
		return state
	}
	if policy.scratchState != "" && root == policy.root {
		return policy.scratchState
	}
	return ""
}

func (policy scope) inRootScope(target string) bool {
	if within(target, policy.root) || policy.logicalRoot != "" && within(target, policy.logicalRoot) {
		return true
	}
	_, aliased := policy.scratchAliasState(target)
	return aliased
}

func localScope(cwd string, stateDirs ...string) (scope, bool) {
	if !filepath.IsAbs(cwd) {
		return scope{}, false
	}
	root, ok := physicalPath(cwd)
	if !ok {
		return scope{}, false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return scope{}, false
	}
	h, ok := physicalPath(home)
	if !ok {
		return scope{}, false
	}
	policy := scope{
		stateChecked: true,
		root:         root,
		home:         h,
		space:        identity.SpaceAt(root),
		logicalRoot:  cwd,
	}
	if len(stateDirs) == 0 {
		stateDirs = []string{identity.DataDir(home)}
	}
	effState := ""
	for _, d := range stateDirs {
		if d != "" {
			effState = d
			break
		}
	}
	if effState == "" {
		effState = identity.DataDir(home)
	}
	if wd, configured, err := identity.WorkDirForState(home, effState); err != nil {
		return scope{}, false
	} else if configured && !slices.Contains(stateDirs, wd) {
		stateDirs = append(stateDirs, wd)
	}
	for _, dir := range stateDirs {
		if dir == "" {
			continue
		}
		resolved, ok := physicalPath(dir)
		if !ok {
			return scope{}, false
		}
		policy.state = append(policy.state, resolved)
		if within(root, resolved) {
			if managedState(root) == resolved {
				continue
			}
			lexState, ok := verifyLocalScratch(cwd, root, resolved)
			if !ok {
				return scope{}, false
			}
			policy.scratchState = resolved
			policy.scratchLexState = lexState
		} else if traversesStateDir(cwd, resolved) {
			return scope{}, false
		}
	}
	if policy.scratchState != "" {
		if protected(policy.mask(cwd)) || protected(policy.mask(root)) {
			return scope{}, false
		}
	} else if protected(scope{stateChecked: true, root: cwd}.mask(cwd)) || protected(policy.mask(root)) {
		return scope{}, false
	}
	return policy, true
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

// HasProtectedPathArgument detects protected paths in literal argv, including
// path values embedded in options and URLs.
func HasProtectedPathArgument(arg string) bool {
	if decoded, err := url.PathUnescape(arg); err == nil {
		arg = decoded
	}
	if protectedArgumentPath(arg) {
		return true
	}
	for _, p := range fileURLPaths(arg) {
		if protectedArgumentPath(p) {
			return true
		}
	}
	for _, value := range pathArgumentFields(arg) {
		if protectedArgumentPath(value) || attachedShortOptionHasProtected(value) {
			return true
		}
	}
	return false
}

func isPathArgumentFieldDelimiter(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune("=,:@\"'{}[];|&?#", r)
}

type argFieldSpan struct {
	text  string
	start int
}

// pathArgumentFields splits one argv token on delimiters that commonly embed a
// path inside an option value, URL or shell-quoted field.
func pathArgumentFields(arg string) []string {
	return strings.FieldsFunc(arg, isPathArgumentFieldDelimiter)
}

// pathArgumentFieldSpans returns the same fields as pathArgumentFields together
// with each field's starting byte offset in arg.
func pathArgumentFieldSpans(arg string) []argFieldSpan {
	var spans []argFieldSpan
	start := -1
	for i, r := range arg {
		if isPathArgumentFieldDelimiter(r) {
			if start >= 0 {
				spans = append(spans, argFieldSpan{text: arg[start:i], start: start})
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		spans = append(spans, argFieldSpan{text: arg[start:], start: start})
	}
	return spans
}

// fileURLPaths returns the local path of every file: URL embedded in arg. The
// scheme is extracted before field splitting because ":" is itself a field
// delimiter, so "file://localhost/etc/passwd" otherwise arrives as an
// authority-relative "//localhost/etc/passwd" token that hides "/etc".
func fileURLPaths(arg string) []string {
	var paths []string
	for off := 0; ; {
		idx := indexASCIIFold(arg[off:], "file:")
		if idx < 0 {
			break
		}
		start := off + idx
		end := len(arg)
		for i := start + len("file:"); i < len(arg); i++ {
			r := rune(arg[i])
			if unicode.IsSpace(r) || strings.ContainsRune("\"'{}[];|&,?#", r) {
				end = i
				break
			}
		}
		if u, err := url.Parse(arg[start:end]); err == nil && strings.EqualFold(u.Scheme, "file") {
			p := u.Path
			if p == "" {
				p = u.Opaque
			}
			if p != "" {
				paths = append(paths, p)
			}
		}
		off = end
	}
	return paths
}

// indexASCIIFold returns the byte offset of an ASCII substring matched
// case-insensitively, keeping offsets in the original UTF-8 string correct.
func indexASCIIFold(s, sub string) int {
	if len(sub) == 0 || len(s) < len(sub) {
		return -1
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		matched := true
		for j := 0; j < len(sub); j++ {
			a := s[i+j]
			if a >= 'A' && a <= 'Z' {
				a += 'a' - 'A'
			}
			if a != sub[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

// maxAttachedOptionSuffixes bounds how many attached-value suffixes one
// short-option cluster may contribute to physical path resolution.
const maxAttachedOptionSuffixes = 8

var (
	protectedPrefixBases = []string{
		"/proc", "/sys", "/dev", "/etc", "/private/etc", "/run",
		"/var/run", "/private/var/run", "/boot", "/root",
	}
	protectedSubstringPatterns = []string{
		"/.config/op/", "/library/keychains/", "/.zsh_history/",
		"/.bash_history/", "/.local/share/fish/fish_history/",
	}
	guardedDirPatterns = []string{".config/gh", ".config/gcloud"}
	// attachedExactCredentialSegments mirrors the exact names in
	// readonlyCredentialSegment plus the two names checked only by
	// protectedArgumentPath. The suffix and substring rules are already covered
	// by the token-level scan, because a tail ends at the same segment end.
	attachedExactCredentialSegments = []string{
		".env", "hub.json", "credentials.json", "auth.json", "secrets.json", "admin.cred",
		".netrc", ".npmrc", ".pypirc", ".git-credentials", "hosts.yml",
		".ssh", ".aws", ".gnupg", ".docker", ".kube", ".persona", compat.StateDir,
		".claude", ".codex", ".claude.json", ".lark-cli", ".envrc",
	}
	attachedCredentialPrefixes = []string{"id_rsa", "id_ed25519", "id_ecdsa"}
)

func isShortOptionCluster(value string) bool {
	return len(value) > 2 && value[0] == '-' && value[1] != '-'
}

// isShortOptionChar reports whether c can be an option letter in a cluster such
// as "-vf". Path and value separators end the option run so the scanner does not
// walk every slash inside an attached path.
func isShortOptionChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		c == '?' || c == '@' || c == '_' || c == '+'
}

// attachedOptionSuffixStarts returns bounded suffix offsets of a short-option
// cluster that can carry an attached value, plus whether every option-position
// suffix was included. The scan is linear in the cluster length and never
// materializes every suffix of the value. A false complete result means the
// cluster has more attached candidates than the bounded budget can check.
func attachedOptionSuffixStarts(value string) (starts []int, complete bool) {
	if !isShortOptionCluster(value) {
		return nil, true
	}
	runEnd := 1
	for runEnd < len(value) && isShortOptionChar(value[runEnd]) {
		runEnd++
	}
	if runEnd == 1 {
		// The first character after "-" is not an alphanumeric option letter, but
		// a CLI may still treat it as one; keep the single suffix after it.
		return []int{2}, true
	}
	starts = make([]int, 0, maxAttachedOptionSuffixes)
	for i := 1; i < runEnd; i++ {
		start := i + 1
		if start >= len(value) {
			continue
		}
		if len(starts) >= maxAttachedOptionSuffixes {
			return starts, false
		}
		starts = append(starts, start)
	}
	return starts, true
}

// attachedShortOptionPathCandidates returns the bounded attached values of a
// short-option cluster that may be filesystem paths. Each candidate is a
// substring of value; no suffix is copied. When complete is false, callers must
// fail closed rather than skip the remaining candidates.
func attachedShortOptionPathCandidates(value string) (candidates []string, complete bool) {
	starts, complete := attachedOptionSuffixStarts(value)
	if len(starts) == 0 {
		return nil, complete
	}
	out := make([]string, 0, len(starts))
	for _, start := range starts {
		out = append(out, value[start:])
	}
	return out, complete
}

// attachedShortOptionHasProtected scans a short-option cluster linearly for any
// attached value that is a protected path or credential. It replaces quadratic
// suffix expansion: every suffix start is a possible attached value, so an
// occurrence of a protected shape at or after offset 2 is itself a protected
// suffix, and credential tails of each slash-separated segment are checked once.
func attachedShortOptionHasProtected(value string) bool {
	if !isShortOptionCluster(value) {
		return false
	}
	lower := identity.FoldName(normalizeReadonlySlash(value))
	rest := lower[2:]
	for _, base := range protectedPrefixBases {
		if strings.Contains(rest, base+"/") {
			return true
		}
		if len(lower)-len(base) >= 2 && strings.HasSuffix(lower, base) {
			return true
		}
	}
	for _, pattern := range protectedSubstringPatterns {
		if strings.Contains(rest, pattern) {
			return true
		}
	}
	for _, pattern := range guardedDirPatterns {
		for off := 0; off < len(rest); {
			idx := strings.Index(rest[off:], pattern)
			if idx < 0 {
				break
			}
			end := off + idx + len(pattern)
			if end == len(rest) || rest[end] == '/' {
				return true
			}
			off = off + idx + 1
		}
	}
	for start := 0; start < len(lower); {
		end := strings.IndexByte(lower[start:], '/')
		if end < 0 {
			end = len(lower)
		} else {
			end += start
		}
		seg := lower[start:end]
		minTail := 1
		if start == 0 {
			minTail = 2
		}
		if len(seg) > minTail {
			tail := seg[minTail:]
			for _, name := range attachedExactCredentialSegments {
				if len(seg)-len(name) >= minTail && strings.HasSuffix(seg, name) {
					return true
				}
			}
			for _, prefix := range attachedCredentialPrefixes {
				if strings.Contains(tail, prefix) {
					return true
				}
			}
			if strings.Contains(tail, ".env.") {
				return true
			}
		}
		if end >= len(lower) {
			break
		}
		start = end + 1
	}
	return false
}

// urlSchemeOf returns the ASCII URL scheme of s when s begins with a valid
// multi-character RFC 3986 scheme followed by "://". Single-letter prefixes
// and Windows drive prefixes (such as "C://Users/Public/notes.txt") and
// whitespace-padded strings are rejected so local paths are never misclassified
// as URLs.
func urlSchemeOf(s string) (string, bool) {
	if s == "" || s != strings.TrimSpace(s) || hasWindowsDrivePrefix(s) {
		return "", false
	}
	i := strings.Index(s, "://")
	if i < 2 {
		return "", false
	}
	for j := 0; j < i; j++ {
		c := s[j]
		if j == 0 {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
				return "", false
			}
			continue
		}
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.') {
			return "", false
		}
	}
	return s[:i], true
}

// isURLOptionName reports whether opt is a CLI option flag name starting with
// "-" or "--" that may carry a "=URL" value. Positional words and path-like
// prefixes containing slashes are excluded so local paths such as
// "escape=https://data.txt" or "-a/b=https://data.txt" always undergo full
// physical path resolution.
func isURLOptionName(opt string) bool {
	if len(opt) < 2 || opt[0] != '-' {
		return false
	}
	name := opt[1:]
	if strings.HasPrefix(name, "-") {
		name = name[1:]
	}
	if name == "" || strings.Contains(name, "..") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if i == 0 {
			if !isAlnum {
				return false
			}
			continue
		}
		if !isAlnum && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

// urlArgumentSchemeWithOffset returns the URL scheme and the byte offset of
// the URL start within arg when arg is a URL or a "-" option assignment whose
// value is a URL.
func urlArgumentSchemeWithOffset(arg string) (scheme string, urlStart int, ok bool) {
	if scheme, ok := urlSchemeOf(arg); ok {
		return scheme, 0, true
	}
	if eq := strings.IndexByte(arg, '='); eq > 0 && eq+1 < len(arg) && isURLOptionName(arg[:eq]) {
		if scheme, ok := urlSchemeOf(arg[eq+1:]); ok {
			return scheme, eq + 1, true
		}
	}
	return "", 0, false
}

// urlArgumentScheme returns the URL scheme of an argv word or of the value
// after "=" in a "-" option assignment.
func urlArgumentScheme(arg string) (string, bool) {
	scheme, _, ok := urlArgumentSchemeWithOffset(arg)
	return scheme, ok
}

// isNetworkURLWithAuthority reports whether scheme (paired with the URL text
// starting at urlStart) names a non-local network URL with a non-empty host
// authority. Local file URLs and empty-authority URLs (such as "https://",
// "https://?x", or "unix:///...") are excluded.
func isNetworkURLWithAuthority(arg, scheme string, urlStart int) bool {
	if strings.EqualFold(scheme, "file") {
		return false
	}
	afterSep := urlStart + len(scheme) + len("://")
	if afterSep >= len(arg) {
		return false
	}
	c := arg[afterSep]
	return c != '/' && c != '\\' && c != '?' && c != '#' && !unicode.IsSpace(rune(c))
}

// isNetworkURLArgument reports whether an argv word is a non-local network URL
// (such as http, https or ssh) or a "-" option assignment with such a URL
// value. Local file URLs, Windows drive prefixes, positional "=" paths and
// empty-authority URLs are excluded so they go through normal physical path
// and symlink checks.
func isNetworkURLArgument(arg string) bool {
	scheme, urlStart, ok := urlArgumentSchemeWithOffset(arg)
	return ok && isNetworkURLWithAuthority(arg, scheme, urlStart)
}

// localURLPrefixExists reports whether the first slash-delimited segment of a
// URL-shaped argument (for example "https:" or "-u=https:") actually exists as
// a filesystem entry in cwd. On Unix a workspace can contain a symlink or
// directory with that exact name, in which case the argument can resolve as a
// local path and must not skip physical path validation.
func localURLPrefixExists(arg, cwd string) bool {
	if cwd == "" {
		return false
	}
	first := normalizeReadonlySlash(arg)
	if slash := strings.IndexByte(first, '/'); slash >= 0 {
		first = first[:slash]
	}
	if first == "" || first == "." || first == ".." {
		return false
	}
	_, err := os.Lstat(filepath.Join(cwd, first))
	return err == nil
}

// externalArgsTouchProtected resolves path operands of an externally classified
// read-only command against the node filesystem. An external owner's allowed
// verdict bypasses the built-in segment resolver, so without this screen a
// relative ".." traversal or a workspace symlink to a protected target passes
// lexical checks that cannot see cwd or links. Only node-local scopes resolve
// paths; card/remote scopes keep their historical lexical behavior.
func (policy scope) externalArgsTouchProtected(segment []string, cwd string) bool {
	if !policy.local() || len(segment) == 0 {
		return false
	}
	args := segment[1:]
	if isEnvWrapperWord(segment[0]) {
		for len(args) > 0 && isEnvAssignmentWord(args[0]) {
			name, value, _ := strings.Cut(args[0], "=")
			if !ReadonlyEnvName(name) && policy.externalArgTouchProtected(value, cwd) {
				return true
			}
			args = args[1:]
		}
		if len(args) > 0 {
			// The classifier has already verified the wrapped executable.
			args = args[1:]
		}
	}
	for _, arg := range args {
		if policy.externalArgTouchProtected(arg, cwd) {
			return true
		}
	}
	return false
}

// externalArgTouchProtected screens one operand word of an externally classified
// command. Both the percent-decoded form and (when different) the raw argv form
// are checked so neither percent-encoded bypasses nor literal symlinks whose
// names contain percent escapes (such as "https%3A/data.txt") can escape
// physical path resolution. Delimiter-separated fragments and bounded attached
// short-option values still cover embedded values. URL authority fragments
// never reach local filesystem resolution and UNC candidates are rejected
// before resolving them.
func (policy scope) externalArgTouchProtected(raw, cwd string) bool {
	arg := raw
	if decoded, err := url.PathUnescape(arg); err == nil {
		arg = decoded
	}
	if arg == "" {
		return false
	}
	networkURLArg, authStart, rawAuthStart := false, -1, -1
	if scheme, urlStart, ok := urlArgumentSchemeWithOffset(arg); ok && isNetworkURLWithAuthority(arg, scheme, urlStart) {
		// Require the raw argv word to parse with the same network URL scheme
		// (so percent-encoding ":" or "=" cannot mask a local symlink such as
		// "https%3A") and ensure no local entry matching the first path segment
		// exists in cwd (for example a symlink named "https:" or "-u=https:").
		// Since valid scheme and option-name bytes contain no "%", checking the
		// prefix on arg covers both arg and raw whenever rawOK holds.
		if rawScheme, rawStart, rawOK := urlArgumentSchemeWithOffset(raw); rawOK &&
			isNetworkURLWithAuthority(raw, rawScheme, rawStart) &&
			strings.EqualFold(rawScheme, scheme) &&
			!localURLPrefixExists(arg, cwd) &&
			(urlStart == 0 || !localURLPrefixExists(arg[urlStart:], cwd)) {
			networkURLArg = true
			authStart = urlStart + len(scheme) + 1
			rawAuthStart = rawStart + len(rawScheme) + 1
		}
	}
	if policy.externalArgWordTouchProtected(arg, cwd, networkURLArg, authStart) {
		return true
	}
	if raw != arg && policy.externalArgWordTouchProtected(raw, cwd, networkURLArg, rawAuthStart) {
		return true
	}
	return false
}

func (policy scope) externalArgWordTouchProtected(word, cwd string, networkURLArg bool, authStart int) bool {
	if !networkURLArg {
		if policy.externalPathTouchProtected(word, cwd) {
			return true
		}
		if eq := strings.IndexByte(word, '='); eq >= 0 && eq+1 < len(word) {
			if policy.externalPathTouchProtected(word[eq+1:], cwd) {
				return true
			}
		}
	}
	for _, p := range fileURLPaths(word) {
		if policy.externalPathTouchProtected(p, cwd) {
			return true
		}
	}
	for _, span := range pathArgumentFieldSpans(word) {
		token := span.text
		if attachedShortOptionHasProtected(token) {
			return true
		}
		if strings.HasPrefix(token, "//") {
			if networkURLArg && span.start == authStart {
				// Only the authority/path part of a confirmed non-local network URL
				// (for example "//example.com/v1/items" from
				// "https://example.com/v1/items") is not a local filesystem path.
				if policy.externalLexicalTouchProtected(token) {
					return true
				}
				continue
			}
			// Local file URLs, Windows drive double-slash paths and UNC/SMB
			// candidates are not network URL authorities: they must be rejected
			// before any filesystem call.
			return true
		}
		if !(token == word && !networkURLArg) && policy.externalPathTouchProtected(token, cwd) {
			return true
		}
		attachedCandidates, complete := attachedShortOptionPathCandidates(token)
		if !complete {
			// More attached path candidates exist than the bounded budget can
			// resolve; fail closed instead of skipping unexamined values.
			return true
		}
		for _, attached := range attachedCandidates {
			if attached == word {
				continue
			}
			// Attached values that start with "//" are not URL authority
			// fragments: they go through the normal UNC rejection and physical
			// path checks so a local double-slash symlink cannot bypass them.
			if policy.externalPathTouchProtected(attached, cwd) {
				return true
			}
		}
	}
	return false
}

// externalLexicalTouchProtected applies only the lexical protected-path screens
// to a candidate that must not be resolved on the local filesystem.
func (policy scope) externalLexicalTouchProtected(candidate string) bool {
	if candidate == "" || strings.ContainsRune(candidate, '\x00') || strings.ContainsRune(candidate, '\\') {
		return true
	}
	candidate = normalizeReadonlySlash(candidate)
	masked := policy.mask(candidate)
	return protectedArgumentPath(masked) || protected(masked)
}

// ReadonlyEnvName identifies the locale and terminal settings allowed without a CLI rule.
func ReadonlyEnvName(name string) bool {
	switch name {
	case "LANG", "TZ", "NO_COLOR", "TERM",
		"LC_ALL", "LC_CTYPE", "LC_COLLATE", "LC_MESSAGES", "LC_NUMERIC", "LC_MONETARY", "LC_TIME",
		"LC_ADDRESS", "LC_IDENTIFICATION", "LC_MEASUREMENT", "LC_NAME", "LC_PAPER", "LC_TELEPHONE":
		return true
	}
	return false
}

func isEnvWrapperWord(word string) bool {
	base := word
	if i := strings.LastIndexAny(word, `/\`); i >= 0 {
		base = word[i+1:]
	}
	return base == "env" || base == "env.exe"
}

func isEnvAssignmentWord(word string) bool {
	name, _, ok := strings.Cut(word, "=")
	return ok && validEnvNameRaw(name)
}

func (policy scope) externalPathTouchProtected(candidate, cwd string) bool {
	// Mirrors policy.resolve: empty/NUL/backslash operands are rejected.
	if candidate == "" || strings.ContainsRune(candidate, '\x00') || strings.ContainsRune(candidate, '\\') {
		return true
	}
	candidate = normalizeReadonlySlash(candidate)
	// UNC paths (and URL authority fragments that reached this point) must never
	// be passed to physicalPath: on Windows they trigger SMB probes.
	if strings.HasPrefix(candidate, "//") {
		return true
	}
	target := candidate
	switch {
	case target == "~" || strings.HasPrefix(target, "~/"):
		if policy.home == "" {
			return true
		}
		// Concatenate rather than filepath.Join: Join cleans ".." lexically
		// before physicalPath, which would bypass a symlink component whose
		// ".." is interpreted relative to the link destination.
		if target == "~" {
			target = policy.home
		} else {
			target = policy.home + string(filepath.Separator) + target[2:]
		}
	case strings.HasPrefix(target, "~"):
		// ~user, ~+, ~- and other tilde forms cannot be proven to name a safe
		// location, so they fail closed.
		return true
	case !filepath.IsAbs(target):
		if cwd == "" {
			return protectedArgumentPath(target)
		}
		// Bare names are concatenated too, so a workspace symlink without a
		// slash (for example a link named "escape") is still followed.
		target = cwd + string(filepath.Separator) + target
	}
	masked := policy.mask(target)
	if protectedArgumentPath(masked) || protected(masked) {
		return true
	}
	physical, ok := physicalPath(target)
	if !ok {
		// Dangling links, permission failures and ".." through a missing
		// component cannot be proven safe; policy.resolve fails closed here.
		return true
	}
	maskedPhysical := policy.mask(physical)
	if protectedArgumentPath(maskedPhysical) || protected(maskedPhysical) {
		return true
	}
	// Workspace/scratch/space boundaries guard resolved physical paths even when
	// the leaf does not exist yet, so a missing file cannot be used to escape a
	// strict workspace before it appears. Only a clearly non-path API token (an
	// absolute token with no dotted segments whose first component does not exist)
	// is exempt from the containment checks.
	if !isMissingNonPathAPIToken(candidate) {
		if policy.strictWorkspace && !within(physical, policy.root) {
			return true
		}
		if policy.scratchState != "" && policy.inRootScope(target) && !within(physical, policy.root) {
			return true
		}
		if sp := identity.SpaceAt(physical); sp != "" && sp != policy.space {
			return true
		}
	}
	for _, dir := range policy.state {
		if within(physical, dir) && !(policy.managedStateFor(policy.root) == dir && within(physical, policy.root)) {
			return true
		}
	}
	return false
}

// isMissingNonPathAPIToken reports whether candidate is an absolute API-style
// token such as "/me" rather than a filesystem path: it has no "." or ".."
// segments, no dotted segment (such as a file extension), and its first
// component does not exist on disk.
func isMissingNonPathAPIToken(candidate string) bool {
	norm := normalizeReadonlySlash(candidate)
	if !strings.HasPrefix(norm, "/") || strings.HasPrefix(norm, "//") {
		return false
	}
	for _, seg := range strings.Split(strings.TrimPrefix(norm, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." || strings.ContainsRune(seg, '.') {
			return false
		}
	}
	first := norm
	if i := strings.IndexByte(norm[1:], '/'); i >= 0 {
		first = norm[:i+1]
	}
	if _, err := os.Lstat(first); !os.IsNotExist(err) {
		return false
	}
	return true
}

func protectedArgumentPath(value string) bool {
	value = normalizeReadonlySlash(value)
	if strings.HasPrefix(value, "~") && value != "~" && !strings.HasPrefix(value, "~/") {
		// Bare "~" and "~/..." have a known home expansion; "~user" and other
		// tilde forms cannot be proven safe.
		return true
	}
	if protected(value) {
		return true
	}
	slash := "/" + strings.ToLower(value) + "/"
	if strings.Contains(slash, "/proc/") && strings.Contains(slash, "/environ/") {
		return true
	}
	for _, seg := range strings.Split(value, "/") {
		if readonlyCredentialSegment(seg) || strings.EqualFold(seg, ".lark-cli") || strings.EqualFold(seg, ".envrc") {
			return true
		}
	}
	return false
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
	if protected(policy.mask(target)) {
		return "", false
	}
	physical, ok := physicalPath(target)
	if !ok || protected(policy.mask(physical)) || !policy.inReadScope(target, physical) {
		return "", false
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

func (policy scope) inReadScope(target, physical string) bool {
	if policy.strictWorkspace && !within(physical, policy.root) {
		return false
	}
	if policy.scratchState != "" && policy.inRootScope(target) && !within(physical, policy.root) {
		return false
	}
	if sp := identity.SpaceAt(physical); sp != "" && sp != policy.space {
		return false
	}
	for _, dir := range policy.state {
		if within(physical, dir) && !(policy.managedStateFor(policy.root) == dir && within(physical, policy.root)) {
			return false
		}
	}
	return true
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

func (policy scope) protectedAncestor(target string) bool {
	if filepath.Dir(target) == target || within(policy.home, target) {
		return true
	}
	for _, dir := range policy.state {
		if within(dir, target) {
			return true
		}
	}
	return false
}

func (policy scope) readPath(arg, cwd string, recursive bool) (allowed bool) {
	defer func() {
		if !allowed && policy.denied != nil {
			*policy.denied = true
		}
	}()
	if !policy.local() {
		return policy.workspacePath(arg, cwd)
	}
	if strings.ContainsRune(arg, '*') && !strings.ContainsAny(arg, "?[]{}$~\\") {
		return policy.readGlobPath(arg, cwd, recursive)
	}
	return policy.readLiteralPath(arg, cwd, recursive)
}

func (policy scope) readLiteralPath(arg, cwd string, recursive bool) bool {
	if !policy.validPathSyntax(arg, cwd, true) {
		return policy.readToolResult(arg, cwd)
	}
	return policy.readResolvedPath(arg, cwd, recursive)
}

// Exempt only the .claude component of a single local tool output. Neither
// glob expansion nor an alias into the protected tree can claim this exception.
func (policy scope) readToolResult(arg, cwd string) bool {
	if !policy.local() || policy.strictWorkspace || policy.home == "" || strings.ContainsAny(arg, "\x00\\*?[]{}$") ||
		hasDotDotSegment(arg) || hasWindowsDrivePrefix(arg) || isUnsafeCrossOSOrUNCPath(arg) {
		return false
	}
	target := arg
	if !filepath.IsAbs(arg) {
		target = cwd + string(filepath.Separator) + arg
	}
	home, rel, ok := strings.Cut(filepath.ToSlash(target), "/.claude/projects/")
	if !ok || protectedArgumentPath(home) || protectedArgumentPath(rel) {
		return false
	}
	parts := strings.Split(rel, "/")
	if len(parts) != 4 || parts[2] != "tool-results" || strings.HasPrefix(identity.FoldName(parts[3]), "settings") ||
		strings.HasPrefix(parts[3], ".") {
		return false
	}
	for _, part := range parts {
		if part == "" || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
	}
	if home != policy.home {
		if userHome, err := os.UserHomeDir(); err != nil || home != userHome {
			return false
		}
	}
	physical, err := filepath.EvalSymlinks(target)
	if err != nil || physical != filepath.Join(policy.home, ".claude", "projects", rel) ||
		protected(policy.home) || !policy.inReadScope(target, physical) || policy.protectedAncestor(physical) {
		return false
	}
	info, err := os.Lstat(target)
	if err != nil || !info.Mode().IsRegular() || !singleLink(target, info) {
		return false
	}
	current, err := os.Stat(target)
	return err == nil && current.Mode().IsRegular() && os.SameFile(info, current)
}

func (policy scope) readExpandedPath(arg, cwd string, recursive bool) bool {
	if arg == "" || strings.ContainsRune(arg, '\x00') || hasWindowsDrivePrefix(arg) || isUnsafeCrossOSOrUNCPath(arg) {
		return false
	}
	if readonlyGuardedDir(policy.mask(cwd)) || readonlyGuardedTarget(policy.mask(arg), policy.mask(cwd)) {
		return false
	}
	for _, seg := range strings.Split(normalizeReadonlySlash(policy.mask(arg)), "/") {
		if seg == ".." || readonlyCredentialSegment(seg) {
			return false
		}
	}
	return policy.readResolvedPath(arg, cwd, recursive)
}

func (policy scope) readResolvedPath(arg, cwd string, recursive bool) bool {
	for _, seg := range strings.Split(normalizeReadonlySlash(arg), "/") {
		if seg != "." && seg != ".." && (strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ")) {
			return false
		}
	}
	target, ok := policy.resolve(arg, cwd)
	if !ok || !recursive {
		return ok
	}
	if policy.protectedAncestor(target) || within(filepath.Join(policy.home, ".config", "gh"), target) || within(filepath.Join(policy.home, "Library", "Keychains"), target) {
		return false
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
	if os.IsNotExist(err) {
		// resolve has already checked the physical parent chain and missing
		// suffix. A recursive reader must also have a safe existing parent.
		for parent := filepath.Dir(target); ; parent = filepath.Dir(parent) {
			if policy.protectedAncestor(parent) {
				return false
			}
			dir, err := os.Lstat(parent)
			if !os.IsNotExist(err) {
				return err == nil && dir.IsDir() && policy.inReadScope(parent, parent)
			}
		}
	}
	if err != nil {
		return false
	}
	if !info.IsDir() {
		return true
	}
	remaining := 100000
	return policy.inspectTree(target, target, &remaining, 0)
}

// readGlobPath validates a non-leading `*`-only glob pattern on the local
// filesystem, refusing credential patterns/segments, protected ancestors,
// unreadable directories, and unsafe unmatched suffixes, and requiring every
// matched path (and traversed intermediate directory) to satisfy policy.readPath.
func (policy scope) readGlobPath(arg, cwd string, recursive bool) bool {
	if arg == "" || strings.ContainsRune(arg, '\x00') || strings.HasPrefix(arg, "-") ||
		strings.HasPrefix(arg, "*") || hasWindowsDrivePrefix(arg) || isUnsafeCrossOSOrUNCPath(arg) {
		return false
	}
	norm := normalizeReadonlySlash(arg)
	isAbs := strings.HasPrefix(norm, "/")
	segs := strings.Split(norm, "/")
	for i, seg := range segs {
		if seg == ".." {
			return false
		}
		if seg == "" {
			if i == 0 && isAbs {
				continue
			}
			return false
		}
		if seg == "." && i == 0 {
			continue
		}
		if strings.HasPrefix(seg, ".") || readonlyCredentialSegment(seg) {
			return false
		}
		if strings.ContainsRune(seg, '*') {
			lower := strings.ToLower(seg)
			for _, bad := range []string{".env", ".pem", ".key", ".cred", ".p12", ".pfx", ".keychain", "hub.json", "credentials", "secrets", "id_rsa", "id_ed25519", "id_ecdsa", ".ssh", ".aws", ".persona"} {
				if strings.Contains(lower, bad) {
					return false
				}
			}
		}
	}
	// Resolve the static parent directory prefix before the first wildcard segment,
	// preserving "/" when a root-anchored glob starts with a wildcard component.
	firstWild := -1
	for i, seg := range segs {
		if strings.ContainsRune(seg, '*') {
			firstWild = i
			break
		}
	}
	if firstWild < 0 {
		return false
	}
	var dir string
	if isAbs {
		if firstWild <= 1 {
			dir = "/"
		} else {
			dir = strings.Join(segs[:firstWild], "/")
		}
	} else if firstWild == 0 {
		dir = "."
	} else {
		dir = strings.Join(segs[:firstWild], "/")
	}
	if !policy.readPath(dir, cwd, false) {
		return false
	}
	resolvedDir, ok := policy.resolve(dir, cwd)
	if !ok {
		return false
	}
	if policy.protectedAncestor(resolvedDir) ||
		within(filepath.Join(policy.home, ".config", "gh"), resolvedDir) ||
		within(filepath.Join(policy.home, "Library", "Keychains"), resolvedDir) {
		return false
	}
	wildSegs := segs[firstWild:]
	relPrefix := dir
	if !isAbs && relPrefix == "." {
		relPrefix = ""
	}
	matches, ok := policy.expandReadonlyGlob(resolvedDir, relPrefix, cwd, wildSegs)
	if !ok {
		return false
	}
	if len(matches) == 0 {
		// Unmatched globs are only allowed for a single leaf segment with a fixed,
		// non-wildcard, non-credential suffix (e.g. `*.go`).
		if len(wildSegs) != 1 {
			return false
		}
		return safeUnmatchedGlobLeaf(wildSegs[0])
	}
	for _, m := range matches {
		if !policy.readExpandedPath(m, cwd, recursive) {
			return false
		}
	}
	return true
}

func safeUnmatchedGlobLeaf(leaf string) bool {
	dot := strings.LastIndexByte(leaf, '.')
	if dot < 0 || dot == len(leaf)-1 {
		return false
	}
	suffix := leaf[dot:]
	if strings.ContainsRune(suffix, '*') {
		return false
	}
	return !readonlyCredentialSegment("x" + suffix)
}

// expandReadonlyGlob expands wildcard segments directly beneath resolvedDir
// without passing cwd through filepath.Glob (so glob metacharacters like `[id]`
// in cwd are treated literally) and fails closed on directory read errors or
// unsafe intermediate directories.
func (policy scope) expandReadonlyGlob(resolvedDir, relPrefix, cwd string, wildSegs []string) ([]string, bool) {
	const maxGlobEntries = 10000
	remaining := maxGlobEntries
	var matches []string
	var walk func(curDir, relDir string, idx int) bool
	walk = func(curDir, relDir string, idx int) bool {
		seg := wildSegs[idx]
		isLast := idx == len(wildSegs)-1
		if !strings.ContainsRune(seg, '*') {
			next := filepath.Join(curDir, seg)
			relNext := seg
			if relDir != "" {
				relNext = filepath.Join(relDir, seg)
			}
			if _, err := os.Lstat(next); err != nil {
				return os.IsNotExist(err)
			}
			if isLast {
				remaining--
				if remaining < 0 {
					return false
				}
				matches = append(matches, relNext)
				return true
			}
			if !policy.readExpandedPath(relNext, cwd, false) {
				return false
			}
			info, err := os.Stat(next)
			if err != nil {
				return os.IsNotExist(err)
			}
			if !info.IsDir() {
				return true
			}
			return walk(next, relNext, idx+1)
		}
		entries, err := os.ReadDir(curDir)
		if err != nil {
			// Only an initially absent static parent directory may produce zero matches;
			// EACCES or unreadable intermediate directories fail closed.
			return idx == 0 && os.IsNotExist(err)
		}
		remaining -= len(entries)
		if remaining < 0 {
			return false
		}
		for _, entry := range entries {
			name := entry.Name()
			matched, err := path.Match(seg, name)
			if err != nil {
				return false
			}
			if !matched {
				continue
			}
			next := filepath.Join(curDir, name)
			relNext := name
			if relDir != "" {
				relNext = filepath.Join(relDir, name)
			}
			if isLast {
				matches = append(matches, relNext)
				continue
			}
			if entry.Type()&os.ModeSymlink != 0 {
				if !policy.readExpandedPath(relNext, cwd, false) {
					return false
				}
				info, err := os.Stat(next)
				if err != nil {
					return false
				}
				if !info.IsDir() {
					continue
				}
				if !walk(next, relNext, idx+1) {
					return false
				}
				continue
			}
			if !entry.IsDir() {
				continue
			}
			if !policy.readExpandedPath(relNext, cwd, false) {
				return false
			}
			if !walk(next, relNext, idx+1) {
				return false
			}
		}
		return true
	}
	if !walk(resolvedDir, relPrefix, 0) {
		return nil, false
	}
	return matches, true
}

// Limit both directory fan-out and depth. Never treat a partial scan,
// a special file inside an external tree as proof of safety.
func (policy scope) inspectTree(dir, treeRoot string, remaining *int, depth int) bool {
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
			if sp := identity.SpaceOf(name); sp != "" && sp != policy.space {
				return false
			}
			if entry.Type()&os.ModeSymlink != 0 {
				// A link is safe only if its resolved target is in this same
				// fully inspected tree and passes all normal node path checks.
				target, ok := policy.resolve(name, dir)
				if !ok || !within(target, treeRoot) {
					return false
				}
				continue
			}
			if entry.IsDir() {
				if !policy.inspectTree(name, treeRoot, remaining, depth+1) {
					return false
				}
			} else if !entry.Type().IsRegular() {
				return false
			}
		}
	}
}
