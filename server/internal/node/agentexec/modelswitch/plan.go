package modelswitch

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// Planner constants mirrored from the node kernel vocabulary.
const (
	agyAgent  = "agy"
	codexEng  = "codex"
	claudeEng = "claude"
)

var plannerUUIDRe = lazyre.New(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ProjectCwd resolves the conversation directory a switch resumes in from the
// record's directory, the live agent's directory and the transcript's own
// cwd: the candidate whose project folder is named after the transcript's
// project folder (or whose real path is). With no transcript yet it takes
// the record's or the live agent's directory.
func ProjectCwd(transcriptPath, recorded, live, transcriptCwd string) string {
	if transcriptPath == "" {
		return firstNonEmpty(recorded, live)
	}
	project := filepath.Base(filepath.Dir(transcriptPath))
	for _, c := range []string{recorded, live, transcriptCwd} {
		if c == "" {
			continue
		}
		if claudeProjectName(c) == project {
			return c
		}
		if real, err := filepath.EvalSymlinks(c); err == nil && claudeProjectName(real) == project {
			return c
		}
	}
	return ""
}

func isExcludedAgyPrefix(pfx string) bool {
	return pfx == "agy-remote" || pfx == "antigravity-desktop" || pfx == "desktop-agy"
}

func validAgyPrefix(pfx string) bool {
	return pfx != "" && !isExcludedAgyPrefix(pfx) &&
		!strings.ContainsAny(pfx, "@/\\ \t") && !strings.Contains(pfx, "..")
}

// AgySessionConversation extracts the native conversation UUID from a local
// Antigravity session ID ("agy-<uuid>" or "<managed-profile>-<uuid>"),
// rejecting remote and desktop runtime/session IDs.
func AgySessionConversation(id string) (string, bool) {
	if conv, ok := strings.CutPrefix(id, agyAgent+"-"); ok && plannerUUIDRe.MatchString(conv) {
		return conv, true
	}
	if len(id) > 37 && (id[len(id)-37] == '-' || id[len(id)-37] == '_') {
		pfx, tail := id[:len(id)-37], id[len(id)-36:]
		if validAgyPrefix(pfx) && plannerUUIDRe.MatchString(tail) {
			return tail, true
		}
	}
	return "", false
}

// AgyResumeConversation strips the local Antigravity runtime prefix (default
// or managed profile) from a parked session ID, preserving the raw fallback.
func AgyResumeConversation(id string) string {
	if conv, ok := AgySessionConversation(id); ok {
		return conv
	}
	return strings.TrimPrefix(id, agyAgent+"-")
}

// AgyManagedConversation extracts the conversation UUID only when id is a
// default "agy-<uuid>" or belongs to a known local Antigravity runtime/profile.
func AgyManagedConversation(id, ownerRuntime, stateLauncher string, isManaged func(string) bool) (string, bool) {
	if conv, ok := strings.CutPrefix(id, agyAgent+"-"); ok && plannerUUIDRe.MatchString(conv) {
		return conv, true
	}
	if validAgyPrefix(ownerRuntime) {
		for _, sep := range []string{"-", "_"} {
			if conv, ok := strings.CutPrefix(id, ownerRuntime+sep); ok && plannerUUIDRe.MatchString(conv) {
				return conv, true
			}
		}
	}
	if len(id) > 37 && (id[len(id)-37] == '-' || id[len(id)-37] == '_') {
		pfx, tail := id[:len(id)-37], id[len(id)-36:]
		if validAgyPrefix(pfx) && plannerUUIDRe.MatchString(tail) {
			if (isManaged != nil && isManaged(pfx)) ||
				(stateLauncher != "" && (stateLauncher == agyAgent || (isManaged != nil && isManaged(stateLauncher)))) {
				return tail, true
			}
		}
	}
	return "", false
}

// AgyHandoffTranscriptSession preserves a managed profile session ID
// ("<profile>-<conv>" / "<profile>_<conv>") while canonicalizing pane session IDs to "agy-<conv>".
func AgyHandoffTranscriptSession(sessionID, conv string) string {
	if conv == "" {
		return sessionID
	}
	if got, ok := AgySessionConversation(sessionID); ok && got == conv {
		return sessionID
	}
	return agyAgent + "-" + conv
}

// claudeProjectName normalizes a directory to the project slug Claude uses.
func claudeProjectName(dir string) string {
	var b strings.Builder
	for _, c := range filepath.Clean(dir) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			b.WriteRune(c)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// dirExists reports whether path is an existing directory.
func dirExists(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}
