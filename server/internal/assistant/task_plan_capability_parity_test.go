//go:build !assistant_shard || assistant_task

package assistant

import "github.com/nwverse/persona/server/internal/assistant/launch"

// Kept separate from task_plan_parity_test.go so the strict core package launch is never imported alongside reflect.
func isValidTaskPlanCapability(raw string) bool {
	return launch.ParseCapability(raw).IsOk()
}
