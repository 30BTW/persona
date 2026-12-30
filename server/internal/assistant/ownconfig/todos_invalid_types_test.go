// Invalid opt-in values must fail through the current manager config reader instead of silently enabling behavior.
package ownconfig_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
)

func TestOwnConfigTodosRejectsInvalidTypes(t *testing.T) {
	const minutesBound = 1440 // root supervise_batch.go: maxSupervisionBatchMinutes
	for _, section := range []string{
		`{"soft_binding":"true"}`,
		`{"allow_multi_agent_reuse":1}`,
		`{"decision_bridge":{"enabled":"true"}}`,
		`{"decision_bridge":{"sync_approvals":1}}`,
		`{"decision_bridge":{"sync_todo_decisions":"false"}}`,
		`{"decision_bridge":{"timeout_ms":"2500"}}`,
	} {
		t.Run(section, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "manager.json")
			if err := os.WriteFile(file, []byte(`{"todos":`+section+`}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ownconfig.Read(file, minutesBound); err == nil {
				t.Fatal("invalid todos config was accepted")
			}
		})
	}
}
