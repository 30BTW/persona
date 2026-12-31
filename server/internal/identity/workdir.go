package identity

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
)

// WorkDirEnv optionally redirects large, rebuildable node-managed directories
// (scratch/, task-workspaces/, repos/) away from the state root (~/.persona/).
// When unset, the node falls back to <state>/work-dir.json, then the state root.
const WorkDirEnv = "PERSONA_WORK_DIR"

// WorkDirSettingFile is the node-local JSON file inside the state directory
// storing the user-selected work root (mode 0600, atomic write).
const WorkDirSettingFile = "work-dir.json"

// WorkDirMarkerFile marks a directory as an owned Persona work root so a
// non-empty directory can be safely re-selected without accepting arbitrary
// user folders.
const WorkDirMarkerFile = ".persona-work-root"

// ErrWorkDirInvalid is returned whenever PERSONA_WORK_DIR is set to an empty,
// relative, linked, sensitive, system, or state-overlapping path.
var ErrWorkDirInvalid = errors.New("PERSONA_WORK_DIR is invalid")

// ResolveWorkDir returns the effective node work root for home.
// When PERSONA_WORK_DIR is unset, it returns (DataDir(home), false, nil).
// When set, it validates strictly and fails closed on any unsafe value.
func ResolveWorkDir(home string) (dir string, configured bool, err error) {
	return WorkDirForState(home, DataDir(home))
}

// WorkDirForState behaves like ResolveWorkDir, using stateDir as the node's
// effective state root for overlap checks.
func WorkDirForState(home, stateDir string) (dir string, configured bool, err error) {
	raw, ok := LookupEnv(WorkDirEnv)
	if !ok {
		return stateDir, false, nil
	}
	clean, err := ValidateWorkDirPath(raw, home, stateDir)
	if err != nil {
		return "", true, err
	}
	return clean, true, nil
}

// ValidateWorkDirPath checks that raw is a safe, absolute, non-linked directory
// path distinct from home, stateDir, ~/.persona, ~/.jarvis, and OS system roots.
func ValidateWorkDirPath(raw, home, stateDir string) (string, error) {
	return ValidateWorkDirPathWithResolver(raw, home, stateDir, evalExistingPrefix)
}

// ValidateWorkDirPathWithResolver behaves like ValidateWorkDirPath, using resolve
// (when non-nil) to expand existing symlink or junction prefixes before overlap
// checks. Callers that can import internal/localpath pass localpath.EvalExistingPrefix
// so Windows NTFS directory junctions are also resolved on Go 1.23+.
func ValidateWorkDirPathWithResolver(raw, home, stateDir string, resolve func(string) string) (string, error) {
	if resolve == nil {
		resolve = evalExistingPrefix
	}
	clean, err := validateWorkDirPathForOS(runtime.GOOS, raw, home, stateDir, os.Getenv, resolve)
	if err != nil {
		return "", err
	}
	if err := checkNoLinkComponents(clean); err != nil {
		return "", err
	}
	return clean, nil
}

// IsUNCWorkDirPath reports whether raw uses a UNC network share prefix
// (\\server\share... or //server/share...).
func IsUNCWorkDirPath(raw string) bool {
	slashed := strings.ReplaceAll(strings.TrimSpace(raw), `\`, `/`)
	return strings.HasPrefix(slashed, "//") &&
		!strings.HasPrefix(slashed, "//?/") &&
		!strings.HasPrefix(slashed, "//./")
}

func validateWorkDirPathForOS(goos, raw, home, stateDir string, getenv func(string) string, resolve func(string) string) (string, error) {
	if strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("%w: contains NUL byte", ErrWorkDirInvalid)
	}
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("%w: must not be empty or whitespace", ErrWorkDirInvalid)
	}
	if raw != strings.TrimSpace(raw) {
		return "", fmt.Errorf("%w: must not have leading or trailing whitespace", ErrWorkDirInvalid)
	}
	if goos == "windows" {
		return validateWindowsWorkDir(raw, home, stateDir, getenv, resolve)
	}
	return validatePOSIXWorkDir(goos, raw, home, stateDir, resolve)
}

func validatePOSIXWorkDir(goos, raw, home, stateDir string, resolve func(string) string) (string, error) {
	if !strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("%w: must be an absolute path", ErrWorkDirInvalid)
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: must not contain '..' segments", ErrWorkDirInvalid)
		}
	}
	clean := posixClean(raw)
	if clean == "/" {
		return "", fmt.Errorf("%w: must not be filesystem root", ErrWorkDirInvalid)
	}
	foldCase := goos == "darwin"
	if err := checkWorkDirOverlaps(clean, home, stateDir, false, foldCase, resolve); err != nil {
		return "", err
	}
	systemRoots := []string{
		"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib64", "/boot", "/dev",
		"/proc", "/sys", "/root", "/System", "/Library", "/Applications",
		"/private/etc", "/private/var/db", "/private/var/log", "/private/var/lib",
		"/private/var/run", "/private/var/root", "/var/db", "/var/log", "/var/lib",
		"/var/run", "/var/root",
	}
	candidates := []string{clean}
	if resolve != nil {
		if real := resolve(clean); real != "" && real != clean {
			candidates = append(candidates, real)
		}
	}
	for _, cand := range candidates {
		normCand := posixClean(cand)
		if foldCase {
			normCand = FoldName(normCand)
		}
		for _, exact := range []string{"/var", "/private", "/private/var"} {
			ex := exact
			if foldCase {
				ex = FoldName(ex)
			}
			if normCand == ex {
				return "", fmt.Errorf("%w: must not be a system directory", ErrWorkDirInvalid)
			}
		}
		for _, sysRoot := range systemRoots {
			if pathWithin(cand, sysRoot, false, foldCase) {
				return "", fmt.Errorf("%w: must not point inside system directory %s", ErrWorkDirInvalid, sysRoot)
			}
		}
	}
	return clean, nil
}

func validateWindowsWorkDir(raw, home, stateDir string, getenv func(string) string, resolve func(string) string) (string, error) {
	slashed := strings.ReplaceAll(raw, `\`, `/`)
	for _, pref := range []string{"//?/", "//./", "/??/"} {
		if strings.HasPrefix(slashed, pref) {
			return "", fmt.Errorf("%w: extended or device path prefix is not allowed", ErrWorkDirInvalid)
		}
	}
	var rootPrefix string
	var rest string
	switch {
	case len(slashed) >= 3 && isASCIILetter(slashed[0]) && slashed[1] == ':' && slashed[2] == '/':
		rootPrefix = strings.ToUpper(slashed[:1]) + `:\`
		rest = slashed[3:]
	case strings.HasPrefix(slashed, "//"):
		trimmed := slashed[2:]
		host, after, ok := strings.Cut(trimmed, "/")
		share, sub, hasSub := strings.Cut(after, "/")
		if !ok || host == "" || share == "" || strings.HasPrefix(host, "?") || strings.HasPrefix(host, ".") || share == "." || share == ".." {
			return "", fmt.Errorf("%w: must be a valid drive-letter or UNC absolute path", ErrWorkDirInvalid)
		}
		if !hasSub || strings.Trim(sub, "/") == "" {
			return "", fmt.Errorf("%w: must not be a UNC share root", ErrWorkDirInvalid)
		}
		rootPrefix = `\\` + host + `\` + share
		rest = sub
	default:
		return "", fmt.Errorf("%w: must be an absolute drive-letter or UNC path", ErrWorkDirInvalid)
	}
	if strings.ContainsRune(rest, ':') {
		return "", fmt.Errorf("%w: alternate data stream ':' is not allowed", ErrWorkDirInvalid)
	}
	var cleanParts []string
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", fmt.Errorf("%w: must not contain '..' segments", ErrWorkDirInvalid)
		}
		if strings.TrimRight(seg, ". ") != seg {
			return "", fmt.Errorf("%w: path segment must not end with dot or space", ErrWorkDirInvalid)
		}
		if strings.ContainsRune(seg, '~') {
			return "", fmt.Errorf("%w: 8.3 short name segment is not allowed", ErrWorkDirInvalid)
		}
		if isWindowsReservedDeviceName(seg) {
			return "", fmt.Errorf("%w: reserved device name is not allowed", ErrWorkDirInvalid)
		}
		cleanParts = append(cleanParts, seg)
	}
	if len(cleanParts) == 0 {
		return "", fmt.Errorf("%w: must not be a drive or share root", ErrWorkDirInvalid)
	}
	var clean string
	if strings.HasSuffix(rootPrefix, `\`) {
		clean = rootPrefix + strings.Join(cleanParts, `\`)
	} else {
		clean = rootPrefix + `\` + strings.Join(cleanParts, `\`)
	}
	if err := checkWorkDirOverlaps(clean, home, stateDir, true, true, resolve); err != nil {
		return "", err
	}
	candidates := []string{clean}
	if resolve != nil {
		if real := resolve(clean); real != "" && real != clean {
			candidates = append(candidates, real)
		}
	}
	for _, envKey := range []string{"SystemRoot", "WINDIR", "ProgramFiles", "ProgramFiles(x86)", "ProgramData"} {
		if getenv == nil {
			break
		}
		val := strings.TrimSpace(getenv(envKey))
		if val == "" {
			continue
		}
		for _, cand := range candidates {
			if pathWithin(cand, val, true, true) {
				return "", fmt.Errorf("%w: must not point inside system directory %s", ErrWorkDirInvalid, envKey)
			}
		}
	}
	return clean, nil
}

func checkWorkDirOverlaps(clean, home, stateDir string, win, foldCase bool, resolve func(string) string) error {
	norm := func(p string) string {
		p = strings.TrimSpace(p)
		if p == "" {
			return ""
		}
		if win {
			p = strings.ReplaceAll(p, "/", `\`)
			for len(p) > 3 && strings.HasSuffix(p, `\`) {
				p = strings.TrimSuffix(p, `\`)
			}
			return FoldName(p)
		}
		p = posixClean(p)
		if foldCase {
			return FoldName(p)
		}
		return p
	}
	expand := func(p string) []string {
		p = strings.TrimSpace(p)
		if p == "" {
			return nil
		}
		out := []string{p}
		if resolve != nil {
			if real := resolve(p); real != "" && norm(real) != norm(p) {
				out = append(out, real)
			}
		}
		return out
	}

	cleanVariants := expand(clean)
	if home != "" {
		homeVariants := expand(home)
		for _, cv := range cleanVariants {
			nc := norm(cv)
			for _, hv := range homeVariants {
				if nc == norm(hv) {
					return fmt.Errorf("%w: must not be the user home directory", ErrWorkDirInvalid)
				}
			}
		}
	}
	var protectedStates []string
	if stateDir != "" {
		protectedStates = append(protectedStates, stateDir)
	}
	if home != "" {
		sep := "/"
		if win {
			sep = `\`
		}
		for _, hv := range expand(home) {
			h := strings.TrimRight(hv, `/\`)
			protectedStates = append(protectedStates, h+sep+".persona", h+sep+compat.StateDir)
		}
	}
	for _, state := range protectedStates {
		for _, sv := range expand(state) {
			for _, cv := range cleanVariants {
				if pathWithin(cv, sv, win, foldCase) {
					return fmt.Errorf("%w: must not be inside or equal to the Persona state directory", ErrWorkDirInvalid)
				}
				if pathWithin(sv, cv, win, foldCase) {
					return fmt.Errorf("%w: must not be an ancestor of the Persona state directory", ErrWorkDirInvalid)
				}
			}
		}
	}
	return nil
}

func pathWithin(target, root string, win, foldCase bool) bool {
	if win {
		t := FoldName(strings.TrimRight(strings.ReplaceAll(target, "/", `\`), `\`))
		r := FoldName(strings.TrimRight(strings.ReplaceAll(root, "/", `\`), `\`))
		if t == "" || r == "" {
			return false
		}
		return t == r || strings.HasPrefix(t, r+`\`)
	}
	t := posixClean(target)
	r := posixClean(root)
	if foldCase {
		t = FoldName(t)
		r = FoldName(r)
	}
	if r == "/" {
		return strings.HasPrefix(t, "/")
	}
	return t == r || strings.HasPrefix(t, r+"/")
}

// evalExistingPrefix resolves symlinks on the longest existing prefix of path
// and rejoins any non-existent tail. Local copy avoids an import cycle with
// internal/localpath; note that filepath.EvalSymlinks does not follow Windows
// NTFS directory junctions on Go 1.23+, so callers with access to localpath
// should pass localpath.EvalExistingPrefix via ValidateWorkDirPathWithResolver.
func evalExistingPrefix(path string) string {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		return ""
	}
	var tail []string
	cur := path
	for {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				real = filepath.Join(real, tail[i])
			}
			return real
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func posixClean(p string) string {
	var parts []string
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." {
			continue
		}
		parts = append(parts, seg)
	}
	return "/" + strings.Join(parts, "/")
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isWindowsReservedDeviceName(seg string) bool {
	base, _, _ := strings.Cut(seg, ".")
	switch strings.ToUpper(strings.TrimSpace(base)) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}

// checkNoLinkComponents rejects symbolic links and (on Windows) NTFS directory
// junctions along every existing component of clean.
func checkNoLinkComponents(clean string) error {
	vol := filepath.VolumeName(clean)
	next := vol + string(filepath.Separator)
	for _, part := range strings.Split(strings.TrimPrefix(clean, next), string(filepath.Separator)) {
		if part == "" {
			continue
		}
		next = filepath.Join(next, part)
		st, err := os.Lstat(next)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: cannot inspect %s: %v", ErrWorkDirInvalid, next, err)
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symbolic link is not allowed at %s", ErrWorkDirInvalid, next)
		}
		if runtime.GOOS == "windows" && st.Mode()&fs.ModeIrregular != 0 {
			if _, rerr := os.Readlink(next); rerr == nil {
				return fmt.Errorf("%w: directory junction or reparse point is not allowed at %s", ErrWorkDirInvalid, next)
			} else if !errors.Is(rerr, fs.ErrNotExist) || !st.IsDir() {
				return fmt.Errorf("%w: unsafe reparse point at %s: %v", ErrWorkDirInvalid, next, rerr)
			}
		}
	}
	return nil
}
