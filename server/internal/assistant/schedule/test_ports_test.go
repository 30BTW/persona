package schedule

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/readiness"
)

// testPorts are safe zero collaborators for unit tests that drive the due/execution flow without wiring each owner.
// They are installed explicitly with WithTestPorts; the production composition root wires the real ports.
type testPorts struct{}

func (testPorts) DirectionClearInProgress(context.Context, string, string) bool { return false }
func (testPorts) RefusalStops(context.Context, string, string) bool             { return false }
func (testPorts) DispatchOverlapTodo(error) (string, bool)                      { return "", false }

func (testPorts) IsDirectionLeader(context.Context, string) bool          { return false }
func (testPorts) UnassignedDirectionTodos(context.Context, string) string { return "" }

func (testPorts) MachineFallbackConfig(context.Context) ([]string, time.Duration) {
	return nil, 0
}
func (testPorts) MachinePhysicallyOffline(context.Context, string) bool { return false }
func (testPorts) MachinePhysicallyOnline(context.Context, string) bool  { return false }
func (testPorts) MachineOfflineSince(string) (time.Time, bool)          { return time.Time{}, false }

func (testPorts) ReadinessAssess(context.Context, bool, time.Duration) readiness.Readiness {
	return readiness.Readiness{Mode: readiness.ReadinessFull}
}
func (testPorts) RoutinesWaiting(context.Context, bool) bool { return false }
func (testPorts) MainConversationID(context.Context) string  { return "" }
func (testPorts) SpaceRedacts(context.Context, string) bool  { return false }
func (testPorts) AppendFeedNotice(context.Context, string, string) error {
	return nil
}

func (testPorts) EnsureScheduledTodos(context.Context) error { return nil }
func (testPorts) ScheduledTodo(string) (ScheduledTodo, bool) { return nil, false }
func (testPorts) CanSuperviseScheduledTodo(context.Context, string, string) bool {
	return false
}
func (testPorts) ScheduledTodoAgent(string) (string, string) { return "", "" }
func (testPorts) SignalScheduledCheck(string, string, string, string, time.Time, int64, string, string) {
}
func (testPorts) BackfillScheduledReview(context.Context, string, time.Time, string, string) error {
	return nil
}
func (testPorts) RaiseScheduledDecision(context.Context, string, json.RawMessage) error { return nil }
func (testPorts) SavedPermissionPolicy(context.Context) string                          { return "" }
func (testPorts) ResolveScheduledTodoSupervisor(context.Context, string) string         { return "" }
func (testPorts) TaskOrigins(context.Context) (map[string]TaskOrigin, bool) {
	return map[string]TaskOrigin{}, true
}
func (testPorts) ScheduledAskAfterOverride() time.Duration { return 0 }

// WithTestPorts installs permissive test doubles for the five owner ports a unit test does not focus on. Pass a
// specific With<Port> option afterwards to override the double under test.
func WithTestPorts() Option {
	p := testPorts{}
	return func(c *Component) {
		c.conversationWaits = p
		c.direction = p
		c.machineFallback = p
		c.readyGate = p
		c.todoBook = p
	}
}
