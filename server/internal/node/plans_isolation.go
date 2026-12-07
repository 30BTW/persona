package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Claude Code writes plan-mode plans to a single global directory (~/.claude/plans by default), so every Persona
// sub-agent shares one folder and its plan files survive the agent's close (X10). For Persona-started Claude terminal
// agents we instead redirect plansDirectory to a per-session directory inside the agent's working directory
// (<cwd>/.persona/plans/<sessionID>) via a per-session --settings file, and remove that exact directory (and the
// settings file) when the session is retired. The id is sanitized before it is used as a path component, and cleanup
// only ever removes the one session's directory, never the shared global plans folder or another active session's.

const (
	// claudePlansDirRel is the plans root relative to the agent's cwd (Claude requires plansDirectory relative to
	// the project root and inside it).
	claudePlansDirRel = ".persona/plans"
	// claudePlanSettingsDir is the node-data subdirectory holding the per-session merged settings files.
	claudePlanSettingsDir = "plan-settings"
)

// safePlanID makes a session id safe to use as a single path component. Persona session ids are hex/UUID-like, but
// runtime ids can carry other characters; anything outside [A-Za-z0-9_-] becomes "_".
func safePlanID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return "session"
	}
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 128 {
		out = out[:128]
	}
	return out
}

// claudePlansDir returns the absolute per-session plans directory under cwd.
func claudePlansDir(cwd, sessionID string) string {
	return filepath.Join(cwd, filepath.FromSlash(claudePlansDirRel), safePlanID(sessionID))
}

// claudePlansRelativeSetting returns the slash-separated plansDirectory value for the settings JSON (relative to cwd).
func claudePlansRelativeSetting(sessionID string) string {
	return claudePlansDirRel + "/" + safePlanID(sessionID)
}

// claudePlanSettingsPath returns the per-session merged settings file path under nodeDir.
func claudePlanSettingsPath(nodeDir, sessionID string) string {
	return filepath.Join(nodeDir, claudePlanSettingsDir, safePlanID(sessionID)+".json")
}

// prepareClaudePlansIsolation creates the per-session plans directory and a per-session settings file that sets
// plansDirectory to it. If existingSettings is a readable Claude settings file (the path the launch would otherwise
// pass with --settings), its JSON object is merged into the new file so hooks/env/model settings are preserved; the
// original file is never modified (it may be shared). It returns the settings file path to pass as --settings and the
// absolute plans directory. On any failure it returns an empty settings path and an error; the caller then launches
// without isolation (fail-open for the agent start).
func prepareClaudePlansIsolation(nodeDir, cwd, sessionID, existingSettings string) (string, string, error) {
	if cwd == "" || sessionID == "" {
		return "", "", nil
	}
	plansDir := claudePlansDir(cwd, sessionID)
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		return "", "", err
	}
	settingsDir := filepath.Join(nodeDir, claudePlanSettingsDir)
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		return "", "", err
	}

	merged := map[string]any{}
	if strings.TrimSpace(existingSettings) != "" {
		if raw, err := os.ReadFile(existingSettings); err == nil {
			_ = json.Unmarshal(raw, &merged) // a non-object/empty file starts from an empty map
			if merged == nil {
				merged = map[string]any{}
			}
		}
	}
	merged["plansDirectory"] = claudePlansRelativeSetting(sessionID)
	payload, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return "", "", err
	}
	settingsPath := claudePlanSettingsPath(nodeDir, sessionID)
	if err := os.WriteFile(settingsPath, payload, 0o600); err != nil {
		return "", "", err
	}
	return settingsPath, plansDir, nil
}

// removeClaudePlansIsolation deletes the one session's plans directory and its merged settings file. It is precise by
// session id and best-effort: errors are returned for logging but never block the close. Sibling sessions' plan
// directories and the global ~/.claude/plans are untouched.
func removeClaudePlansIsolation(nodeDir, cwd, sessionID string) error {
	var firstErr error
	if cwd != "" && sessionID != "" {
		plansDir := claudePlansDir(cwd, sessionID)
		if err := os.RemoveAll(plansDir); err != nil {
			firstErr = err
		}
		// Remove the now-empty per-cwd plans root; os.Remove fails when it still holds other sessions.
		_ = os.Remove(filepath.Join(cwd, filepath.FromSlash(claudePlansDirRel)))
		// Remove the now-empty .persona root as well so a repository that only used plan isolation is left with no
		// empty .persona/ directory. os.Remove is non-recursive: it succeeds only when nothing else lives under it.
		_ = os.Remove(filepath.Join(cwd, ".persona"))
	}
	if nodeDir != "" && sessionID != "" {
		if err := os.Remove(claudePlanSettingsPath(nodeDir, sessionID)); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// prepareClaudePlansIsolationNode is the Node-bound wrapper used by the launch path.
func (n *Node) prepareClaudePlansIsolation(cwd, sessionID, existingSettings string) string {
	settingsPath, _, err := prepareClaudePlansIsolation(n.dir, cwd, sessionID, existingSettings)
	if err != nil {
		n.logf("claude plans isolation for session %s: %v", sessionID, err)
		return ""
	}
	return settingsPath
}

// cleanupClaudePlansIsolationNode is the Node-bound wrapper used by the retire path.
func (n *Node) cleanupClaudePlansIsolation(sessionID, cwd string) {
	if err := removeClaudePlansIsolation(n.dir, cwd, sessionID); err != nil {
		n.logf("claude plans isolation cleanup for session %s: %v", sessionID, err)
	}
}

// plansIsolationCwd returns the working directory the session's per-session plan isolation was prepared under. The
// durable node session record is authoritative (the after-exit retire branch no longer has a live agent row); the
// live agent row is a fallback for other call paths. An empty result makes cleanup touch only the node-data settings.
func (n *Node) plansIsolationCwd(sessionID string) string {
	if st, ok := n.state.get(sessionID); ok && strings.TrimSpace(st.Cwd) != "" {
		return st.Cwd
	}
	if a, ok := n.agent(sessionID); ok && strings.TrimSpace(a.Cwd) != "" {
		return a.Cwd
	}
	return ""
}
