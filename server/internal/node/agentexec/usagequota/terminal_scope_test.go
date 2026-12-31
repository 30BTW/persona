package usagequota_test

import (
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeProfileSource mirrors the family owner semantics: it accepts its own
// agent (and the legacy empty-agent Claude row), is known even when the
// session has no directory, and returns the bound directory only for the
// sessions it was given.
type fakeProfileSource struct {
	agent string
	dirs  map[string]string
}

func (s fakeProfileSource) ProfileDir(sessionID, agent string) (string, string, bool) {
	if agent != "" && agent != s.agent {
		return "", "", false
	}
	return s.agent, s.dirs[sessionID], true
}

// The quota owner owns the precedence and scope decision; the node root binds
// the Claude and Codex sources. The table is migrated unchanged in assertions
// from the node-root TestTerminalQuotaScopeWiredToProfileSources.
func TestTerminalQuotaScopeWiredToProfileSources(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")

	sources := []usagequota.ProfileDirSource{
		fakeProfileSource{agent: "claude", dirs: map[string]string{"s1": claudeDir}},
		fakeProfileSource{agent: "codex", dirs: map[string]string{"t1": codexHome}},
	}
	resolve := func(dir string) string { return filepath.Clean(dir) }

	for _, tc := range []struct {
		id, agent, want string
	}{
		{"s1", "claude", usagequota.ProfileScopeForDir("claude", claudeDir, resolve)},
		{"s1", "", usagequota.ProfileScopeForDir("claude", claudeDir, resolve)},
		{"t1", "codex", usagequota.ProfileScopeForDir("codex", codexHome, resolve)},
		{"s1", "cursor", ""},
		{"missing", "codex", ""},
	} {
		row := proto.Session{SessionID: tc.id, Agent: tc.agent, TurnErrorKind: proto.TurnErrorUsageLimit}
		usagequota.ApplyTerminalQuotaScope(&row, sources, resolve)
		if got := row.QuotaScope(); got != tc.want {
			t.Fatalf("%s/%s scope %q, want %q", tc.id, tc.agent, got, tc.want)
		}
	}
}

// A source that knows a session but cannot name an absolute directory leaves
// the scope untouched and stops the precedence walk.
func TestTerminalQuotaScopeEmptyDirKeepsLauncherScope(t *testing.T) {
	row := proto.Session{SessionID: "s", Agent: "codex", TurnErrorKind: proto.TurnErrorUsageLimit}
	sources := []usagequota.ProfileDirSource{
		fakeProfileSource{agent: "codex", dirs: map[string]string{}},
		fakeProfileSource{agent: "claude", dirs: map[string]string{"s": "/home/.claude"}},
	}
	usagequota.ApplyTerminalQuotaScope(&row, sources, filepath.Clean)
	if got := row.QuotaScope(); got != "" {
		t.Fatalf("scope %q, want empty", got)
	}
}
