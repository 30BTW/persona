package nodekit

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestCodexMainToolOutputBudget(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		want        bool
	}{
		{"unset", `{"config":{}}`, true},
		{"configured", `{"config":{"tool_output_token_limit":900}}`, false},
		{"missing", `{}`, false},
		{"unsupported", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := CodexThreadConfig(8192, "compact")
			cwd := t.TempDir()
			DefaultMainToolOutput(t.Context(), cwd, config, func(ctx context.Context, method string, params, out any) error {
				if _, ok := ctx.Deadline(); !ok || method != "config/read" || params.(map[string]any)["cwd"] != cwd {
					t.Fatalf("expected a time-limited config read for %q, got %s %v", cwd, method, params)
				}
				if tc.reply == "" {
					return errors.New("unsupported")
				}
				return json.Unmarshal([]byte(tc.reply), out)
			})
			if got, set := config["tool_output_token_limit"]; set != tc.want || set && got != 4096 {
				t.Fatalf("tool output override = %v, expected default = %t", got, tc.want)
			}
			if config["model_auto_compact_token_limit"] != 8192 || config["compact_prompt"] != "compact" {
				t.Fatal("lost compaction settings")
			}
		})
	}
}
