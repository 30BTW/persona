package localimage

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
)

// ArbitraryReadResult is one owner-gated local image read outside a fixed artifact root.
//
// The allowance is off by default and, when enabled by the owner setting, lets the hub admit an
// explicit absolute image path from the manager host. It keeps the same content/size guarantees as
// Read and adds the credential-location and symlink denials the channel image send rules use.
//
//persona:layer library

// SensitivePath reports whether cleanAbs names a credential location that arbitrary-path image
// admission must never read. allowedPrefixes are the pre-existing permitted roots (for example the
// manager scratch directory): a path strictly inside one stays allowed even when it sits under a
// state directory. The check is lexical first; callers additionally resolve existing symlinks and
// check the real path so a link into a credential directory is denied too.
func SensitivePath(cleanAbs, home string, allowedPrefixes ...string) bool {
	p := filepath.Clean(cleanAbs)
	if p == "" || p == "." {
		return true
	}
	folded := foldPath(p)
	inAllowedPrefix := false
	for _, root := range allowedPrefixes {
		if root == "" {
			continue
		}
		cleanRoot := filepath.Clean(root)
		if withinFolded(folded, foldPath(cleanRoot)) {
			inAllowedPrefix = true
			break
		}
		if realRoot, err := localpath.EvalPathLinks(cleanRoot); err == nil && realRoot != "" {
			if withinFolded(folded, foldPath(filepath.Clean(realRoot))) {
				inAllowedPrefix = true
				break
			}
		}
	}
	parts := splitFolded(folded)
	if len(parts) == 0 {
		return true
	}
	base := parts[len(parts)-1]
	// Credential directories by name at any depth. The home may be a symlink alias
	// (/home/<u> -> /data00/home/<u>), so a home-relative prefix alone is not reliable.
	for i, part := range parts {
		if sensitiveDirNames[part] {
			return true
		}
		if part == ".config" && i+1 < len(parts) && (parts[i+1] == "gcloud" || parts[i+1] == "gh") {
			return true
		}
		if part == "keychains" {
			return true
		}
	}
	// Credential directories and files under the home, matched against both home and its
	// resolved physical path so symlinked home aliases cannot bypass home-relative checks.
	if home != "" {
		homes := []string{filepath.Clean(home)}
		if realHome, err := localpath.EvalPathLinks(home); err == nil && realHome != "" {
			realClean := filepath.Clean(realHome)
			if realClean != homes[0] {
				homes = append(homes, realClean)
			}
		}
		for _, h := range homes {
			rel, ok := homeRelativeFolded(folded, foldPath(h))
			if !ok {
				continue
			}
			relParts := splitFolded(rel)
			for _, dir := range sensitiveHomeDirs {
				d := strings.Split(dir, "/")
				if hasPrefixParts(relParts, d) {
					return true
				}
			}
			for _, f := range sensitiveHomeFiles {
				if rel == f {
					return true
				}
			}
		}
	}
	// The hub/manager state directory itself holds credentials; every entry under it is denied
	// unless an allowed prefix exempted the state-dir check (for example assistant scratch or
	// artifact roots). Explicit credential directories and basenames are still checked.
	if !inAllowedPrefix {
		for _, part := range parts {
			if compat.IsStateDir(part) {
				return true
			}
		}
	}
	if sensitiveBasename(base) {
		return true
	}
	return false
}

// sensitiveHomeDirs are credential folders under the home, refused whole.
var sensitiveHomeDirs = []string{
	".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".password-store",
	".config/gcloud", ".config/gh", "library/keychains", ".local/share/keyrings",
}

// sensitiveHomeFiles are credential files directly under the home.
var sensitiveHomeFiles = []string{
	".netrc", ".git-credentials", ".npmrc", ".pypirc", ".pgpass",
	".claude/.credentials.json", ".codex/auth.json", ".claude.json",
}

// sensitiveDirNames are credential folder base names refused at any depth (their content is
// credentials by convention).
var sensitiveDirNames = map[string]bool{
	".ssh": true, ".gnupg": true, ".aws": true, ".azure": true, ".kube": true,
	".password-store": true, ".docker": true,
}

// arbitraryKeyNames are private-key file names refused wherever they live.
var arbitraryKeyNames = map[string]bool{
	"id_rsa": true, "id_dsa": true, "id_ecdsa": true, "id_ed25519": true,
	"id_ecdsa_sk": true, "id_ed25519_sk": true,
}

// sensitiveCredentialExts are private key/certificate suffixes.
var sensitiveCredentialExts = []string{
	".key", ".pem", ".crt", ".cer", ".cert", ".p12", ".pfx", ".p8", ".asc", ".gpg", ".kdbx",
}

func sensitiveBasename(base string) bool {
	b := strings.ToLower(base)
	if arbitraryKeyNames[b] {
		return true
	}
	if b == ".env" || strings.HasPrefix(b, ".env.") {
		return true
	}
	for _, ext := range sensitiveCredentialExts {
		if strings.HasSuffix(b, ext) {
			return true
		}
		// Backups beside a credential (key.pem.bak, cert.crt~).
		if strings.Contains(b, ext+".") || strings.HasSuffix(b, ext+"~") {
			return true
		}
	}
	return false
}

var (
	errNotRegularArbitrary = errors.New("image path is not a regular file")
	errSymlinkArbitrary    = errors.New("symbolic links are not allowed for arbitrary image paths")
)

type arbitraryPathChangedError struct {
	err error
}

func (e *arbitraryPathChangedError) Error() string {
	if e.err != nil {
		return "image path changed while opening: " + e.err.Error()
	}
	return "image path changed while opening"
}

func (e *arbitraryPathChangedError) Unwrap() error { return e.err }

func isArbitraryPathChangedError(err error) bool {
	var target *arbitraryPathChangedError
	return errors.As(err, &target)
}

// ReadArbitrary reads one image at an explicit absolute path after the owner-gated allowance. It
// refuses relative paths, ".." segments, symlinks (the final entry), directories, empty/oversize
// files, credential locations and non-image bytes. It returns the same stable codes as Read plus
// sensitive_path for a policy denial.
func ReadArbitrary(abs string, home string, allowedPrefixes []string) (string, []byte, string, error) {
	if !filepath.IsAbs(abs) {
		return "", nil, CodeInvalidPath, errors.New("image path must be absolute")
	}
	clean := filepath.Clean(abs)
	if clean != abs {
		return "", nil, CodeInvalidPath, errors.New("image path must be canonical")
	}
	for _, seg := range strings.Split(filepath.ToSlash(clean), "/") {
		if seg == ".." {
			return "", nil, CodeInvalidPath, errors.New("image path must not contain '..'")
		}
	}
	if SensitivePath(clean, home, allowedPrefixes...) {
		return "", nil, CodeSensitivePath, errors.New("image path is in a credential or configuration location")
	}
	// Resolve existing links and check the real target against the same policy. A missing file has
	// no real path; the parent resolution / open below reports not_found.
	if real, err := localpath.EvalPathLinks(clean); err == nil && real != clean {
		if SensitivePath(real, home, allowedPrefixes...) {
			return "", nil, CodeSensitivePath, errors.New("image path resolves to a credential location")
		}
	}
	parentDir := filepath.Dir(clean)
	base := filepath.Base(clean)
	if parentDir == clean || base == "" || base == "." || base == string(filepath.Separator) {
		return "", nil, CodeInvalidPath, errNotRegularArbitrary
	}
	// Resolve only the parent directory so legitimate ancestor aliases (such as symlinked home or
	// /var -> /private/var) are canonicalized once, then open every component of target without
	// following symlinks so no concurrent ancestor or leaf symlink swap can redirect the open.
	parentReal, err := localpath.EvalPathLinks(parentDir)
	if err != nil {
		return "", nil, localReadCode(err), err
	}
	target := filepath.Join(filepath.Clean(parentReal), base)
	if SensitivePath(target, home, allowedPrefixes...) {
		return "", nil, CodeSensitivePath, errors.New("image path resolves to a credential location")
	}
	f, err := openArbitraryResolved(target)
	if err != nil {
		if isSymlinkOpenError(err) {
			return "", nil, CodeInvalidPath, errSymlinkArbitrary
		}
		if isArbitraryPathChangedError(err) {
			return "", nil, CodeInvalidPath, errors.New("image path changed while opening")
		}
		if errors.Is(err, errNotRegularArbitrary) {
			return "", nil, CodeInvalidPath, errNotRegularArbitrary
		}
		return "", nil, localReadCode(err), err
	}
	defer f.Close()
	if _, code, err := validateOpenedArbitraryFile(f, target, home, allowedPrefixes); err != nil {
		return "", nil, code, err
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	if err != nil {
		return "", nil, localReadCode(err), err
	}
	if len(data) == 0 {
		return "", nil, CodeInvalidFormat, errors.New("image file is empty")
	}
	if len(data) > MaxBytes {
		return "", nil, CodeTooLarge, fmt.Errorf("image exceeds %d MiB limit", MaxBytes>>20)
	}
	if _, _, ok := botcard.DetectImageMIME(data); !ok {
		return "", nil, CodeInvalidFormat, errors.New("file bytes are not a supported PNG, JPEG, WebP, GIF or BMP image")
	}
	return filepath.Base(clean), data, "", nil
}

// validateOpenedArbitraryFile binds all post-open policy and metadata checks directly to the
// opened file descriptor rather than re-resolving an independent pathname.
func validateOpenedArbitraryFile(f *os.File, expectedTarget, home string, allowedPrefixes []string) (os.FileInfo, string, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, localReadCode(err), err
	}
	fdPath, hasFDPath, requireExact, err := openedFilePath(f)
	if err != nil {
		return nil, CodeInvalidPath, errors.New("image path changed while opening")
	}
	if hasFDPath {
		if SensitivePath(fdPath, home, allowedPrefixes...) {
			return nil, CodeSensitivePath, errors.New("image path resolves to a credential location")
		}
		if requireExact && foldPath(fdPath) != foldPath(filepath.Clean(expectedTarget)) {
			return nil, CodeInvalidPath, errors.New("image path changed while opening")
		}
	}
	if !fi.Mode().IsRegular() {
		return nil, CodeInvalidPath, errNotRegularArbitrary
	}
	if fi.Size() <= 0 {
		return nil, CodeInvalidFormat, errors.New("image file is empty")
	}
	if fi.Size() > MaxBytes {
		return nil, CodeTooLarge, fmt.Errorf("image exceeds %d MiB limit", MaxBytes>>20)
	}
	return fi, "", nil
}

// ReadArbitraryHub is the manager-host entry point for the owner-gated arbitrary-path allowance:
// it resolves the home directory and exempt legacy scratch/artifact roots, then reads the image.
// The returned name is sanitized to a bare file name.
func ReadArbitraryHub(cleanPath, scratchRoot, artifactRoot string) (string, []byte, string, error) {
	home, _ := os.UserHomeDir()
	allowed := make([]string, 0, 4)
	for _, root := range []string{strings.TrimSpace(scratchRoot), strings.TrimSpace(artifactRoot)} {
		if root == "" {
			continue
		}
		allowed = append(allowed, root)
		if real, err := localpath.EvalPathLinks(root); err == nil && real != "" && real != root {
			allowed = append(allowed, real)
		}
	}
	name, data, code, err := ReadArbitrary(cleanPath, home, allowed)
	if err != nil {
		return "", nil, code, err
	}
	return SanitizeName(name), data, "", nil
}

// ReadContainedNamed reads an image strictly inside root and returns a sanitized bare file name.
func ReadContainedNamed(root, relOrAbs string) (string, []byte, string, error) {
	rel, data, code, err := Read(root, relOrAbs)
	if err != nil {
		return "", nil, code, err
	}
	if name := SanitizeName(filepath.Base(rel)); name != "" {
		return name, data, "", nil
	}
	return "evidence.png", data, "", nil
}

// SanitizeName drops control characters and path separators from a file name.
func SanitizeName(raw string) string {
	base := filepath.Base(filepath.FromSlash(raw))
	var b strings.Builder
	for _, r := range base {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	name := strings.TrimSpace(b.String())
	if name == "" || name == "." || name == ".." {
		return ""
	}
	return name
}

// Stable codes shared with the assistant admission classifier.
const (
	CodeInvalidPath     = "invalid_path"
	CodeInvalidFormat   = "invalid_format"
	CodeTooLarge        = "too_large"
	CodeNotFound        = "not_found"
	CodeLocalUnreadable = "local_unreadable"
	CodeSensitivePath   = "sensitive_path"
)

// foldPath compares paths as the default file systems of macOS and Windows do (identity.FoldName).
func foldPath(p string) string { return identity.FoldName(filepath.ToSlash(p)) }

func splitFolded(p string) []string {
	return strings.FieldsFunc(p, func(r rune) bool { return r == '/' })
}

func withinFolded(p, root string) bool {
	if root == "" || root == "." || root == "/" {
		return false
	}
	return p == root || strings.HasPrefix(p, root+"/")
}

func homeRelativeFolded(p, home string) (string, bool) {
	if home == "" {
		return "", false
	}
	if rel, ok := strings.CutPrefix(p, home+"/"); ok {
		return rel, true
	}
	return "", false
}

func hasPrefixParts(parts, prefix []string) bool {
	if len(parts) < len(prefix) {
		return false
	}
	for i := range prefix {
		if parts[i] != prefix[i] {
			return false
		}
	}
	return true
}
