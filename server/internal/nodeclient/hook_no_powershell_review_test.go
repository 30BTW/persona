package nodeclient

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestCachedPowerShellHookContinuesWithoutNode(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir()) // No Node socket exists in this home.
	for _, tt := range []struct {
		name, command string
	}{
		{"process_pipeline", "Get-Process personad | Select-Object Id, Path, StartTime"},
		{"cim_filter_pipeline", `Get-CimInstance Win32_Process -Filter "Name='bash.exe'" | Select-Object ProcessId, ParentProcessId, CreationDate`},
		{"multiline_for", "$values = 1, 2, 3\nfor ($i = 0; $i -lt $values.Count; $i++) {\n    Write-Output $values[$i]\n}"},
		{"multiline_foreach", "$values = 1, 2, 3\n$values | ForEach-Object {\n    Write-Output $_\n}"},
		{"expression", "Invoke-Expression 'bash --version'"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			input, err := json.Marshal(map[string]any{
				"hook_event_name": "PreToolUse", "tool_name": "PowerShell",
				"tool_input": map[string]string{"command": tt.command},
			})
			if err != nil {
				t.Fatal(err)
			}
			// Hook consumes this command only as JSON data; no command is executed.
			got := Hook(ctx, input, "")
			var value map[string]any
			if json.Unmarshal(got, &value) != nil || value["continue"] != true || len(value) != 1 {
				t.Fatalf("cached command hook reviewed or changed permissions: %s", got)
			}
		})
	}
}
