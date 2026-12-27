package wa

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxToolArgBytes    = 256 << 10
	maxConfigJSONBytes = 1 << 20
	maxAgentStateBytes = 16 << 20
	maxJSONNestDepth   = 64
)

var errStrictJSON = errors.New("invalid JSON")

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// foldRune returns the smallest rune in r's Unicode simple case-folding orbit
// so keys equivalent under encoding/json (unicode.SimpleFold / strings.EqualFold)
// map to the exact same canonical key.
func foldRune(r rune) rune {
	m := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		m = min(m, f)
	}
	return m
}

func foldJSONKey(key string) string {
	return strings.Map(foldRune, key)
}

func makeKnownFoldedFields(names ...string) map[string]string {
	out := make(map[string]string, len(names))
	for _, name := range names {
		out[foldJSONKey(name)] = name
	}
	return out
}

// checkStrictJSONObject verifies that raw contains exactly one JSON object within
// maxBytes and maxJSONNestDepth, with valid UTF-8, no trailing tokens, and no
// duplicate object keys at any nesting level under Unicode simple case folding.
// When requireLowerTopLevel is true, every top-level key must equal its lowercase
// folded form so uppercase or non-ASCII Unicode-folded variants cannot shadow
// canonical lowercase fields. When knownLower is non-nil (for additive schemas),
// any top-level key whose folded form matches a known field must use the exact
// canonical lowercase spelling.
func checkStrictJSONObject(raw []byte, maxBytes int, requireLowerTopLevel bool, knownLower map[string]string) error {
	if len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) || !utf8.Valid(raw) {
		return errStrictJSON
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var frames []jsonFrame
	started := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			if !started || len(frames) != 0 {
				return errStrictJSON
			}
			return nil
		}
		if err != nil {
			return errStrictJSON
		}
		if !started {
			if delim, ok := tok.(json.Delim); !ok || delim != '{' {
				return errStrictJSON
			}
		} else if len(frames) == 0 {
			return errStrictJSON
		}
		started = true

		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{':
				if len(frames) >= maxJSONNestDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{isObj: true, expectKey: true, seen: make(map[string]struct{})})
			case '[':
				if len(frames) >= maxJSONNestDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{isObj: false})
			case '}':
				if len(frames) == 0 || !frames[len(frames)-1].isObj || !frames[len(frames)-1].expectKey {
					return errStrictJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].isObj {
					frames[len(frames)-1].expectKey = true
				}
			case ']':
				if len(frames) == 0 || frames[len(frames)-1].isObj {
					return errStrictJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].isObj {
					frames[len(frames)-1].expectKey = true
				}
			}
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObj && frames[len(frames)-1].expectKey {
			key, ok := tok.(string)
			if !ok {
				return errStrictJSON
			}
			folded := foldJSONKey(key)
			if len(frames) == 1 {
				if requireLowerTopLevel && key != strings.ToLower(folded) {
					return fmt.Errorf("%w: non-canonical field %q", errStrictJSON, key)
				}
				if knownLower != nil {
					if canon, known := knownLower[folded]; known && key != canon {
						return fmt.Errorf("%w: non-canonical field %q", errStrictJSON, key)
					}
				}
			}
			seen := frames[len(frames)-1].seen
			if _, dup := seen[folded]; dup {
				return fmt.Errorf("%w: duplicate field %q", errStrictJSON, key)
			}
			seen[folded] = struct{}{}
			frames[len(frames)-1].expectKey = false
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObj {
			frames[len(frames)-1].expectKey = true
		}
	}
}

func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061c, r == 0x200e, r == 0x200f:
		return true
	case r >= 0x202a && r <= 0x202e:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

func isLineBreakControl(r rune) bool {
	return r == 0x0085 || r == 0x2028 || r == 0x2029
}

func hasUnsafeSingleLineControl(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if unicode.IsControl(r) || isBiDiControl(r) || isLineBreakControl(r) {
			return true
		}
	}
	return false
}

func hasUnsafeMultilineControl(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if r == 0 || (unicode.IsControl(r) && r != '\n' && r != '\t') || isBiDiControl(r) || isLineBreakControl(r) {
			return true
		}
	}
	return false
}

func sanitizeSingleLine(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case isBiDiControl(r):
			continue
		case r == '\r' || r == '\n' || r == '\t' || isLineBreakControl(r):
			b.WriteByte(' ')
		case unicode.IsControl(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func isNilInterface(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return rv.IsNil()
	default:
		return false
	}
}

// ensurePrivateDir verifies dir is not a symlink, creates it with 0700 if absent,
// and confirms the resulting path is a non-symlink directory.
func ensurePrivateDir(dir string) error {
	dir = filepath.Clean(strings.TrimSpace(dir))
	if dir == "" || dir == "." {
		return errors.New("directory path is empty")
	}
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlinked directory %q", dir)
		}
		if !info.IsDir() {
			return fmt.Errorf("path %q is not a directory", dir)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("path %q is not a safe directory", dir)
	}
	return nil
}

// rejectSymlinkOrSpecialFile fails if path exists and is a symlink or non-regular file.
func rejectSymlinkOrSpecialFile(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlinked file %q", filepath.Base(path))
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular file %q", filepath.Base(path))
	}
	return nil
}

// readPrivateRegularFileBounded reads a regular non-symlink file inside a non-symlink
// directory with an upper byte limit. Returns (nil, os.ErrNotExist) when absent.
func readPrivateRegularFileBounded(path string, maxBytes int64) ([]byte, error) {
	dir := filepath.Dir(path)
	if info, err := os.Lstat(dir); err != nil {
		return nil, err
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("refusing unsafe directory %q", dir)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing unsafe file %q", filepath.Base(path))
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("file %q exceeds %d bytes", filepath.Base(path), maxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if finfo, err := f.Stat(); err != nil {
		return nil, err
	} else if !finfo.Mode().IsRegular() || !os.SameFile(info, finfo) {
		return nil, fmt.Errorf("file %q changed during open", filepath.Base(path))
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file %q exceeds %d bytes", filepath.Base(path), maxBytes)
	}
	return data, nil
}

// atomicWritePrivateFile atomically writes data to path inside a verified non-symlink
// 0700 directory using an exclusive 0600 temp file, never following symlinks and
// removing the temp file on any error.
func atomicWritePrivateFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	if err := rejectSymlinkOrSpecialFile(path); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := rejectSymlinkOrSpecialFile(path); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
