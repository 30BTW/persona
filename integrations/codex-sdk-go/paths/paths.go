// Package paths locates Codex-family home directories and the files they
// contain: rollout JSONL sessions under sessions/YYYY/MM/DD, archived rollouts,
// history.jsonl and session_index.jsonl.
//
// The package never hard-codes a single brand directory: a Home is configured
// explicitly or resolved from an env override and a brand directory name
// (".codex", ".trae/cli", ...). All functions are pure path handling and work
// on every platform; callers that parse on-disk JSON use the rollout/history
// packages.
package paths

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Brand is one Codex-family CLI layout. Dir is the directory relative to the
// user's home that holds the CLI state; Env is the home override variable
// name ("" when the brand has none).
type Brand struct {
	Name string
	Dir  string
	Env  string
}

// Known brands shipped by Codex-family CLIs Persona interoperates with. They
// are data, not a hard-coded private path: callers may construct their own
// Brand for a fork.
var (
	// Codex is the OpenAI Codex CLI layout (~/.codex).
	Codex = Brand{Name: "codex", Dir: ".codex", Env: "CODEX_HOME"}
	// Trae is the TRAE CLI layout (~/.trae/cli, TRAE_HOME).
	Trae = Brand{Name: "trae", Dir: filepath.Join(".trae", "cli"), Env: "TRAE_HOME"}
)

// DefaultBrands is the discovery order for a home that is not configured.
func DefaultBrands() []Brand { return []Brand{Codex, Trae} }

// Home resolves a brand's state directory: the env override when set (a
// relative value is resolved against the user's home, matching the CLIs), then
// <userHome>/<brand.Dir>. It returns "" when the user home cannot be found.
func (b Brand) Home() string {
	if b.Env != "" {
		if root := strings.TrimSpace(os.Getenv(b.Env)); root != "" {
			return NormalizeRoot(root)
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, filepath.FromSlash(b.Dir))
}

// NormalizeRoot expands a leading "~" and resolves a relative root against the
// user's home. Absolute roots are cleaned only. Empty or whitespace-only input
// returns "". It returns root cleaned when the user home is unavailable.
func NormalizeRoot(root string) string {
	root = strings.TrimSpace(root)
	if root == "" {
		return ""
	}
	home, _ := os.UserHomeDir()
	switch {
	case root == "~":
		if home != "" {
			return home
		}
		return root
	case strings.HasPrefix(root, "~/") || strings.HasPrefix(root, "~\\"):
		if home != "" {
			return filepath.Join(home, root[2:])
		}
		return filepath.Clean(root)
	case !filepath.IsAbs(root):
		if home != "" {
			return filepath.Join(home, root)
		}
		return filepath.Clean(root)
	default:
		return filepath.Clean(root)
	}
}

// HomeFrom resolves an explicitly configured home. A non-empty configured
// value wins (env is not consulted); otherwise the brand's Home rules apply.
func (b Brand) HomeFrom(configured string) string {
	if strings.TrimSpace(configured) != "" {
		return NormalizeRoot(configured)
	}
	return b.Home()
}

// SessionsDir returns <home>/sessions.
func SessionsDir(home string) string { return filepath.Join(home, "sessions") }

// ArchivedDir returns <home>/archived_sessions.
func ArchivedDir(home string) string { return filepath.Join(home, "archived_sessions") }

// HistoryFile returns <home>/history.jsonl.
func HistoryFile(home string) string { return filepath.Join(home, "history.jsonl") }

// SessionIndexFile returns <home>/session_index.jsonl.
func SessionIndexFile(home string) string { return filepath.Join(home, "session_index.jsonl") }

// RolloutPattern is the glob for rollout files in one day directory. The
// filename is rollout-<timestamp>-<uuid>[_<fork-uuid>...].jsonl[.zst].
const RolloutPattern = "rollout-*.jsonl*"

// DayGlob returns the cross-platform glob for every rollout under
// <home>/sessions/YYYY/MM/DD.
func DayGlob(home string) string {
	return filepath.Join(SessionsDir(home), "*", "*", "*", RolloutPattern)
}

// ArchivedGlob returns the glob for archived rollouts (flat directory).
func ArchivedGlob(home string) string {
	return filepath.Join(ArchivedDir(home), RolloutPattern)
}

// FindRollouts returns every rollout file under home's sessions tree and the
// archived_sessions directory, sorted by path. It does not read file contents
// and skips missing or unreadable directories (a missing directory is not an
// error). The returned paths are OS-native; use ToSlash for wire-safe
// comparison.
func FindRollouts(home string) ([]string, error) {
	if strings.TrimSpace(home) == "" {
		return nil, nil
	}
	var out []string
	out = appendMatchingRollouts(out, ArchivedDir(home))
	out = appendDayRollouts(out, SessionsDir(home))
	slices.Sort(out)
	return slices.Compact(out), nil
}

func appendDayRollouts(out []string, sessionsDir string) []string {
	years, err := os.ReadDir(sessionsDir)
	if err != nil {
		return out
	}
	for _, year := range years {
		if !isDirOrSymlink(year) {
			continue
		}
		yearDir := filepath.Join(sessionsDir, year.Name())
		months, err := os.ReadDir(yearDir)
		if err != nil {
			continue
		}
		for _, month := range months {
			if !isDirOrSymlink(month) {
				continue
			}
			monthDir := filepath.Join(yearDir, month.Name())
			days, err := os.ReadDir(monthDir)
			if err != nil {
				continue
			}
			for _, day := range days {
				if !isDirOrSymlink(day) {
					continue
				}
				out = appendMatchingRollouts(out, filepath.Join(monthDir, day.Name()))
			}
		}
	}
	return out
}

func appendMatchingRollouts(out []string, dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		matched, err := filepath.Match(RolloutPattern, name)
		if err != nil || !matched {
			continue
		}
		full := filepath.Join(dir, name)
		if entry.Type()&os.ModeSymlink != 0 {
			if fi, statErr := os.Stat(full); statErr != nil || fi.IsDir() {
				continue
			}
		}
		out = append(out, full)
	}
	return out
}

func isDirOrSymlink(e os.DirEntry) bool {
	return e.IsDir() || e.Type()&os.ModeSymlink != 0
}

// IsUUID reports whether id is a canonical UUID (hex groups, any case).
func IsUUID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := range 36 {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
				return false
			}
		}
	}
	return true
}

// RolloutID extracts the primary thread UUID from a rollout path. It mirrors
// the canonical filename grammar: rollout-<time>-<uuid>[_<fork-uuid>...].jsonl
// (optionally compressed with .zst). Fork suffixes are walked back across and
// the root UUID is returned. It returns "" for names that do not match the
// strict trailing-UUID shape (for example a malformed or .tmp file).
func RolloutID(path string) string {
	const ext, idLen = ".jsonl", 36
	base := baseName(path)
	base = strings.TrimSuffix(base, ".zst")
	if len(base) < idLen+len(ext) || !strings.HasSuffix(base, ext) {
		return ""
	}
	end := len(base) - len(ext)
	start := end - idLen
	if !IsUUID(base[start:end]) {
		return ""
	}
	// Walk left across "_<uuid>" fork segments to the root thread id.
	for start >= idLen+1 && base[start-1] == '_' && IsUUID(base[start-idLen-1:start-1]) {
		end, start = start-1, start-idLen-1
	}
	if start > 0 && base[start-1] != '-' {
		return ""
	}
	return base[start:end]
}

func baseName(path string) string {
	if i := strings.LastIndexAny(path, `/\`); i >= 0 {
		return path[i+1:]
	}
	return path
}

// ToSlash converts an OS path to forward-slash form for wire/JSON output and
// cross-platform comparison.
func ToSlash(p string) string { return filepath.ToSlash(p) }

// FromSlash converts a forward-slash wire path to the OS form.
func FromSlash(p string) string { return filepath.FromSlash(p) }

// StripWinExtendedPath removes the Windows extended-length prefixes the
// app-server can report (\\?\ and //?/), normalizing UNC forms. It is a
// portable copy of the host's path normalization so SDK consumers compare
// paths the same way. Non-Windows paths pass through the default branch.
func StripWinExtendedPath(p string) string {
	if len(p) < 6 {
		return p
	}
	forward := false
	var rest string
	switch {
	case strings.HasPrefix(p, `\\?\`):
		rest = p[4:]
	case strings.HasPrefix(p, `//?/`):
		forward = true
		rest = p[4:]
	default:
		return p
	}
	if len(rest) >= 4 && (strings.EqualFold(rest[:4], `unc\`) || strings.EqualFold(rest[:4], `unc/`)) {
		unc := rest[4:]
		slashed := strings.ReplaceAll(unc, `\`, `/`)
		host, after, ok := strings.Cut(slashed, "/")
		share, _, _ := strings.Cut(after, "/")
		if !ok || host == "" || share == "" || share == "." || share == ".." ||
			strings.HasPrefix(host, "?") || strings.HasPrefix(host, ".") {
			return p
		}
		if forward {
			return "//" + slashed
		}
		return `\\` + strings.ReplaceAll(unc, "/", `\`)
	}
	if len(rest) >= 3 && isDriveLetter(rest[0]) && rest[1] == ':' && (rest[2] == '\\' || rest[2] == '/') {
		return rest
	}
	return p
}

func isDriveLetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
