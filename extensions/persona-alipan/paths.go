package main

import (
	"os"
	"path/filepath"
	"strings"
)

// joinPath is filepath.Join with a variadic signature kept tiny for call sites.
func joinPath(elem ...string) string { return filepath.Join(elem...) }

func dirOf(p string) string { return filepath.Dir(p) }

func osWriteFile(p string, b []byte, perm os.FileMode) error { return os.WriteFile(p, b, perm) }

func osReadFile(p string) ([]byte, error) { return os.ReadFile(p) }

// configDir returns the aliyunpan config directory inside the extension data
// directory. The CLI honors ALIYUNPAN_CONFIG_DIR for its config + tokens.
func (a *app) configDir() string {
	return a.dataPath("aliyunpan-config")
}

// sanitizeName turns an arbitrary remote path segment into a safe local file
// name component for QR/session files. It preserves CJK letters.
func sanitizeName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "default"
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_', r == '.', r >= 0x4e00 && r <= 0x9fff:
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() > 80 {
			break
		}
	}
	out := b.String()
	if out == "" {
		return "default"
	}
	return out
}
