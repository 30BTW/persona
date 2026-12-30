package todolist

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type taskListDigestKey struct{}

// WithTaskListDigest marks ctx as a Core task list read so session input observation
// narrows to fields that can actually change TaskSummary, Counts, or pipeline projections.
func WithTaskListDigest(ctx context.Context) context.Context {
	return context.WithValue(ctx, taskListDigestKey{}, true)
}

// IsTaskListDigest reports whether ctx uses the narrowed Core task list session digest.
func IsTaskListDigest(ctx context.Context) bool {
	on, _ := ctx.Value(taskListDigestKey{}).(bool)
	return on
}

// RunDigest is the narrowed comparable snapshot of active run sessions, failed machines,
// and pending interactions used by observeTodoListInput.
type RunDigest struct {
	sessions map[[2]string]sessionDigest
	failed   map[string]bool
	cards    map[[2]string][]proto.Interaction
}

type sessionDigest struct {
	st                  string
	sts                 string
	archived            bool
	deleted             bool
	starting            bool
	assistant           bool
	bgWorking           bool
	bgRunning           bool
	awaitsReply         bool
	awaitingFirst       bool
	hasTerminal         bool
	pendingCount        int
	startErr            string
	stateSince          time.Time
	updatedAt           time.Time
	turnErr             string
	turnErrCode         string
	turnErrReset        time.Time
	asks                string
	todoRef             string
	hasWork             bool
	workSeg             string
	workOn              string
	workWait            string
	workHasAgent        bool
	workDeferred        bool
	workIx              string
	workCloseout        proto.CloseoutStatus
	workCloseoutWaiting string
	workCloseoutMissing string
	workTurnAt          time.Time
	workResetsAt        time.Time
	workWakeAt          time.Time
	// Legacy /todos line fields; omitted for Core task list reads (except non-working attentionReason).
	title           string
	activity        string
	lastText        string
	attentionReason string
}

// ObserveRunInputs builds and records a narrowed RunDigest check only when ctx has an active,
// non-validating cache observer, skipping digest construction and re-check closure setup otherwise.
func ObserveRunInputs[R any](
	ctx context.Context,
	sessions map[[2]string]proto.Session,
	failed map[string]bool,
	cards map[[2]string][]proto.Interaction,
	read func(context.Context) R,
	parts func(R) (map[[2]string]proto.Session, map[string]bool, map[[2]string][]proto.Interaction),
) {
	if !ObservingInputs(ctx) {
		return
	}
	ObserveInput(ctx, RunInputsDigest(ctx, sessions, failed, cards), RunInputsDigestOf(read, parts))
}

// RunInputsDigestOf adapts a reader returning a caller-defined struct into a RunDigest re-check closure.
func RunInputsDigestOf[R any](read func(context.Context) R, parts func(R) (map[[2]string]proto.Session, map[string]bool, map[[2]string][]proto.Interaction)) func(context.Context) RunDigest {
	return func(ctx context.Context) RunDigest {
		sessions, failed, cards := parts(read(ctx))
		return RunInputsDigest(ctx, sessions, failed, cards)
	}
}

// RunInputsDigest extracts only the session fields that affect list projection output.
// For Core task list reads (WithTaskListDigest), high-frequency working fields such as
// LastText, Activity, UpdatedAt (while actively running), transcript Rev, and token counts
// are excluded so live tool output does not invalidate cached list snapshots.
func RunInputsDigest(ctx context.Context, sessions map[[2]string]proto.Session, failed map[string]bool, cards map[[2]string][]proto.Interaction) RunDigest {
	taskOnly := IsTaskListDigest(ctx)
	narrowed := make(map[[2]string]sessionDigest, len(sessions))
	for k, s := range sessions {
		narrowed[k] = digestSession(s, taskOnly)
	}
	return RunDigest{sessions: narrowed, failed: failed, cards: cards}
}

func digestSession(s proto.Session, taskOnly bool) sessionDigest {
	d := sessionDigest{
		st:            s.State,
		sts:           s.Status,
		archived:      s.Archived,
		deleted:       s.IsDeleted(),
		starting:      s.Starting,
		assistant:     s.Assistant,
		bgWorking:     s.BackgroundWorking,
		bgRunning:     sessionHasRunningBackground(s),
		awaitsReply:   s.AwaitsReply,
		awaitingFirst: s.AwaitingFirstMessage,
		hasTerminal:   s.PaneID != "" && (s.Capabilities == nil || s.Capabilities.Terminal),
		pendingCount:  s.PendingInteractions,
		startErr:      s.StartError,
		stateSince:    s.StateSince.UTC(),
		turnErr:       s.TurnError,
		turnErrCode:   s.TurnErrorKind,
		asks:          s.Asks,
	}
	if s.TurnErrorResetsAt != nil {
		d.turnErrReset = s.TurnErrorResetsAt.UTC()
	}
	if s.Todo != nil {
		d.todoRef = s.Todo.ID
	}
	if w := s.Work; w != nil {
		d.hasWork = true
		d.workSeg = string(w.Phase)
		d.workOn = w.On
		d.workWait = w.Wait
		d.workHasAgent = w.Agent != nil
		d.workDeferred = w.Deferred
		d.workIx = string(w.InteractionID)
		if w.Closeout != nil {
			d.workCloseout = w.Closeout.Status
			d.workCloseoutWaiting = w.Closeout.Waiting
			d.workCloseoutMissing = w.Closeout.Missing
		}
		d.workTurnAt = w.TurnAt.UTC()
		d.workResetsAt = w.ResetsAt.UTC()
		d.workWakeAt = w.WakeAt.UTC()
	}
	activelyWorking := (s.State == proto.StateWorking || (s.State == "" && s.Status == proto.StatusWorking)) &&
		!s.BackgroundWorking && !s.Starting && !s.Archived && !s.IsDeleted()
	if !taskOnly {
		d.updatedAt = s.UpdatedAt.UTC()
		d.title = s.Title
		d.activity = s.Activity
		d.lastText = s.LastText
		d.attentionReason = s.AttentionReason
	} else {
		if !activelyWorking || s.StateSince.IsZero() {
			d.updatedAt = s.UpdatedAt.UTC()
		}
		if !activelyWorking {
			d.title = s.Title
			d.attentionReason = s.AttentionReason
		}
	}
	return d
}

func sessionHasRunningBackground(s proto.Session) bool {
	if s.BackgroundWorking || s.BlockingBackgroundCount() > 0 || s.Children().Working > 0 {
		return true
	}
	for _, a := range s.Subagents {
		if a.Running {
			return true
		}
	}
	for _, w := range s.Workflows {
		if w.Running {
			return true
		}
	}
	return false
}
