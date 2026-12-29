// Package ossandbox restricts a spawned assistant process and its children to
// the engine's required runtime directories and the configured writable roots.
//
//persona:layer application
package ossandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode"
	"unicode/utf8"
)

const Command = "assistant-write-sandbox"

type supportedOverrideEntry struct {
	fn func() bool
}

var supportedOverride atomic.Pointer[supportedOverrideEntry]

// Supported reports whether the host OS supports process write sandboxing.
func Supported() bool {
	return supported(testing.Testing())
}

func supported(inTest bool) bool {
	if inTest {
		if entry := supportedOverride.Load(); entry != nil && entry.fn != nil {
			return entry.fn()
		}
	}
	return supportedOS()
}

// SetSupportedForTest replaces Supported for the duration of a test and returns
// a restore function that reinstates the previous value captured at set time.
// It has no effect outside go test binaries and is not safe for parallel tests.
func SetSupportedForTest(fn func() bool) func() {
	return setSupportedForTest(testing.Testing(), fn)
}

func setSupportedForTest(inTest bool, fn func() bool) func() {
	if !inTest {
		return func() {}
	}
	next := &supportedOverrideEntry{fn: fn}
	prev := supportedOverride.Swap(next)
	var once sync.Once
	return func() {
		once.Do(func() {
			supportedOverride.CompareAndSwap(next, prev)
		})
	}
}

func hasDotSegment(path string) bool {
	rest := path[len(filepath.VolumeName(path)):]
	for _, seg := range strings.FieldsFunc(rest, func(r rune) bool { return r == '/' || r == filepath.Separator }) {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func isVolumeRoot(cleaned string) bool {
	return cleaned == filepath.VolumeName(cleaned)+string(filepath.Separator)
}

func validateSandboxRoots(roots []string) ([]string, error) {
	if len(roots) == 0 {
		return nil, errors.New("assistant write sandbox requires writable directories")
	}
	normalized := make([]string, 0, len(roots))
	for _, root := range roots {
		if !filepath.IsAbs(root) || strings.ContainsAny(root, "\x00\r\n") || hasDotSegment(root) {
			return nil, errors.New("invalid assistant write sandbox root")
		}
		cleaned := filepath.Clean(root)
		if isVolumeRoot(cleaned) {
			return nil, errors.New("invalid assistant write sandbox root")
		}
		if real, err := filepath.EvalSymlinks(cleaned); err == nil {
			if isVolumeRoot(filepath.Clean(real)) || strings.ContainsAny(real, "\x00\r\n") {
				return nil, errors.New("invalid assistant write sandbox root")
			}
		}
		normalized = append(normalized, cleaned)
	}
	return normalized, nil
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func validateWriteDataFiles(files []string) ([]string, error) {
	if len(files) == 0 {
		return nil, nil
	}
	normalized := make([]string, 0, len(files))
	for _, file := range files {
		if !filepath.IsAbs(file) || !utf8.ValidString(file) || hasControlRune(file) || hasDotSegment(file) {
			return nil, errors.New("invalid assistant write sandbox data file")
		}
		if strings.HasSuffix(file, "/") || strings.HasSuffix(file, string(filepath.Separator)) {
			return nil, errors.New("invalid assistant write sandbox data file")
		}
		cleaned := filepath.Clean(file)
		if isVolumeRoot(cleaned) {
			return nil, errors.New("invalid assistant write sandbox data file")
		}
		info, err := os.Lstat(cleaned)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !singleFileLink(info) {
			return nil, errors.New("invalid assistant write sandbox data file")
		}
		real, err := filepath.EvalSymlinks(cleaned)
		if err != nil || real != cleaned || !utf8.ValidString(real) || hasControlRune(real) || isVolumeRoot(filepath.Clean(real)) {
			return nil, errors.New("invalid assistant write sandbox data file")
		}
		normalized = append(normalized, cleaned)
	}
	return normalized, nil
}

// Prefix returns the argv used before a native engine's executable.
func Prefix(bin string, roots []string) ([]string, error) {
	return prefixWithOptions(bin, roots, nil)
}

// PrefixWithDarwinWriteDataFiles returns the argv used before a native engine's executable,
// additionally granting macOS Seatbelt file-write-data (not creation, unlink, or metadata
// writes) to each validated existing regular file path in writeDataFiles. Each path must
// already be canonical (no symlink components). On Linux, writeDataFiles are validated but
// not added to the Landlock ruleset.
func PrefixWithDarwinWriteDataFiles(bin string, roots, writeDataFiles []string) ([]string, error) {
	return prefixWithOptions(bin, roots, writeDataFiles)
}

func prefixWithOptions(bin string, roots, writeDataFiles []string) ([]string, error) {
	normalized, err := validateSandboxRoots(roots)
	if err != nil {
		return nil, err
	}
	validatedFiles, err := validateWriteDataFiles(writeDataFiles)
	if err != nil {
		return nil, err
	}
	switch runtime.GOOS {
	case "darwin":
		return []string{"/usr/bin/sandbox-exec", "-p", seatbeltProfile(normalized, validatedFiles)}, nil
	case "linux":
		if !filepath.IsAbs(bin) {
			return nil, errors.New("assistant write sandbox requires an absolute node binary")
		}
		raw, err := json.Marshal(normalized)
		if err != nil {
			return nil, err
		}
		return []string{bin, Command, string(raw), "--"}, nil
	default:
		return nil, fmt.Errorf("assistant write sandbox is unavailable on %s", runtime.GOOS)
	}
}

func Run(args []string) error {
	if len(args) < 3 || args[1] != "--" || strings.TrimSpace(args[2]) == "" {
		return errors.New("assistant write sandbox requires roots and an executable")
	}
	var roots []string
	if err := json.Unmarshal([]byte(args[0]), &roots); err != nil || len(roots) == 0 {
		return errors.New("invalid assistant write sandbox directories")
	}
	normalized, err := validateSandboxRoots(roots)
	if err != nil {
		return err
	}
	return replaceWithRestrictedProcess(normalized, args[2:])
}

// seatbeltProfile is the macOS write-deny profile allowing writes only beneath roots
// and data-only writes to exact literal writeDataFiles.
func seatbeltProfile(roots, writeDataFiles []string) string {
	var profile strings.Builder
	// Allow data writes to standard terminal devices and kernel-scoped PTY slaves;
	// com.apple.sandbox.pty restricts slave writes to PTYs allocated by this process tree.
	profile.WriteString("(version 1)\n(allow default)\n(deny file-write*)\n" +
		"(allow file-write-data (literal \"/dev/null\" \"/dev/tty\" \"/dev/ptmx\"))\n" +
		"(allow file-write-data (require-all (regex #\"^/dev/ttys[0-9]+$\") (extension \"com.apple.sandbox.pty\")))\n")
	seen := make(map[string]struct{}, len(roots)*2)
	for _, root := range roots {
		for _, spelling := range spellings(root) {
			if _, ok := seen[spelling]; ok {
				continue
			}
			seen[spelling] = struct{}{}
			profile.WriteString("(allow file-write* (subpath " + seatbeltString(spelling) + "))\n")
		}
	}
	seenFiles := make(map[string]struct{}, len(writeDataFiles))
	for _, file := range writeDataFiles {
		if file == "" {
			continue
		}
		if _, ok := seenFiles[file]; ok {
			continue
		}
		seenFiles[file] = struct{}{}
		profile.WriteString("(allow file-write-data (literal " + seatbeltString(file) + "))\n")
	}
	return profile.String()
}

// spellings returns root and, when an ancestor of root is a symbolic link, the path those links
// resolve to. macOS reaches /tmp and /var through /private, and Seatbelt matches the resolved path,
// so a root named by way of such a link can leave the directory it names refusing writes. Both
// name the same directory, so allowing both grants nothing beyond root. When root itself is a
// link, ends in a dot segment, does not resolve, or resolves to the volume root or a control-byte
// path, only the given spelling is used, so a link in the last component never widens what root
// allows.
func spellings(root string) []string {
	trimmed := strings.TrimRight(root, string(filepath.Separator))
	if trimmed == "" {
		return []string{root}
	}
	if base := filepath.Base(trimmed); base == "." || base == ".." {
		return []string{root}
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil || real == root || real == filepath.VolumeName(real)+string(filepath.Separator) || strings.ContainsAny(real, "\x00\r\n") {
		return []string{root}
	}
	if info, err := os.Lstat(trimmed); err != nil || info.Mode()&os.ModeSymlink != 0 {
		return []string{root}
	}
	return []string{root, real}
}

// seatbeltString writes s as a Seatbelt string literal, escaping only backslash and double quote
// and leaving every other rune as is. strconv.Quote also rewrote some runes as \x.. or \u...., which
// the profile reader is not known to accept. Invalid UTF-8 becomes U+FFFD.
func seatbeltString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\', '"':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
	return b.String()
}
