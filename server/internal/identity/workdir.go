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
// When unset, every path resolves identically to the state root.
const WorkDirEnv = "PERSONA_WORK_DIR"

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
	clean, err := validateWorkDirPathForOS(runtime.GOOS, raw, home, stateDir, os.Getenv)
	if err != nil {
		return "", err
	}
	if err := checkNoLinkComponents(clean); err != nil {
		return "", err
	}
	return clean, nil
}

func validateWorkDirPathForOS(goos, raw, home, stateDir string, getenv func(string) string) (string, error) {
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
		return validateWindowsWorkDir(raw, home, stateDir, getenv)
	}
	return validatePOSIXWorkDir(raw, home, stateDir)
}

func validatePOSIXWorkDir(raw, home, stateDir string) (string, error) {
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
	if err := checkWorkDirOverlaps(clean, home, stateDir, false); err != nil {
		return "", err
	}
	systemRoots := []string{
		"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib64", "/boot", "/dev",
		"/proc", "/sys", "/root", "/System", "/Library", "/Applications",
		"/private/etc", "/private/var/db", "/private/var/log", "/private/var/lib",
		"/private/var/run", "/private/var/root", "/var/db", "/var/log", "/var/lib",
		"/var/run", "/var/root",
	}
	if clean == "/var" || clean == "/private" || clean == "/private/var" {
		return "", fmt.Errorf("%w: must not be a system directory", ErrWorkDirInvalid)
	}
	for _, sysRoot := range systemRoots {
		if pathWithin(clean, sysRoot, false) {
			return "", fmt.Errorf("%w: must not point inside system directory %s", ErrWorkDirInvalid, sysRoot)
		}
	}
	return clean, nil
}

func validateWindowsWorkDir(raw, home, stateDir string, getenv func(string) string) (string, error) {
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
	if err := checkWorkDirOverlaps(clean, home, stateDir, true); err != nil {
		return "", err
	}
	for _, envKey := range []string{"SystemRoot", "WINDIR", "ProgramFiles", "ProgramFiles(x86)", "ProgramData"} {
		if getenv == nil {
			break
		}
		val := strings.TrimSpace(getenv(envKey))
		if val == "" {
			continue
		}
		if pathWithin(clean, val, true) {
			return "", fmt.Errorf("%w: must not point inside system directory %s", ErrWorkDirInvalid, envKey)
		}
	}
	return clean, nil
}

func checkWorkDirOverlaps(clean, home, stateDir string, win bool) error {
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
			return strings.ToLower(p)
		}
		return posixClean(p)
	}
	normClean := norm(clean)
	if home != "" {
		normHome := norm(home)
		if normClean == normHome {
			return fmt.Errorf("%w: must not be the user home directory", ErrWorkDirInvalid)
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
		h := strings.TrimRight(home, `/\`)
		protectedStates = append(protectedStates, h+sep+".persona", h+sep+compat.StateDir)
	}
	for _, state := range protectedStates {
		if state == "" {
			continue
		}
		if pathWithin(clean, state, win) {
			return fmt.Errorf("%w: must not be inside or equal to the Persona state directory", ErrWorkDirInvalid)
		}
		if pathWithin(state, clean, win) {
			return fmt.Errorf("%w: must not be an ancestor of the Persona state directory", ErrWorkDirInvalid)
		}
	}
	return nil
}

func pathWithin(target, root string, win bool) bool {
	if win {
		t := strings.ToLower(strings.TrimRight(strings.ReplaceAll(target, "/", `\`), `\`))
		r := strings.ToLower(strings.TrimRight(strings.ReplaceAll(root, "/", `\`), `\`))
		if t == "" || r == "" {
			return false
		}
		return t == r || strings.HasPrefix(t, r+`\`)
	}
	t := posixClean(target)
	r := posixClean(root)
	if r == "/" {
		return strings.HasPrefix(t, "/")
	}
	return t == r || strings.HasPrefix(t, r+"/")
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
