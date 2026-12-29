package writeboundary

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

var (
	cachedDarwinUserCacheDir = sync.OnceValue(queryDarwinUserCacheDir)
	darwinUserCacheDir       = func() string { return cachedDarwinUserCacheDir() }
)

func queryDarwinUserCacheDir() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/getconf", "DARWIN_USER_CACHE_DIR").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(out), "\n"), "\r")
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func hasDotPathSegment(path string) bool {
	rest := path[len(filepath.VolumeName(path)):]
	for _, seg := range strings.FieldsFunc(rest, func(r rune) bool { return r == '/' || r == filepath.Separator }) {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// resolveDarwinMDSLockPath validates a macOS DARWIN_USER_CACHE_DIR and returns the canonical
// real path to its existing mds/mds.lock file. It resolves symlinks only in DARWIN_USER_CACHE_DIR
// ancestors (such as /var -> /private/var) and refuses missing targets, non-regular files,
// multi-link hardlinks, or symlinks at the cache directory leaf, mds, or mds.lock.
func resolveDarwinMDSLockPath(cacheDir string) (string, bool) {
	if cacheDir == "" || !filepath.IsAbs(cacheDir) || !utf8.ValidString(cacheDir) || hasControlRune(cacheDir) || hasDotPathSegment(cacheDir) {
		return "", false
	}
	cleaned := filepath.Clean(cacheDir)
	if cleaned == "" || filepath.Dir(cleaned) == cleaned {
		return "", false
	}
	cacheInfo, err := os.Lstat(cleaned)
	if err != nil || cacheInfo.Mode()&os.ModeSymlink != 0 || !cacheInfo.IsDir() {
		return "", false
	}
	realCacheDir, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", false
	}
	realCacheDir = filepath.Clean(realCacheDir)
	if !filepath.IsAbs(realCacheDir) || filepath.Dir(realCacheDir) == realCacheDir || !utf8.ValidString(realCacheDir) || hasControlRune(realCacheDir) {
		return "", false
	}
	mdsDir := filepath.Join(realCacheDir, "mds")
	mdsInfo, err := os.Lstat(mdsDir)
	if err != nil || mdsInfo.Mode()&os.ModeSymlink != 0 || !mdsInfo.IsDir() {
		return "", false
	}
	lockPath := filepath.Join(mdsDir, "mds.lock")
	lockInfo, err := os.Lstat(lockPath)
	if err != nil || lockInfo.Mode()&os.ModeSymlink != 0 || !lockInfo.Mode().IsRegular() || !singleFileLink(lockInfo) {
		return "", false
	}
	realLock, err := filepath.EvalSymlinks(lockPath)
	if err != nil || realLock != lockPath || !utf8.ValidString(realLock) || hasControlRune(realLock) {
		return "", false
	}
	return realLock, true
}

func darwinAgyMDSLockFile() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	lockFile, ok := resolveDarwinMDSLockPath(darwinUserCacheDir())
	if !ok {
		return ""
	}
	return lockFile
}

// AgyReadonlySandboxSupported reports whether the host OS can enforce an Antigravity write sandbox.
func AgyReadonlySandboxSupported() bool {
	if !ossandbox.Supported() {
		return false
	}
	probeDir, err := os.MkdirTemp("", "persona-agy-ro-probe-*")
	if err != nil {
		return false
	}
	defer func() { _ = os.RemoveAll(probeDir) }()
	cmd, err := ossandbox.Prefix("/bin/true", []string{probeDir})
	return err == nil && len(cmd) > 0
}

// AgyChannelExtraDirs extracts writable Antigravity profile directories from a channel env map.
func AgyChannelExtraDirs(env map[string]string) []string {
	if cfgDir := strings.TrimSpace(env["ANTIGRAVITY_CLI_CONFIG_DIR"]); cfgDir != "" {
		return []string{cfgDir}
	}
	return nil
}

// AgyReadonlySandboxPrefix builds an OS write-denial sandbox prefix for an Antigravity companion
// running an enforced read-only dispatch: only Persona's private agy state dirs and an out-of-workspace
// temp dir are writable. On macOS, it also grants data-only write access (file-write-data) to the
// current user's validated DARWIN_USER_CACHE_DIR/mds/mds.lock so Security.framework keychain reads work.
func AgyReadonlySandboxPrefix(bin, dir, home string, agyDirs, extra []string) ([]string, error) {
	if !ossandbox.Supported() {
		return nil, errors.New("Antigravity read-only sandbox is unavailable on this host")
	}
	tmp := ""
	switch {
	case dir != "":
		tmp = filepath.Join(dir, "agy-readonly-tmp")
	case home != "":
		tmp = filepath.Join(home, ".persona", "agy-readonly-tmp")
	default:
		var err error
		tmp, err = os.MkdirTemp("", "persona-agy-readonly-tmp-*")
		if err != nil {
			return nil, fmt.Errorf("prepare Antigravity read-only temp dir: %w", err)
		}
	}
	roots := append(append([]string{}, agyDirs...), tmp)
	for _, extraDir := range extra {
		if expanded := proto.ExpandHome(strings.TrimSpace(extraDir), home); expanded != "" && filepath.IsAbs(expanded) {
			roots = append(roots, filepath.Clean(expanded))
		}
	}
	canonical := CanonicalRoots(home, roots)
	if len(canonical) == 0 {
		return nil, errors.New("Antigravity read-only sandbox has no state directories")
	}
	for _, root := range canonical {
		if err := os.MkdirAll(root, 0o700); err != nil {
			return nil, fmt.Errorf("prepare Antigravity read-only sandbox: %w", err)
		}
	}
	canonicalTmp := tmp
	if realTmp, err := filepath.EvalSymlinks(tmp); err == nil && filepath.IsAbs(realTmp) {
		canonicalTmp = realTmp
	}
	var (
		prefix []string
		err    error
	)
	if lockFile := darwinAgyMDSLockFile(); lockFile != "" {
		prefix, err = ossandbox.PrefixWithDarwinWriteDataFiles(bin, canonical, []string{lockFile})
	} else {
		prefix, err = ossandbox.Prefix(bin, canonical)
	}
	if err != nil {
		return nil, err
	}
	return append([]string{"/usr/bin/env", "TMPDIR=" + canonicalTmp}, prefix...), nil
}
