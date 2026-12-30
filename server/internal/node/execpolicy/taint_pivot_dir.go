package execpolicy

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
)

const (
	maxTaintDirFrames = 16
	maxTaintDirStack  = 16
	maxTaintForItems  = 8
)

type shellWord struct {
	text    string
	dynamic bool
}

type dirSlot struct {
	path    string
	unknown bool
}

type shellDirFrame struct {
	cwd    dirSlot
	oldCwd dirSlot
	hasOld bool
	stack  []dirSlot // pushd stack; top of stack is stack[len(stack)-1]
}

func (f shellDirFrame) clone() shellDirFrame {
	return shellDirFrame{
		cwd:    f.cwd,
		oldCwd: f.oldCwd,
		hasOld: f.hasOld,
		stack:  slices.Clone(f.stack),
	}
}

func (f shellDirFrame) equal(o shellDirFrame) bool {
	return f.cwd == o.cwd && f.oldCwd == o.oldCwd && f.hasOld == o.hasOld && slices.Equal(f.stack, o.stack)
}

type shellDirState struct {
	frames []shellDirFrame
}

func newShellDirState(baseCwd string) shellDirState {
	return shellDirState{
		frames: []shellDirFrame{{cwd: dirSlot{path: baseCwd}}},
	}
}

func (s shellDirState) clone() shellDirState {
	out := make([]shellDirFrame, len(s.frames))
	for i, f := range s.frames {
		out[i] = f.clone()
	}
	return shellDirState{frames: out}
}

func (s *shellDirState) addFrame(f shellDirFrame) {
	for _, existing := range s.frames {
		if existing.equal(f) {
			return
		}
	}
	if len(s.frames) < maxTaintDirFrames {
		s.frames = append(s.frames, f.clone())
		return
	}
	// When the frame set saturates, collapse the tail into an unknown cwd slot
	// so truncating branches can never silently drop a protected directory.
	for _, existing := range s.frames {
		if existing.cwd.unknown {
			return
		}
	}
	s.frames[len(s.frames)-1] = shellDirFrame{cwd: dirSlot{unknown: true}}
}

func (s *shellDirState) merge(other shellDirState) {
	for _, f := range other.frames {
		s.addFrame(f)
	}
}

func (s shellDirState) equal(other shellDirState) bool {
	if len(s.frames) != len(other.frames) {
		return false
	}
	for _, f := range s.frames {
		if !slices.ContainsFunc(other.frames, func(o shellDirFrame) bool { return f.equal(o) }) {
			return false
		}
	}
	return true
}

func (s shellDirState) uniqueKnownCwd() (string, bool) {
	if len(s.frames) == 0 {
		return "", false
	}
	first := s.frames[0].cwd
	if first.unknown || first.path == "" {
		return "", false
	}
	for _, f := range s.frames[1:] {
		if f.cwd != first {
			return "", false
		}
	}
	return first.path, true
}

func (s shellDirState) uniqueKnownOldCwd() (string, bool) {
	if len(s.frames) == 0 {
		return "", false
	}
	first := s.frames[0]
	if !first.hasOld || first.oldCwd.unknown || first.oldCwd.path == "" {
		return "", false
	}
	for _, f := range s.frames[1:] {
		if !f.hasOld || f.oldCwd != first.oldCwd {
			return "", false
		}
	}
	return first.oldCwd.path, true
}

func resolveHomeSlot(scopeHome string, hasScopeHome bool, fallbackHome string) dirSlot {
	if !hasScopeHome {
		return dirSlot{unknown: true}
	}
	if scopeHome != "" && scopeHome != "$HOME" && scopeHome != "${HOME}" {
		if filepath.IsAbs(scopeHome) {
			return dirSlot{path: filepath.Clean(scopeHome)}
		}
		return dirSlot{unknown: true}
	}
	if fallbackHome != "" && filepath.IsAbs(fallbackHome) {
		return dirSlot{path: filepath.Clean(fallbackHome)}
	}
	return dirSlot{path: "~"}
}

func joinHomeRelative(h dirSlot, rest string) dirSlot {
	if h.unknown {
		return dirSlot{unknown: true}
	}
	if h.path == "~" {
		const sentinel = "/__persona_home__"
		joined := filepath.Join(sentinel, rest)
		if joined == sentinel {
			return dirSlot{path: "~"}
		}
		if sub, ok := strings.CutPrefix(joined, sentinel+"/"); ok {
			return dirSlot{path: "~/" + sub}
		}
		return dirSlot{unknown: true}
	}
	return dirSlot{path: filepath.Join(h.path, rest)}
}

func resolveDirSlot(raw string, dynamic bool, cur dirSlot, scopeHome string, hasScopeHome bool, fallbackHome string) dirSlot {
	if dynamic {
		return dirSlot{unknown: true}
	}
	if raw == "" {
		return cur
	}
	if raw == "~" || raw == "~/" || raw == "$HOME" || raw == "$HOME/" || raw == "${HOME}" || raw == "${HOME}/" {
		return resolveHomeSlot(scopeHome, hasScopeHome, fallbackHome)
	}
	for _, pfx := range []string{"~/", "$HOME/", "${HOME}/"} {
		if rest, ok := strings.CutPrefix(raw, pfx); ok {
			return joinHomeRelative(resolveHomeSlot(scopeHome, hasScopeHome, fallbackHome), rest)
		}
	}
	if strings.HasPrefix(raw, "~") {
		// ~user expands to another user's home directory, which varies by host.
		return dirSlot{unknown: true}
	}
	if filepath.IsAbs(raw) {
		return dirSlot{path: filepath.Clean(raw)}
	}
	if cur.unknown {
		return dirSlot{unknown: true}
	}
	if cur.path == "" {
		clean := filepath.Clean(raw)
		if clean == "." {
			return dirSlot{}
		}
		if clean == ".." || strings.HasPrefix(clean, "../") {
			return dirSlot{unknown: true}
		}
		return dirSlot{path: clean}
	}
	if cur.path == "~" || strings.HasPrefix(cur.path, "~/") {
		baseRest := strings.TrimPrefix(strings.TrimPrefix(cur.path, "~"), "/")
		return joinHomeRelative(dirSlot{path: "~"}, filepath.Join(baseRest, raw))
	}
	joined := filepath.Join(cur.path, raw)
	if !filepath.IsAbs(cur.path) && (joined == ".." || strings.HasPrefix(joined, "../")) {
		return dirSlot{unknown: true}
	}
	return dirSlot{path: joined}
}

func isCDOptionFlag(s string) bool {
	if len(s) < 2 || s[0] != '-' || s == "--" {
		return false
	}
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case 'L', 'P', 'e', '@':
		default:
			return false
		}
	}
	return true
}

func (s shellDirState) applyCD(args []shellWord, envScope *shellVarScope, fallbackHome string) (okState, failState shellDirState) {
	failState = s.clone()
	var positional []shellWord
	afterDD := false
	for _, a := range args {
		if !afterDD && !a.dynamic {
			if a.text == "--" {
				afterDD = true
				continue
			}
			if a.text == "-" {
				afterDD = true
				positional = append(positional, a)
				continue
			}
			if isCDOptionFlag(a.text) {
				continue
			}
		}
		positional = append(positional, a)
	}

	scopeHome, hasScopeHome := envScope.vals["HOME"]
	cdpath, hasCDPath := envScope.vals["CDPATH"]
	oldEnv, hasOldEnv := envScope.vals["OLDPWD"]

	var next shellDirState
	for _, f := range s.frames {
		nf := f.clone()
		switch len(positional) {
		case 0:
			nf.oldCwd, nf.hasOld = nf.cwd, true
			nf.cwd = resolveHomeSlot(scopeHome, hasScopeHome, fallbackHome)
		case 1:
			arg := positional[0]
			if !arg.dynamic && arg.text == "-" {
				if nf.hasOld {
					nf.cwd, nf.oldCwd = nf.oldCwd, nf.cwd
				} else if hasOldEnv && filepath.IsAbs(oldEnv) {
					nf.oldCwd, nf.hasOld = nf.cwd, true
					nf.cwd = dirSlot{path: filepath.Clean(oldEnv)}
				} else {
					nf.oldCwd, nf.hasOld = nf.cwd, true
					nf.cwd = dirSlot{unknown: true}
				}
			} else if hasCDPath && cdpath != "" && !arg.dynamic && arg.text != "" &&
				!filepath.IsAbs(arg.text) && !strings.HasPrefix(arg.text, ".") && !strings.HasPrefix(arg.text, "~") {
				nf.oldCwd, nf.hasOld = nf.cwd, true
				nf.cwd = dirSlot{unknown: true}
			} else {
				target := resolveDirSlot(arg.text, arg.dynamic, nf.cwd, scopeHome, hasScopeHome, fallbackHome)
				nf.oldCwd, nf.hasOld = nf.cwd, true
				nf.cwd = target
			}
		default:
			// Multi-argument forms such as zsh "cd old new" cannot be resolved statically.
			nf.oldCwd, nf.hasOld = nf.cwd, true
			nf.cwd = dirSlot{unknown: true}
		}
		next.addFrame(nf)
	}
	return next, failState
}

func parseDirStackIndex(raw string, size int) (idx int, isRot bool, valid bool) {
	if len(raw) < 2 || (raw[0] != '+' && raw[0] != '-') {
		return 0, false, false
	}
	n, err := strconv.Atoi(raw[1:])
	if err != nil || n < 0 {
		return 0, false, false
	}
	if raw[0] == '+' {
		if n >= size {
			return 0, true, false
		}
		return n, true, true
	}
	pos := size - 1 - n
	if pos < 0 || pos >= size {
		return 0, true, false
	}
	return pos, true, true
}

func frameToDirList(f shellDirFrame) []dirSlot {
	list := make([]dirSlot, 0, 1+len(f.stack))
	list = append(list, f.cwd)
	for i := len(f.stack) - 1; i >= 0; i-- {
		list = append(list, f.stack[i])
	}
	return list
}

func dirListToFrame(list []dirSlot, oldCwd dirSlot, hasOld bool) shellDirFrame {
	f := shellDirFrame{cwd: list[0], oldCwd: oldCwd, hasOld: hasOld}
	if len(list) > 1 {
		f.stack = make([]dirSlot, 0, len(list)-1)
		for i := len(list) - 1; i >= 1; i-- {
			f.stack = append(f.stack, list[i])
		}
		if len(f.stack) > maxTaintDirStack {
			f.stack = f.stack[len(f.stack)-maxTaintDirStack:]
		}
	}
	return f
}

func (s shellDirState) applyPushd(args []shellWord, envScope *shellVarScope, fallbackHome string) (okState, failState shellDirState) {
	failState = s.clone()
	noCD, afterDD := false, false
	var positional []shellWord
	for _, a := range args {
		if !afterDD && !a.dynamic {
			if a.text == "--" {
				afterDD = true
				continue
			}
			if a.text == "-n" {
				noCD = true
				continue
			}
		}
		positional = append(positional, a)
	}

	scopeHome, hasScopeHome := envScope.vals["HOME"]
	var next shellDirState
	for _, f := range s.frames {
		nf := f.clone()
		switch len(positional) {
		case 0:
			// Bare pushd swaps cwd with the top of the directory stack.
			if len(nf.stack) > 0 {
				top := nf.stack[len(nf.stack)-1]
				nf.stack[len(nf.stack)-1] = nf.cwd
				if !noCD {
					nf.oldCwd, nf.hasOld = nf.cwd, true
					nf.cwd = top
				}
			}
		case 1:
			arg := positional[0]
			if !arg.dynamic && len(arg.text) >= 2 && (arg.text[0] == '+' || arg.text[0] == '-') {
				list := frameToDirList(nf)
				if idx, isRot, valid := parseDirStackIndex(arg.text, len(list)); isRot {
					if valid && idx > 0 {
						rotated := append(slices.Clone(list[idx:]), list[:idx]...)
						if noCD {
							// Rotate only the stack entries behind cwd.
							nf = dirListToFrame(append([]dirSlot{nf.cwd}, rotated[1:]...), nf.oldCwd, nf.hasOld)
						} else {
							nf = dirListToFrame(rotated, nf.cwd, true)
						}
					}
					break
				}
			}
			target := resolveDirSlot(arg.text, arg.dynamic, nf.cwd, scopeHome, hasScopeHome, fallbackHome)
			if noCD {
				nf.stack = append(nf.stack, target)
			} else {
				nf.stack = append(nf.stack, nf.cwd)
				nf.oldCwd, nf.hasOld = nf.cwd, true
				nf.cwd = target
			}
			if len(nf.stack) > maxTaintDirStack {
				nf.stack = nf.stack[len(nf.stack)-maxTaintDirStack:]
			}
		default:
			nf.oldCwd, nf.hasOld = nf.cwd, true
			nf.cwd = dirSlot{unknown: true}
		}
		next.addFrame(nf)
	}
	return next, failState
}

func (s shellDirState) applyPopd(args []shellWord) (okState, failState shellDirState) {
	noCD, afterDD := false, false
	var positional []shellWord
	for _, a := range args {
		if !afterDD && !a.dynamic {
			if a.text == "--" {
				afterDD = true
				continue
			}
			if a.text == "-n" {
				noCD = true
				continue
			}
		}
		positional = append(positional, a)
	}

	for _, f := range s.frames {
		nf := f.clone()
		if len(nf.stack) == 0 {
			failState.addFrame(nf)
			continue
		}
		if len(positional) == 0 {
			top := nf.stack[len(nf.stack)-1]
			nf.stack = nf.stack[:len(nf.stack)-1]
			if !noCD {
				nf.oldCwd, nf.hasOld = nf.cwd, true
				nf.cwd = top
			}
			okState.addFrame(nf)
			continue
		}
		arg := positional[0]
		list := frameToDirList(nf)
		if !arg.dynamic {
			if idx, isRot, valid := parseDirStackIndex(arg.text, len(list)); isRot && valid {
				removed := append(slices.Clone(list[:idx]), list[idx+1:]...)
				if idx == 0 && !noCD {
					nf = dirListToFrame(removed, nf.cwd, true)
				} else {
					if idx == 0 {
						removed[0] = nf.cwd
					}
					nf = dirListToFrame(removed, nf.oldCwd, nf.hasOld)
				}
				okState.addFrame(nf)
				continue
			}
		}
		failState.addFrame(nf)
		nf.cwd = dirSlot{unknown: true}
		okState.addFrame(nf)
	}
	if len(okState.frames) == 0 {
		okState = failState.clone()
	}
	if len(failState.frames) == 0 {
		failState = okState.clone()
	}
	return okState, failState
}

func isRelativeRMTarget(target string) bool {
	t := strings.TrimSpace(target)
	if t == "" {
		return false
	}
	if filepath.IsAbs(t) {
		return false
	}
	for _, pfx := range []string{"~", "$HOME", "${HOME}", "$TMPDIR/", "${TMPDIR}/"} {
		if t == pfx || strings.HasPrefix(t, pfx+"/") || strings.HasPrefix(t, pfx) && strings.HasSuffix(pfx, "/") {
			return false
		}
	}
	return true
}

func isRootGlobTarget(clean string) bool {
	return clean != "/" && filepath.Dir(clean) == "/" && strings.ContainsAny(filepath.Base(clean), "*?[")
}

func (in *taintShellInspector) isDestructiveRM(target string, scope *shellVarScope) bool {
	if scope == nil || len(scope.dirs.frames) == 0 {
		return isDestructiveRMTarget(target, in.baseCwd, in.baseCwd, in.home)
	}
	for _, f := range scope.dirs.frames {
		if f.cwd.unknown {
			if isRelativeRMTarget(target) {
				return true
			}
			if isDestructiveRMTarget(target, "", in.baseCwd, in.home) {
				return true
			}
			continue
		}
		if isDestructiveRMTarget(target, f.cwd.path, in.baseCwd, in.home) {
			return true
		}
	}
	return false
}

func isAllASCII(s string, check func(byte) bool) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !check(s[i]) {
			return false
		}
	}
	return true
}

func isASCIIDigit(b byte) bool      { return b >= '0' && b <= '9' }
func isASCIILowerAlpha(b byte) bool { return b >= 'a' && b <= 'z' }

func isBlockDiskTail(rest string) bool {
	if rest == "" || !isASCIILowerAlpha(rest[0]) {
		return false
	}
	i := 0
	for i < len(rest) && isASCIILowerAlpha(rest[i]) {
		i++
	}
	return i == len(rest) || isAllASCII(rest[i:], isASCIIDigit)
}

func isIndexedPartitionTail(rest string) bool {
	if rest == "" || !isASCIIDigit(rest[0]) {
		return false
	}
	i := 0
	for i < len(rest) && isASCIIDigit(rest[i]) {
		i++
	}
	if i == len(rest) {
		return true
	}
	return rest[i] == 'p' && isAllASCII(rest[i+1:], isASCIIDigit)
}

func isNVMeTail(rest string) bool {
	i := 0
	for i < len(rest) && isASCIIDigit(rest[i]) {
		i++
	}
	if i == 0 || i >= len(rest) || rest[i] != 'n' {
		return false
	}
	return isIndexedPartitionTail(rest[i+1:])
}

func isBSDDiskTail(rest string) bool {
	i := 0
	for i < len(rest) && isASCIIDigit(rest[i]) {
		i++
	}
	if i == 0 {
		return false
	}
	for i < len(rest) {
		if rest[i] != 's' {
			return false
		}
		i++
		start := i
		for i < len(rest) && isASCIIDigit(rest[i]) {
			i++
		}
		if i == start {
			return false
		}
	}
	return true
}

// isLikelyBlockDeviceRelPath checks whether a relative path under an unknown
// directory names a raw disk or block device (avoiding regular files like disk.img).
func isLikelyBlockDeviceRelPath(p string) bool {
	clean := filepath.Clean(strings.TrimSpace(p))
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return false
	}
	if rest, ok := strings.CutPrefix(clean, "dev/"); ok {
		return isDestructiveBlockDevice("/dev/" + rest)
	}
	if !isDestructiveBlockDevice("/dev/" + clean) {
		return false
	}
	for _, dir := range []string{"mapper/", "disk/", "md/"} {
		if strings.HasPrefix(clean, dir) {
			return true
		}
	}
	if strings.Contains(clean, "/") {
		return false
	}
	if slices.Contains([]string{"mem", "kmem", "port"}, clean) {
		return true
	}
	for _, pfx := range []string{"xvd", "sd", "vd", "hd"} {
		if rest, ok := strings.CutPrefix(clean, pfx); ok && isBlockDiskTail(rest) {
			return true
		}
	}
	if rest, ok := strings.CutPrefix(clean, "nvme"); ok && isNVMeTail(rest) {
		return true
	}
	for _, pfx := range []string{"mmcblk", "loop", "md", "nbd"} {
		if rest, ok := strings.CutPrefix(clean, pfx); ok && isIndexedPartitionTail(rest) {
			return true
		}
	}
	for _, pfx := range []string{"dm-", "zram"} {
		if rest, ok := strings.CutPrefix(clean, pfx); ok && isAllASCII(rest, isASCIIDigit) {
			return true
		}
	}
	for _, pfx := range []string{"rdisk", "disk", "ada", "da"} {
		if rest, ok := strings.CutPrefix(clean, pfx); ok && isBSDDiskTail(rest) {
			return true
		}
	}
	return false
}

// isUnknownDirCredentialRelPath conservatively flags relative paths under an
// unknown directory that match sensitive directory prefixes or canonical credential
// filenames aligned with isCredentialPath, without flagging ordinary project files.
func isUnknownDirCredentialRelPath(p, home string) bool {
	clean := filepath.Clean(strings.TrimSpace(p))
	if clean == "" || clean == "." || clean == ".." {
		return false
	}
	trimmed := strings.TrimPrefix(clean, "./")
	if isCredentialPath("/"+trimmed, home) {
		return true
	}
	folded := identity.FoldName(trimmed)
	if slices.Contains([]string{
		"credentials", "hub.json", "shadow", "authorized_keys",
		"config", "config.json",
	}, folded) {
		return true
	}
	base := identity.FoldName(filepath.Base(trimmed))
	return slices.Contains([]string{"id_ecdsa_sk", "id_ed25519_sk", "id_xmss"}, base) || strings.Contains(base, "keychain")
}

func (in *taintShellInspector) isDestructiveDevice(path string, scope *shellVarScope) bool {
	p := strings.TrimSpace(path)
	if p == "" {
		return false
	}
	if isDestructiveBlockDevice(p) {
		return true
	}
	if filepath.IsAbs(p) || scope == nil {
		return false
	}
	for _, f := range scope.dirs.frames {
		if f.cwd.unknown {
			if isLikelyBlockDeviceRelPath(p) {
				return true
			}
			continue
		}
		if !filepath.IsAbs(f.cwd.path) {
			continue
		}
		if isDestructiveBlockDevice(filepath.Join(f.cwd.path, p)) {
			return true
		}
	}
	return false
}

func (in *taintShellInspector) isCredPath(raw string, scope *shellVarScope) bool {
	p := strings.TrimSpace(raw)
	if p == "" {
		return false
	}
	if isCredentialPath(p, in.home) {
		return true
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "~") || scope == nil {
		return false
	}
	for _, f := range scope.dirs.frames {
		if f.cwd.unknown {
			if isUnknownDirCredentialRelPath(p, in.home) {
				return true
			}
			continue
		}
		if f.cwd.path == "" {
			continue
		}
		var resolved string
		if f.cwd.path == "~" || strings.HasPrefix(f.cwd.path, "~/") {
			resolved = f.cwd.path + "/" + p
		} else {
			resolved = filepath.Join(f.cwd.path, p)
		}
		if isCredentialPath(resolved, in.home) {
			return true
		}
	}
	return false
}

func (in *taintShellInspector) argReferencesCredentialInScope(v string, scope *shellVarScope) bool {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "@") || strings.HasPrefix(v, "<") {
		return in.isCredPath(v[1:], scope)
	}
	if _, rhs, ok := strings.Cut(v, "=@"); ok {
		return in.isCredPath(rhs, scope)
	}
	if _, rhs, ok := strings.Cut(v, "=<"); ok {
		return in.isCredPath(rhs, scope)
	}
	// Plain data payloads without @/< are not resolved against cwd so literal bodies
	// such as JSON payloads do not false-positive when cwd is inside a dot-directory.
	return isCredentialPath(v, in.home)
}

func (in *taintShellInspector) isCredentialReadCommandInScope(prog string, args []string, scope *shellVarScope) bool {
	switch prog {
	case "env", "printenv":
		return true
	case "security":
		for _, a := range args {
			if !strings.HasPrefix(a, "-") {
				return a == "find-generic-password" || a == "find-internet-password" || a == "dump-keychain"
			}
		}
	case "cat", "head", "tail", "less", "more", "base64", "xxd", "od", "grep", "awk", "sed", "jq", "cp", "tar", "zip", "gzip":
		return slices.ContainsFunc(args, func(a string) bool {
			return !strings.HasPrefix(a, "-") && in.isCredPath(a, scope)
		})
	}
	return false
}
