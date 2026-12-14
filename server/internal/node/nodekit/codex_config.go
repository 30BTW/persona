package nodekit

import (
	"context"
	"time"
)

// CodexThreadConfig sets the shell and compaction defaults shared by start and resume.
func CodexThreadConfig(compactLimit int, compactPrompt string) map[string]any {
	config := map[string]any{
		"shell_environment_policy.inherit":                 "all",
		"shell_environment_policy.ignore_default_excludes": true,
	}
	if compactLimit > 0 {
		config["model_auto_compact_token_limit"] = compactLimit
	}
	if compactPrompt != "" {
		config["compact_prompt"] = compactPrompt
	}
	return config
}

// DefaultMainToolOutput bounds model-visible results in the long-lived main thread.
// Ask the running server so launcher, profile and workspace overrides all win.
// An unsupported or delayed config read leaves the runtime's policy alone.
func DefaultMainToolOutput(ctx context.Context, cwd string, config map[string]any, call func(context.Context, string, any, any) error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var reply struct {
		Config *struct {
			Limit *int `json:"tool_output_token_limit"`
		}
	}
	if err := call(ctx, "config/read", map[string]any{"cwd": cwd}, &reply); err != nil || reply.Config == nil || reply.Config.Limit != nil {
		return
	}
	config["tool_output_token_limit"] = 4096
}
