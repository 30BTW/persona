//go:build !node_shard || node_claude

package node

import (
	"context"
	"path/filepath"
	"testing"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestClaudeGatewayDefaultMode(t *testing.T) {
	t.Run("managed gateway defaults to ask-each-time when unset", func(t *testing.T) {
		n, home := testNode(t)
		l := proto.ManagedLauncher{
			Name:    "gw",
			BaseURL: "https://gateway.example.com",
			Model:   "example-fast",
		}
		if got := n.claudeGatewayDefaultMode(context.Background(), "gw", home, "", l, true); got != proto.ModeDefault {
			t.Fatalf("claudeGatewayDefaultMode = %q, want %q", got, proto.ModeDefault)
		}
	})

	t.Run("managed gateway overrides settings auto mode to default", func(t *testing.T) {
		n, home := testNode(t)
		writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{"permissions":{"defaultMode":"auto"}}`)
		l := proto.ManagedLauncher{
			Name:    "gw",
			BaseURL: "https://gateway.example.com",
			Model:   "example-fast",
		}
		if got := n.claudeGatewayDefaultMode(context.Background(), "gw", home, "", l, true); got != proto.ModeDefault {
			t.Fatalf("claudeGatewayDefaultMode = %q, want %q", got, proto.ModeDefault)
		}
	})

	t.Run("managed gateway respects explicit non-auto settings defaultMode", func(t *testing.T) {
		n, home := testNode(t)
		writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{"permissions":{"defaultMode":"acceptEdits"}}`)
		l := proto.ManagedLauncher{
			Name:    "gw",
			BaseURL: "https://gateway.example.com",
			Model:   "example-fast",
		}
		if got := n.claudeGatewayDefaultMode(context.Background(), "gw", home, "", l, true); got != "" {
			t.Fatalf("claudeGatewayDefaultMode = %q, want empty so acceptEdits applies", got)
		}
	})

	t.Run("managed gateway with explicit classifier server keeps launcher default", func(t *testing.T) {
		n, home := testNode(t)
		l := proto.ManagedLauncher{
			Name:    "gw",
			BaseURL: "https://gateway.example.com",
			Env:     "CLAUDE_CODE_AUTO_MODE_SERVER=https://classifier.example.com",
		}
		if got := n.claudeGatewayDefaultMode(context.Background(), "gw", home, "", l, true); got != "" {
			t.Fatalf("claudeGatewayDefaultMode = %q, want empty", got)
		}
	})

	t.Run("managed gateway with explicit permission arg keeps launcher default", func(t *testing.T) {
		n, home := testNode(t)
		l := proto.ManagedLauncher{
			Name:    "gw",
			BaseURL: "https://gateway.example.com",
			Args:    []string{"--permission-mode", proto.ModePlan},
		}
		if got := n.claudeGatewayDefaultMode(context.Background(), "gw", home, "", l, true); got != "" {
			t.Fatalf("claudeGatewayDefaultMode = %q, want empty", got)
		}
	})

	t.Run("direct Anthropic managed launcher keeps launcher default", func(t *testing.T) {
		n, home := testNode(t)
		for _, base := range []string{"", "https://api.anthropic.com"} {
			l := proto.ManagedLauncher{Name: "direct", BaseURL: base}
			if got := n.claudeGatewayDefaultMode(context.Background(), "direct", home, "", l, true); got != "" {
				t.Fatalf("base %q: claudeGatewayDefaultMode = %q, want empty", base, got)
			}
		}
	})

	t.Run("managed non-Claude launcher keeps launcher default", func(t *testing.T) {
		n, home := testNode(t)
		l := proto.ManagedLauncher{Name: "cx", Agent: "codex", BaseURL: "https://gateway.example.com"}
		if got := n.claudeGatewayDefaultMode(context.Background(), "cx", home, "", l, true); got != "" {
			t.Fatalf("claudeGatewayDefaultMode = %q, want empty", got)
		}
	})

	t.Run("unmanaged claude with gateway in settings defaults to ask-each-time", func(t *testing.T) {
		n, home := testNode(t)
		t.Setenv("ANTHROPIC_BASE_URL", "")
		t.Setenv("CLAUDE_CODE_AUTO_MODE_SERVER", "")
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{"env":{"ANTHROPIC_BASE_URL":"https://gateway.example.com"}}`)
		if got := n.claudeGatewayDefaultMode(context.Background(), "claude", home, "", proto.ManagedLauncher{}, false); got != proto.ModeDefault {
			t.Fatalf("claudeGatewayDefaultMode = %q, want %q", got, proto.ModeDefault)
		}
	})

	t.Run("unmanaged plain claude without gateway keeps launcher default", func(t *testing.T) {
		n, home := testNode(t)
		t.Setenv("ANTHROPIC_BASE_URL", "")
		t.Setenv("CLAUDE_CODE_AUTO_MODE_SERVER", "")
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		if got := n.claudeGatewayDefaultMode(context.Background(), "claude", home, "", proto.ManagedLauncher{}, false); got != "" {
			t.Fatalf("claudeGatewayDefaultMode = %q, want empty", got)
		}
	})

	t.Run("unmanaged wrapper is asked for its own configuration", func(t *testing.T) {
		n, home := testNode(t)
		t.Setenv("ANTHROPIC_BASE_URL", "")
		t.Setenv("CLAUDE_CODE_AUTO_MODE_SERVER", "")
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		profile := filepath.Join(home, "profile")
		writeFile(t, filepath.Join(profile, "settings.json"), `{"env":{"ANTHROPIC_BASE_URL":"https://gateway.example.com"}}`)
		for launcher, want := range map[string]string{"example-wrapper": proto.ModeDefault, "codex": ""} {
			stamp, settled := shellStamp(n.home, launcher)
			if _, err := nodeassistant.DefaultProfileProbeCache().Get(t.Context(), n.home, launcher, nil, stamp, settled, func(context.Context) (any, bool, error) {
				return mprobe.Probe{Env: map[string]string{"CLAUDE_CONFIG_DIR": profile}}, true, nil
			}); err != nil {
				t.Fatal(err)
			}
			if got := n.claudeGatewayDefaultMode(t.Context(), launcher, home, "", proto.ManagedLauncher{}, false); got != want {
				t.Errorf("%s: %q, want %q", launcher, got, want)
			}
		}
	})

	t.Run("whitespace classifier with auto defaultMode still defaults to ask-each-time", func(t *testing.T) {
		n, home := testNode(t)
		t.Setenv("ANTHROPIC_BASE_URL", "")
		t.Setenv("CLAUDE_CODE_AUTO_MODE_SERVER", "")
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		writeFile(t, filepath.Join(home, ".claude", "settings.json"),
			`{"env":{"ANTHROPIC_BASE_URL":"https://gateway.example.com","CLAUDE_CODE_AUTO_MODE_SERVER":"   "},"permissions":{"defaultMode":"auto"}}`)
		if got := n.claudeGatewayDefaultMode(context.Background(), "claude", home, "", proto.ManagedLauncher{}, false); got != proto.ModeDefault {
			t.Fatalf("unmanaged: claudeGatewayDefaultMode = %q, want %q", got, proto.ModeDefault)
		}
		managed := proto.ManagedLauncher{Name: "gw", BaseURL: "https://gateway.example.com", Env: `CLAUDE_CODE_AUTO_MODE_SERVER="   "`}
		if got := n.claudeGatewayDefaultMode(context.Background(), "gw", home, "", managed, true); got != proto.ModeDefault {
			t.Fatalf("managed: claudeGatewayDefaultMode = %q, want %q", got, proto.ModeDefault)
		}
	})
}
