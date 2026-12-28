package store

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// RedactPaths replaces host paths in text with "[redacted path]". Each path
// is expanded to its raw, cleaned, forward-slash and escaped-backslash forms
// and to every non-root ancestor, so an error naming a parent directory (for
// example MkdirAll failing on a file above the data directory) or a quoted
// Windows path never reveals the host layout. Root paths are left alone.
func RedactPaths(text string, paths ...string) string {
	forms := redactedPathForms(paths...)
	if len(forms) == 0 {
		return text
	}
	ordered := make([]string, 0, len(forms))
	for form := range forms {
		ordered = append(ordered, form)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if len(ordered[i]) != len(ordered[j]) {
			return len(ordered[i]) > len(ordered[j])
		}
		return ordered[i] < ordered[j]
	})
	pairs := make([]string, 0, 2*len(ordered))
	for _, form := range ordered {
		pairs = append(pairs, form, "[redacted path]")
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// RedactMessage returns err.Error() with host paths redacted, including
// paths carried by *fs.PathError and *os.LinkError. A nil error returns "".
func RedactMessage(err error, paths ...string) string {
	if err == nil {
		return ""
	}
	candidates := append([]string{}, paths...)
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		candidates = append(candidates, pathErr.Path)
	}
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		candidates = append(candidates, linkErr.Old, linkErr.New)
	}
	return RedactPaths(err.Error(), candidates...)
}

// RedactError redacts paths from err, including paths carried by
// *fs.PathError and *os.LinkError. A nil error stays nil.
func RedactError(err error, paths ...string) error {
	if err == nil {
		return nil
	}
	msg := RedactMessage(err, paths...)
	if msg == err.Error() {
		return err
	}
	return errors.New(msg)
}

func redactedPathForms(paths ...string) map[string]struct{} {
	forms := map[string]struct{}{}
	for _, p := range paths {
		for _, candidate := range redactedPathWithAncestors(p) {
			addRedactedPathForms(forms, candidate)
		}
	}
	return forms
}

// redactedPathWithAncestors is p and each non-root ancestor of it, walking
// with filepath.Dir and, off Windows, also over backslashes so a Windows
// style path in an error or test is redacted on every host.
func redactedPathWithAncestors(p string) []string {
	if p == "" || isRootRedactedPath(p) || !isRedactedAbsPath(p) {
		return nil
	}
	var out []string
	add := func(candidate string) {
		for _, value := range []string{candidate, filepath.Clean(candidate)} {
			if value != "" && !isRootRedactedPath(value) {
				out = append(out, value)
			}
		}
	}
	add(p)
	for cur := filepath.Clean(p); !isRootRedactedPath(cur); {
		next := filepath.Dir(cur)
		if next == cur || isRootRedactedPath(next) {
			break
		}
		add(next)
		cur = next
	}
	if filepath.Separator != '\\' && strings.Contains(p, `\`) {
		cur := p
		for {
			trimmed := strings.TrimRight(cur, `\/`)
			if trimmed == "" || isRootRedactedPath(trimmed) {
				break
			}
			idx := strings.LastIndexAny(trimmed, `\/`)
			if idx < 0 {
				break
			}
			parent := trimmed[:idx]
			if parent == "" || isRootRedactedPath(parent) {
				break
			}
			add(parent)
			cur = parent
		}
	}
	return out
}

// isRedactedAbsPath reports whether p looks like an absolute host path on
// Unix or Windows. Relative paths are skipped so a short configured name such
// as "data" cannot rewrite fixed error text.
func isRedactedAbsPath(p string) bool {
	if p == "" {
		return false
	}
	if p[0] == '/' || p[0] == '\\' {
		return true
	}
	if len(p) >= 2 && p[1] == ':' && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) {
		return true
	}
	return filepath.IsAbs(p)
}

func isRootRedactedPath(p string) bool {
	if p == "" || p == "." || p == "/" || p == `\` || p == string(filepath.Separator) {
		return true
	}
	if len(p) == 2 && p[1] == ':' && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) {
		return true
	}
	if len(p) == 3 && p[1] == ':' && (p[2] == '/' || p[2] == '\\') && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) {
		return true
	}
	vol := filepath.VolumeName(p)
	return vol != "" && (p == vol || p == vol+`\` || p == vol+"/")
}

func addRedactedPathForms(forms map[string]struct{}, p string) {
	clean := filepath.Clean(p)
	for _, form := range []string{
		p,
		clean,
		filepath.ToSlash(p),
		filepath.ToSlash(clean),
		strings.ReplaceAll(p, `\`, `/`),
		strings.ReplaceAll(clean, `\`, `/`),
		strings.ReplaceAll(p, `\`, `\\`),
		strings.ReplaceAll(clean, `\`, `\\`),
	} {
		if form == "" || len(form) < 2 || isRootRedactedPath(form) {
			continue
		}
		forms[form] = struct{}{}
	}
}
