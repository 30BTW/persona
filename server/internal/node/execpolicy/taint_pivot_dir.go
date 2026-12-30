package execpolicy

import (
	"maps"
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

type shellWordVariant struct {
	text       string
	dynamic    bool
	unknownDir bool
}

type shellWord struct {
	text     string
	dynamic  bool
	variants []shellWordVariant // aligned with scope.dirs.frames when values differ by path
}

func (w shellWord) allVariants() []shellWordVariant {
	if len(w.variants) > 0 {
		return w.variants
	}
	return []shellWordVariant{{text: w.text, dynamic: w.dynamic}}
}

func (w shellWord) variantAt(i int) shellWordVariant {
	if len(w.variants) == 1 {
		return w.variants[0]
	}
	if i >= 0 && i < len(w.variants) {
		return w.variants[i]
	}
	return shellWordVariant{text: w.text, dynamic: w.dynamic}
}

func (w shellWord) cutPrefix(prefix string) shellWord {
	w.text = strings.TrimPrefix(w.text, prefix)
	if len(w.variants) > 0 {
		w.variants = slices.Clone(w.variants)
		for i := range w.variants {
			v := &w.variants[i]
			v.text = strings.TrimPrefix(v.text, prefix)
		}
	}
	return w
}

type dirSlot struct {
	path    string
	unknown bool
}

type shellDirFrame struct {
	cwd        dirSlot
	oldCwd     dirSlot
	hasOld     bool
	stack      []dirSlot // pushd stack; top of stack is stack[len(stack)-1]
	bindings   *shellBindings
	saved      *shellDirFrame // binding snapshot for a temporary command environment
	dirChanged bool           // changeDirectory ran during the current temporary command
}

func (f shellDirFrame) clone() shellDirFrame {
	f.stack = slices.Clone(f.stack)
	return f
}

func (f shellDirFrame) equal(o shellDirFrame) bool {
	if f.cwd != o.cwd || f.oldCwd != o.oldCwd || f.hasOld != o.hasOld || f.saved != o.saved || !slices.Equal(f.stack, o.stack) {
		return false
	}
	return f.bindings == o.bindings || f.bindings != nil && o.bindings != nil &&
		f.bindings.totalBytes == o.bindings.totalBytes && maps.Equal(f.bindings.values, o.bindings.values)
}

func (f *shellDirFrame) changeDirectory(target dirSlot) {
	f.dirChanged = true
	old, known := f.value("PWD")
	if !known {
		old = shellWordVariant{} // Bash stores an empty OLDPWD when PWD was unset.
	}
	f.oldCwd, f.hasOld = f.cwd, true
	if len(target.path) > maxTaintVarBytes {
		target = dirSlot{unknown: true}
	}
	f.cwd = target
	f.updateBinding("PWD", shellWordVariant{}, false)
	f.updateBinding("OLDPWD", old, old != dirValue(f.oldCwd))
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

func (s shellDirState) applyCD(args []shellWord, fallbackHome string) shellDirState {
	var next shellDirState
	for i, f := range s.frames {
		f.applyCD(args, i, fallbackHome)
		next.addFrame(f)
	}
	return next
}

func (f *shellDirFrame) applyCD(args []shellWord, i int, fallbackHome string) {
	var positional shellWordVariant
	count := 0
	afterDD := false
	for _, arg := range args {
		v := arg.variantAt(i)
		if !afterDD && !v.dynamic && !v.unknownDir {
			if v.text == "--" {
				afterDD = true
				continue
			}
			if isCDOptionFlag(v.text) {
				continue
			}
		}
		positional = v
		count++
		afterDD = true
	}
	scopeHome, hasScopeHome := f.literalValue("HOME")
	cdpath, hasCDPath := f.value("CDPATH")
	target := dirSlot{unknown: true}
	switch count {
	case 0:
		target = resolveHomeSlot(scopeHome, hasScopeHome, fallbackHome)
	case 1:
		v := positional
		if !v.dynamic && !v.unknownDir && v.text == "-" {
			// Keep the original binding for expansion and +=. Resolve it only
			// when it is used as a cd operand, relative to this frame's cwd.
			var hasOld bool
			v, hasOld = f.value("OLDPWD")
			if !hasOld {
				break
			}
		}
		if !(hasCDPath && (cdpath.text != "" || cdpath.unknownDir) && v.text != "" && !filepath.IsAbs(v.text) && !strings.HasPrefix(v.text, ".") && !strings.HasPrefix(v.text, "~")) {
			target = resolveDirSlot(v.text, v.dynamic || v.unknownDir, f.cwd, scopeHome, hasScopeHome, fallbackHome)
		}
	}
	f.changeDirectory(target)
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

func (f *shellDirFrame) replaceDirStack(list []dirSlot) {
	f.stack = nil
	if len(list) > 1 {
		f.stack = make([]dirSlot, 0, len(list)-1)
		for i := len(list) - 1; i >= 1; i-- {
			f.stack = append(f.stack, list[i])
		}
		if len(f.stack) > maxTaintDirStack {
			f.stack = f.stack[len(f.stack)-maxTaintDirStack:]
		}
	}
}

func (s shellDirState) applyPushd(args []shellWord, fallbackHome string) shellDirState {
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

	var next shellDirState
	for i, f := range s.frames {
		scopeHome, hasScopeHome := f.literalValue("HOME")
		switch len(positional) {
		case 0:
			nf := f.clone()
			// Bare pushd swaps cwd with the top of the directory stack.
			if len(nf.stack) > 0 {
				top := nf.stack[len(nf.stack)-1]
				nf.stack[len(nf.stack)-1] = nf.cwd
				if !noCD {
					nf.changeDirectory(top)
				}
			}
			next.addFrame(nf)
		case 1:
			v := positional[0].variantAt(i)
			nf := f.clone()
			if !v.dynamic && !v.unknownDir && len(v.text) >= 2 && (v.text[0] == '+' || v.text[0] == '-') {
				list := frameToDirList(nf)
				if idx, isRot, valid := parseDirStackIndex(v.text, len(list)); isRot {
					if valid && idx > 0 {
						rotated := append(slices.Clone(list[idx:]), list[:idx]...)
						if !noCD {
							nf.changeDirectory(rotated[0])
						}
						nf.replaceDirStack(rotated)
					}
					next.addFrame(nf)
					continue
				}
			}
			target := resolveDirSlot(v.text, v.dynamic || v.unknownDir, nf.cwd, scopeHome, hasScopeHome, fallbackHome)
			if noCD {
				nf.stack = append(nf.stack, target)
			} else {
				nf.stack = append(nf.stack, nf.cwd)
				nf.changeDirectory(target)
			}
			if len(nf.stack) > maxTaintDirStack {
				nf.stack = nf.stack[len(nf.stack)-maxTaintDirStack:]
			}
			next.addFrame(nf)
		default:
			nf := f.clone()
			nf.changeDirectory(dirSlot{unknown: true})
			next.addFrame(nf)
		}
	}
	return next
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

	for i, f := range s.frames {
		nf := f.clone()
		if len(nf.stack) == 0 {
			failState.addFrame(nf)
			continue
		}
		if len(positional) == 0 {
			top := nf.stack[len(nf.stack)-1]
			nf.stack = nf.stack[:len(nf.stack)-1]
			if !noCD {
				nf.changeDirectory(top)
			}
			okState.addFrame(nf)
			continue
		}
		arg := positional[0].variantAt(i)
		list := frameToDirList(nf)
		if !arg.dynamic && !arg.unknownDir {
			if idx, isRot, valid := parseDirStackIndex(arg.text, len(list)); isRot && valid {
				removed := append(slices.Clone(list[:idx]), list[idx+1:]...)
				if idx == 0 && !noCD {
					nf.changeDirectory(removed[0])
				}
				nf.replaceDirStack(removed)
				okState.addFrame(nf)
				continue
			}
		}
		failState.addFrame(nf)
		nf.changeDirectory(dirSlot{unknown: true})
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

func (in *taintShellInspector) isDestructiveRMWord(w shellWord, scope *shellVarScope) bool {
	if len(w.variants) == 0 {
		return in.isDestructiveRM(w.text, scope)
	}
	aligned := scope != nil && len(w.variants) == len(scope.dirs.frames)
	for i, v := range w.variants {
		if v.unknownDir {
			if isRelativeRMTarget(v.text) || isDestructiveRMTarget(v.text, "", in.baseCwd, in.home) {
				return true
			}
			continue
		}
		if aligned {
			f := scope.dirs.frames[i]
			if f.cwd.unknown {
				if isRelativeRMTarget(v.text) || isDestructiveRMTarget(v.text, "", in.baseCwd, in.home) {
					return true
				}
			} else if isDestructiveRMTarget(v.text, f.cwd.path, in.baseCwd, in.home) {
				return true
			}
			continue
		}
		if in.isDestructiveRM(v.text, scope) {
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

func (in *taintShellInspector) isDestructiveDeviceVariant(path string, unknownDir bool, scope *shellVarScope) bool {
	p := strings.TrimSpace(path)
	if p == "" {
		return false
	}
	if isDestructiveBlockDevice(p) {
		return true
	}
	if filepath.IsAbs(p) {
		return false
	}
	if unknownDir {
		return isLikelyBlockDeviceRelPath(p)
	}
	return in.isDestructiveDevice(p, scope)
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

func (in *taintShellInspector) isCredPathVariant(raw string, unknownDir bool, scope *shellVarScope) bool {
	p := strings.TrimSpace(raw)
	if p == "" {
		return false
	}
	if isCredentialPath(p, in.home) {
		return true
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "~") {
		return false
	}
	if unknownDir {
		return isUnknownDirCredentialRelPath(p, in.home)
	}
	return in.isCredPath(p, scope)
}

func (in *taintShellInspector) isCredPathWord(w shellWord, scope *shellVarScope) bool {
	if len(w.variants) == 0 {
		return in.isCredPath(w.text, scope)
	}
	aligned := scope != nil && len(w.variants) == len(scope.dirs.frames)
	for i, v := range w.variants {
		if v.unknownDir {
			if in.isCredPathVariant(v.text, true, scope) {
				return true
			}
			continue
		}
		if aligned {
			f := scope.dirs.frames[i]
			p := strings.TrimSpace(v.text)
			if p == "" {
				continue
			}
			if isCredentialPath(p, in.home) {
				return true
			}
			if filepath.IsAbs(p) || strings.HasPrefix(p, "~") {
				continue
			}
			if f.cwd.unknown {
				if isUnknownDirCredentialRelPath(p, in.home) {
					return true
				}
			} else if f.cwd.path != "" {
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
			continue
		}
		if in.isCredPath(v.text, scope) {
			return true
		}
	}
	return false
}

func (in *taintShellInspector) argReferencesCredentialVariant(v string, unknownDir bool, scope *shellVarScope) bool {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "@") || strings.HasPrefix(v, "<") {
		return in.isCredPathVariant(v[1:], unknownDir, scope)
	}
	if _, rhs, ok := strings.Cut(v, "=@"); ok {
		return in.isCredPathVariant(rhs, unknownDir, scope)
	}
	if _, rhs, ok := strings.Cut(v, "=<"); ok {
		return in.isCredPathVariant(rhs, unknownDir, scope)
	}
	// Plain data payloads without @/< are not resolved against cwd so literal bodies
	// such as JSON payloads do not false-positive when cwd is inside a dot-directory.
	return isCredentialPath(v, in.home)
}

func (in *taintShellInspector) isCredentialReadCommandInScope(prog string, words []shellWord, scope *shellVarScope) bool {
	switch prog {
	case "env", "printenv":
		return true
	case "security":
		for _, w := range words {
			if !strings.HasPrefix(w.text, "-") {
				return w.text == "find-generic-password" || w.text == "find-internet-password" || w.text == "dump-keychain"
			}
		}
	case "cat", "head", "tail", "less", "more", "base64", "xxd", "od", "grep", "awk", "sed", "jq", "cp", "tar", "zip", "gzip":
		return slices.ContainsFunc(words, func(w shellWord) bool {
			return !strings.HasPrefix(w.text, "-") && in.isCredPathWord(w, scope)
		})
	}
	return false
}
