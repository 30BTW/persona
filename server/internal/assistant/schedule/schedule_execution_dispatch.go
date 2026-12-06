package schedule

import (
	"cmp"
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Task-specific wire parameters and execution evidence stay together; runTask owns the scheduling lifecycle.
func (c *Component) taskSourceParams(ctx context.Context, t Task, text, cwd string, lang i18n.Lang) (map[string]any, error) {
	params := map[string]any{"session_id": t.SessionID, "text": text, "message_source": TaskMessageSource(t), "permission_mode": t.PermissionMode, "resume_only": true}
	if cwd != "" {
		params["cwd"], params["task_execution"] = cwd, true
	}
	err := c.host.SendModel(ctx, t.MachineID, t.SessionID, params, lang)
	params["model_source"] = modelhttp.Source{Role: "routine", Todo: t.TodoID, Routine: t.ID}.Safe()
	return params, err
}

func TaskResumeParams(t Task, text string, ex TaskExecution) map[string]any {
	params := map[string]any{"model_source": modelhttp.Source{Role: "routine", Todo: t.TodoID, Routine: t.ID}, "session_id": t.RunSessionID, "text": text, "message_source": TaskMessageSource(t), "permission_mode": t.PermissionMode, "resume_only": true, "cwd": ex.Cwd, "task_execution": true}
	if ex.LegacyCompatible {
		params[devicewire.LegacyTaskExecution] = true
	}
	return params
}

func (s *Component) sourceTaskExecution(ctx context.Context, t Task, params map[string]any) *TaskExecution {
	c, _ := s.host.Session(ctx, t.MachineID, t.SessionID)
	used, _ := params["launcher"].(string)
	model, _ := params["model"].(string)
	effort, _ := params["effort"].(string)
	cwd, _ := params["cwd"].(string)
	runtime, _ := params["runtime"].(string)
	return &TaskExecution{MachineID: t.MachineID, Launcher: used, Model: model, Effort: effort,
		Agent: c.Agent, Cwd: cmp.Or(cwd, c.Cwd), Runtime: runtime, PermissionMode: cmp.Or(t.PermissionMode, c.PermissionMode)}
}

// A pre-dispatch refusal may select the task's own conversation. A lost RPC response is not such proof.
func TaskSourceDefinitelyUnsent(err error, id string) bool {
	return errors.Is(err, apierr.ErrOffline) || errors.Is(err, assistantwire.ErrNoDevice) || nodeOutdated(err) || (err != nil && taskConversationUnavailable(err, id))
}

func (c *Component) taskConversationChanged(t Task, ex TaskExecution, override assistantwire.ModelBinding, run *ScheduleRun) bool {
	reason := taskExecutionChangeReason(t, ex, override)
	if reason == "" {
		return false
	}
	run.ConversationReason = reason
	c.host.Logf("task %s: %s; starting a new conversation", t.ID, run.ConversationReason)
	return true
}

func taskExecutionChangeReason(t Task, ex TaskExecution, override assistantwire.ModelBinding) string {
	switch {
	case t.RunExecution != nil && !compatibleTaskExecution(*t.RunExecution, ex):
		return "execution_changed"
	case t.RunExecution == nil && (t.Cwd != "" || t.ExecutionMachineID != "" || override != (assistantwire.ModelBinding{})):
		return "legacy_context"
	}
	return ""
}

func (c *Component) failSourceTaskRun(ctx context.Context, t Task, run ScheduleRun, err error) (proto.Session, error) {
	// ErrNotSent retries this same source after the existing delay; it does not select another conversation.
	return c.failTaskRun(ctx, t, run, err, !errors.Is(err, rpc.ErrNotSent) && callerror.Delivered(err) != "none")
}

func taskRunCompatibilityEvidence(ctx context.Context, run *ScheduleRun) {
	if devicewire.LegacyTaskExecutionUsed(ctx) {
		run.CompatibilityFallback = devicewire.LegacyTaskExecutionFallback
	}
}

func (c *Component) failTaskRun(ctx context.Context, t Task, run ScheduleRun, err error, unknown bool) (proto.Session, error) {
	taskRunCompatibilityEvidence(ctx, &run)
	run.Status, run.Error, run.DeliveryUnknown = RunFailed, err.Error(), unknown
	id, streak := c.recordRunResult(run)
	run.ID = id
	if t.PageID != "" {
		c.host.PageStatusChanged(t.PageID)
		return proto.Session{}, err
	}
	if !unknown && run.Execution != nil {
		ex := run.Execution
		c.host.Logf("task %s refused before dispatch: retried=%t launcher=%q model=%q effort=%q: %v", t.ID, run.Retried, ex.Launcher, ex.Model, ex.Effort, err)
	}
	if unknown {
		c.OneOffFailed(ctx, t, run)
	} else {
		// A confirmed failure before dispatch is an actual run outcome: one alert per error, with the order and
		// recovery bookkeeping that ordinary watched runs get. One-offs, manual runs and briefings keep their paths.
		if failureNoticeTracked(t, run) {
			c.SettleFailureNoticeFailure(ctx, t, run, run.Error, streak)
		}
		c.oneOffNotStarted(ctx, t, run, err)
	}
	return proto.Session{}, err
}

// Only structured parameter refusals stop the automatic retry. Provider configuration can change between
// admission and request preparation, so provider/RPC/discovery errors retain their existing recovery path.
func taskConfigurationRefusal(err error) bool {
	var message *i18n.Message
	if !errors.As(err, &message) {
		return false
	}
	switch message.Key {
	case "assistant-models.err_effort_unsupported", "assistant-models.err_model_invalid", "assistant-schedule.task_execution_wait_timeout":
		return true
	}
	return false
}
