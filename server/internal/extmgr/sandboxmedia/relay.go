// Package sandboxmedia relays the single file an owner approves on a confirmation
// card from the host filesystem into an extension's own data directory, which the
// Linux sandbox bind-mounts at the same path. The sandbox has its own tmpfs on
// /tmp and does not mount the host home, so a sandboxed extension cannot read a
// host path directly. Only the approved file is copied; no directory is mounted.
//
//persona:layer library
package sandboxmedia

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	// RelayDir is the hub-managed directory inside an extension's data dir. It is
	// not a secret location: it holds a copy the hub created for one approved send.
	RelayDir = ".persona-media-relay"
	// relayTTL bounds a copy whose call never reached do (card expired, manager
	// restarted); the hub sweeps older directories at startup.
	relayTTL = time.Hour

	imageMost = 10 << 20
	fileMost  = 30 << 20
)

var secretDirs = map[string]bool{
	".ssh": true, ".gnupg": true, ".aws": true, ".azure": true, ".kube": true,
	".docker": true, ".password-store": true, ".persona": true,
	".claude": true, ".codex": true,
}

// secretDirRuns match consecutive path components that hold credentials or
// keychains inside an otherwise ordinary config/library directory. Keep this
// policy generic; an extension with its own data directories applies its own
// rules to the frozen source path as well.
var secretDirRuns = [][]string{
	{".config", "gcloud"}, {".config", "gh"}, {".config", "op"},
	{".config", "shared-agent-config"},
	{".local", "share", "keyrings"},
	{"library", "keychains"}, {"library", "cookies"},
}

var systemRoots = []string{
	"/proc", "/sys", "/dev", "/run", "/etc", "/private/etc", "/var/run", "/private/var/run",
}

var secretNames = map[string]bool{
	".netrc": true, "_netrc": true, ".git-credentials": true, ".npmrc": true,
	".pypirc": true, ".pgpass": true, ".boto": true, ".s3cfg": true,
	".dockercfg": true, "credentials": true, "credentials.json": true,
	"hub.json": true, "secrets.env": true, "authorized_keys": true, "known_hosts": true,
	"shadow": true, "id_rsa": true, "id_dsa": true, "id_ecdsa": true,
	"id_ed25519": true,
}

var secretSuffixes = []string{
	".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".kdbx", ".keychain",
	".keychain-db", ".gpg", ".asc", ".ppk", ".ovpn",
}

var controlChar = lazyre.New(`[\x00-\x1f\x7f]`)

// ErrRefused is a host path that must never be relayed. Code is a stable
// machine key the extmgr layer maps to localized copy; it never carries user
// data.
type ErrRefused struct{ code string }

func (e *ErrRefused) Error() string { return "media relay refused: " + e.code }

// Code returns the stable refusal code.
func (e *ErrRefused) Code() string { return e.code }

// Relay is one prepared call's rewritten arguments and per-file commitments.
type Relay struct {
	dataDir string
	args    json.RawMessage
	dir     string
}

// Args returns the rewritten arguments sent to actions.describe and actions.do.
func (r *Relay) Args() json.RawMessage { return r.args }

// Dir returns the per-call directory holding the copies.
func (r *Relay) Dir() string { return r.dir }

// Stable refusal codes; the extmgr layer maps each to localized copy. The
// code is never derived from user input.
const (
	codeInvalidPath       = "invalid_path"
	codeSystem            = "system_dir"
	codeSecret            = "secret"
	codeNotFound          = "not_found"
	codeSymlink           = "symlink"
	codeUnreadable        = "unreadable"
	codeNotRegular        = "not_regular"
	codeEmpty             = "empty"
	codeTooLarge          = "too_large"
	codeBadImage          = "bad_image"
	codeRelayUnavailable  = "relay_unavailable"
	codeCommitmentMissing = "commitment_missing"
	codeFileChanged       = "file_changed"
	codeStagedMissing     = "staged_missing"
	codeStagedChanged     = "staged_changed"
)

// fileMeta is the hub-only commitment stored next to the rewritten args. The
// extension ignores the unknown field; payload hashes and durable approval cover it.
type fileMeta struct {
	Source  string `json:"source"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	Kind    string `json:"kind"`
	DataDir string `json:"data_dir"`
	Dir     string `json:"dir"`
}

const metaKey = "__persona_media_relay"

// StripCommitment removes a relay commitment the caller (model or extension)
// may have forged. Only the hub creates this field, so every entry point that
// later verifies or cleans up must start from stripped arguments.
func StripCommitment(args json.RawMessage) json.RawMessage {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil {
		return args
	}
	if _, ok := fields[metaKey]; !ok {
		return args
	}
	delete(fields, metaKey)
	out, err := json.Marshal(fields)
	if err != nil {
		return args
	}
	return out
}

func refused(code string) error { return &ErrRefused{code: code} }

// Prepare validates every declared path arg on the host, copies each approved file
// into a fresh directory under DataDir/RelayDir and rewrites those args. It returns
// nil when no declared arg is present, so non-media calls are untouched.
func Prepare(ctx context.Context, dataDir string, args json.RawMessage, declared map[string]bool) (*Relay, error) {
	_ = ctx
	if len(args) == 0 || len(declared) == 0 || dataDir == "" {
		return nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil {
		return nil, nil // the extension validates the shape; relay only handles strings
	}
	// Never trust a commitment supplied by the caller; Prepare issues a fresh one.
	delete(fields, metaKey)
	type plan struct {
		arg  string
		meta fileMeta
	}
	var plans []plan
	for arg := range declared {
		raw, ok := fields[arg]
		if !ok {
			continue
		}
		var path string
		if err := json.Unmarshal(raw, &path); err != nil || strings.TrimSpace(path) == "" {
			continue
		}
		kind := kindForArg(arg)
		meta, err := inspectHostFile(path, kind)
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan{arg: arg, meta: meta})
	}
	if len(plans) == 0 {
		return nil, nil
	}
	dataDir = filepath.Clean(dataDir)
	relayRoot := filepath.Join(dataDir, RelayDir)
	if err := os.MkdirAll(relayRoot, 0o700); err != nil {
		return nil, refused(codeRelayUnavailable)
	}
	sweepOld(relayRoot, time.Now())
	dir := filepath.Join(relayRoot, randomHex(12))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, refused(codeRelayUnavailable)
	}
	metas := map[string]fileMeta{}
	usedNames := map[string]bool{}
	for _, p := range plans {
		name := safeName(p.meta.Source)
		// image and file args may name different files with the same basename;
		// keep both distinct inside the per-call directory.
		if usedNames[name] {
			name = p.arg + "-" + name
		}
		usedNames[name] = true
		target := filepath.Join(dir, name)
		if err := copyFile(p.meta.Source, target, p.meta.Size); err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
		fields[p.arg], _ = json.Marshal(target)
		p.meta.DataDir = dataDir
		p.meta.Dir = dir
		metas[p.arg] = p.meta
	}
	metaRaw, _ := json.Marshal(metas)
	fields[metaKey] = metaRaw
	out, err := json.Marshal(fields)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return &Relay{dataDir: dataDir, args: out, dir: dir}, nil
}

// kindForArg maps the manifest's generic file arguments to the validation
// class. Only the conventional "image" argument gets image magic/size rules;
// every other declared argument is an ordinary file.
func kindForArg(arg string) string {
	if arg == "image" {
		return "image"
	}
	return "file"
}

// validCommitmentDir reports whether m names exactly one hub-created per-call
// directory directly under DataDir/.persona-media-relay. It prevents a forged
// commitment from pointing verification or cleanup at an arbitrary host path.
func validCommitmentDir(m fileMeta) bool {
	if m.DataDir == "" || m.Dir == "" {
		return false
	}
	root := filepath.Join(filepath.Clean(m.DataDir), RelayDir)
	dir := filepath.Clean(m.Dir)
	if filepath.Dir(dir) != root {
		return false
	}
	id := filepath.Base(dir)
	if len(id) != 24 { // randomHex(12)
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// stagedInside reports whether p is a direct file inside m.Dir.
func stagedInside(p string, m fileMeta) bool {
	clean := filepath.Clean(p)
	return filepath.Dir(clean) == filepath.Clean(m.Dir) && filepath.Base(clean) != "." && filepath.Base(clean) != ".."
}

// Verify re-checks the host files against the commitments frozen in the args and
// ensures the relay copies still match. It runs immediately before actions.do.
func Verify(args json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil {
		return err
	}
	raw, ok := fields[metaKey]
	if !ok {
		return nil
	}
	var metas map[string]fileMeta
	if err := json.Unmarshal(raw, &metas); err != nil {
		return refused(codeCommitmentMissing)
	}
	for arg, m := range metas {
		if !validCommitmentDir(m) {
			return refused(codeCommitmentMissing)
		}
		kind := m.Kind
		if kind != "image" {
			kind = "file"
		}
		got, err := inspectHostFile(m.Source, kind)
		if err != nil {
			return err
		}
		if got.SHA256 != m.SHA256 || got.Size != m.Size {
			return refused(codeFileChanged)
		}
		var staged string
		if rawPath, ok := fields[arg]; ok && json.Unmarshal(rawPath, &staged) == nil {
			if !stagedInside(staged, m) {
				return refused(codeCommitmentMissing)
			}
			if err := verifyCopy(staged, m); err != nil {
				return err
			}
		}
	}
	return nil
}

// Text maps a stable refusal code to localized, model-facing copy. Unknown
// codes fall back to a generic localized message.
func Text(lang i18n.Lang, code string) string {
	key := "connector-gate.media_" + code
	if text := i18n.T(lang, key); text != key {
		return text
	}
	return i18n.T(lang, "connector-gate.media_generic")
}

// VerifyLocalized runs Verify and renders a refusal with the caller's language.
func VerifyLocalized(lang i18n.Lang, args json.RawMessage) error {
	if err := Verify(args); err != nil {
		var refused *ErrRefused
		if errors.As(err, &refused) {
			return errors.New(Text(lang, refused.Code()))
		}
		return err
	}
	return nil
}

// Cleanup removes the single per-call relay directory recorded in the hub
// commitment. It is safe after a send, decline or expiry and never removes the
// shared relay root or a directory the commitment does not own.
func Cleanup(args json.RawMessage) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil {
		return
	}
	raw, ok := fields[metaKey]
	if !ok {
		return
	}
	var metas map[string]fileMeta
	if err := json.Unmarshal(raw, &metas); err != nil {
		return
	}
	for _, m := range metas {
		if validCommitmentDir(m) {
			_ = os.RemoveAll(filepath.Clean(m.Dir))
		}
	}
}

// Sweep removes relay directories older than the TTL; call at manager start.
func Sweep(dataDir string) { sweepOld(filepath.Join(dataDir, RelayDir), time.Now()) }

// inspectHostFile applies the extension's host-side rules to the real path and
// returns its size and digest. O_NOFOLLOW ensures a symlink is never followed.
func inspectHostFile(path, kind string) (fileMeta, error) {
	full, err := checkedPath(path)
	if err != nil {
		return fileMeta{}, err
	}
	if code := refuseSecret(full); code != "" {
		return fileMeta{}, refused(code)
	}
	// Resolve intermediate directory symlinks before the credential check: a
	// path like /tmp/alias/photo.png may traverse a link whose target is .ssh
	// even though the written path names no credential directory. Only the
	// parent is resolved; O_NOFOLLOW below rejects a linked final component.
	parent := filepath.Dir(full)
	realParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		if errorsIsNotExist(err) {
			return fileMeta{}, refused(codeNotFound)
		}
		return fileMeta{}, refused(codeUnreadable)
	}
	real := filepath.Join(realParent, filepath.Base(full))
	if code := refuseSecret(real); code != "" {
		return fileMeta{}, refused(code)
	}
	f, err := openHostFile(full)
	if err != nil {
		if errorsIsNotExist(err) {
			return fileMeta{}, refused(codeNotFound)
		}
		if errorsIsLink(err) {
			return fileMeta{}, refused(codeSymlink)
		}
		return fileMeta{}, refused(codeUnreadable)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return fileMeta{}, refused(codeUnreadable)
	}
	if !st.Mode().IsRegular() {
		return fileMeta{}, refused(codeNotRegular)
	}
	if st.Size() <= 0 {
		return fileMeta{}, refused(codeEmpty)
	}
	most := int64(fileMost)
	if kind == "image" {
		most = imageMost
	}
	if st.Size() > most {
		return fileMeta{}, refused(codeTooLarge)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fileMeta{}, refused(codeUnreadable)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if kind == "image" && !imageMagicAt(full) {
		return fileMeta{}, refused(codeBadImage)
	}
	return fileMeta{Source: full, SHA256: sum, Size: st.Size(), Kind: kind}, nil
}

func checkedPath(path string) (string, error) {
	if !strings.HasPrefix(path, "/") {
		return "", refused(codeInvalidPath)
	}
	if len(path) > 4096 || controlChar.MatchString(path) {
		return "", refused(codeInvalidPath)
	}
	full := filepath.Clean(path)
	name := filepath.Base(full)
	if name == "" || len(name) > 255 {
		return "", refused(codeInvalidPath)
	}
	return full, nil
}

// refuseSecret returns a stable code, or "" when the path is allowed.
func refuseSecret(full string) string {
	low := strings.ToLower(filepath.ToSlash(full))
	for _, root := range systemRoots {
		if low == root || strings.HasPrefix(low, root+"/") {
			return codeSystem
		}
	}
	parts := strings.Split(strings.Trim(low, "/"), "/")
	name := parts[len(parts)-1]
	dirs := parts[:len(parts)-1]
	for _, part := range dirs {
		if secretDirs[part] {
			return codeSecret
		}
	}
	for _, run := range secretDirRuns {
		for i := 0; i+len(run) <= len(dirs); i++ {
			if equalParts(dirs[i:i+len(run)], run) {
				return codeSecret
			}
		}
	}
	if secretNames[name] || strings.HasPrefix(name, ".env") || strings.HasSuffix(name, ".env") ||
		hasSecretSuffix(name) ||
		strings.HasPrefix(name, "id_rsa.") || strings.HasPrefix(name, "id_dsa.") ||
		strings.HasPrefix(name, "id_ecdsa.") || strings.HasPrefix(name, "id_ed25519.") {
		return codeSecret
	}
	return ""
}

func hasSecretSuffix(name string) bool {
	for _, s := range secretSuffixes {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

func safeName(path string) string {
	name := filepath.Base(filepath.Clean(path))
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return '-'
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	if len(name) > 200 {
		ext := filepath.Ext(name)
		if len(ext) < 200 {
			stem := truncateUTF8(strings.TrimSuffix(name, ext), 200-len(ext))
			name = stem + ext
		} else {
			name = truncateUTF8(name, 200)
		}
	}
	return name
}

// truncateUTF8 keeps at most n bytes without splitting a multibyte rune.
func truncateUTF8(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func equalParts(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func copyFile(src, dst string, size int64) error {
	inFile, err := openHostFile(src)
	if err != nil {
		return refused(codeUnreadable)
	}
	defer inFile.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return refused(codeRelayUnavailable)
	}
	defer out.Close()
	n, err := io.Copy(out, io.LimitReader(inFile, size+1))
	if err != nil || n != size {
		_ = os.Remove(dst)
		return refused(codeFileChanged)
	}
	if err := out.Chmod(0o600); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}

func verifyCopy(path string, m fileMeta) error {
	f, err := openStagedFile(path)
	if err != nil {
		// The copy may have been removed by a previous cleanup after an unknown
		// outcome; do not silently recreate it: the do call would then read a
		// path the card did not promise. Fail closed and ask for a new card.
		return refused(codeStagedMissing)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() != m.Size {
		return refused(codeStagedChanged)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return refused(codeStagedChanged)
	}
	if hex.EncodeToString(h.Sum(nil)) != m.SHA256 {
		return refused(codeStagedChanged)
	}
	return nil
}

func imageMagicAt(path string) bool {
	f, err := openHostFile(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 12)
	n, _ := io.ReadFull(f, buf)
	return isImageMagic(buf[:n])
}

func isImageMagic(b []byte) bool {
	return hasPrefix(b, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) ||
		hasPrefix(b, []byte{0xff, 0xd8, 0xff}) ||
		hasPrefix(b, []byte("GIF87a")) || hasPrefix(b, []byte("GIF89a")) ||
		hasPrefix(b, []byte("BM")) ||
		(len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP")
}

func hasPrefix(b, p []byte) bool { return len(b) >= len(p) && string(b[:len(p)]) == string(p) }

func sweepOld(root string, now time.Time) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > relayTTL {
			_ = os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(b)
}

func errorsIsNotExist(err error) bool { return os.IsNotExist(err) }

func errorsIsLink(err error) bool {
	return os.IsExist(err) || strings.Contains(err.Error(), "symbolic link") ||
		strings.Contains(err.Error(), "too many levels of symbolic links")
}
