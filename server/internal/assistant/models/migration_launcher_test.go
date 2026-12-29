package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSelectMigrationLauncherBindsExactOrMappedCapability(t *testing.T) {
	claude := proto.Launcher{Name: "claude", Assistant: true}
	codex := proto.Launcher{Name: "codex", Agent: "codex", Assistant: true}
	if name, state, mapping, _ := selectMigrationLauncher([]proto.Launcher{claude, codex}, "claude"); name != "claude" || state != "available" || mapping != "exact" {
		t.Fatalf("exact selection = %q %q %q", name, state, mapping)
	}
	if name, state, mapping, _ := selectMigrationLauncher([]proto.Launcher{codex}, "claude"); name != "codex" || state != "available" || mapping != "mapped" {
		t.Fatalf("mapped selection = %q %q %q", name, state, mapping)
	}
	if name, state, _, reason := selectMigrationLauncher([]proto.Launcher{{Name: "other"}}, "claude"); name != "" || state != "unavailable" || reason != "launcher_not_advertised" {
		t.Fatalf("unsupported selection = %q %q %q", name, state, reason)
	}
}
