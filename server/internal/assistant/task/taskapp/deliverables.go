package taskapp

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// PersonalTodoListRevision builds a cheap, process-unique revision token for owner-scoped personal to-do lists
// from in-memory write/view counters and effective settings metadata without hydrating any rows.
func PersonalTodoListRevision(instance string, rows, categories, todoGen, viewGen uint64, timezone, settingsRev string) string {
	return instance + "." +
		strconv.FormatUint(rows, 10) + "." +
		strconv.FormatUint(categories, 10) + "." +
		strconv.FormatUint(todoGen, 10) + "." +
		strconv.FormatUint(viewGen, 10) + "." +
		timezone + "." + settingsRev
}

// DeliverableFlight coalesces concurrent live deliverable transcript reads keyed by a task snapshot fingerprint.
// One waiter's context cancellation never aborts the shared RPC while other waiters remain live; when the final
// waiter leaves (or the shared timeout expires), the shared context is canceled promptly.
type DeliverableFlight struct {
	mu      sync.Mutex
	group   singleflight.Group
	waiters map[string]*deliverableWait
}

type deliverableWait struct {
	ctx    context.Context
	cancel context.CancelFunc
	count  int
}

// Do runs fn at most once concurrently for identical key across live callers.
// Each caller honors its own ctx.Done(); live callers receive cloned results so callers never alias slices.
func (f *DeliverableFlight) Do(
	ctx context.Context,
	key string,
	parent context.Context,
	timeout time.Duration,
	fn func(context.Context) []assistantwire.TodoClosingProducts,
) ([]assistantwire.TodoClosingProducts, bool) {
	if ctx.Err() != nil {
		return nil, false
	}
	if parent == nil {
		parent = context.Background()
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	f.mu.Lock()
	if f.waiters == nil {
		f.waiters = make(map[string]*deliverableWait)
	}
	ctrl := f.waiters[key]
	if ctrl == nil {
		sharedCtx, cancel := context.WithTimeout(parent, timeout)
		ctrl = &deliverableWait{ctx: sharedCtx, cancel: cancel}
		f.waiters[key] = ctrl
	}
	ctrl.count++
	myCtrl := ctrl
	ch := f.group.DoChan(key, func() (any, error) {
		defer func() {
			f.mu.Lock()
			if f.waiters[key] == myCtrl {
				delete(f.waiters, key)
				f.group.Forget(key)
			}
			f.mu.Unlock()
			myCtrl.cancel()
		}()
		return fn(myCtrl.ctx), nil
	})
	f.mu.Unlock()

	select {
	case res := <-ch:
		f.mu.Lock()
		myCtrl.count--
		f.mu.Unlock()
		sources, _ := res.Val.([]assistantwire.TodoClosingProducts)
		return slices.Clone(sources), res.Shared
	case <-ctx.Done():
		f.mu.Lock()
		myCtrl.count--
		if myCtrl.count == 0 {
			if f.waiters[key] == myCtrl {
				delete(f.waiters, key)
				f.group.Forget(key)
			}
			myCtrl.cancel()
		}
		f.mu.Unlock()
		return nil, false
	}
}

// DeliverableAgentKey captures the bound agent fields that affect deliverable transcript resolution.
type DeliverableAgentKey struct {
	machine   string
	session   string
	linkedAt  time.Time
	cwd       string
	dismissed bool
	released  *time.Time
}

// NewDeliverableAgentKey constructs an active agent fingerprint entry for DeliverableFlightKey.
func NewDeliverableAgentKey(machine, session string, linkedAt time.Time, cwd string) DeliverableAgentKey {
	return DeliverableAgentKey{machine: machine, session: session, linkedAt: linkedAt, cwd: cwd}
}

// NewDeliverableBoundAgent constructs a bound agent record for DoneReportBoundClosing.
func NewDeliverableBoundAgent(machine, session, cwd string, linkedAt time.Time, dismissed bool, released *time.Time) DeliverableAgentKey {
	return DeliverableAgentKey{machine: machine, session: session, linkedAt: linkedAt, cwd: cwd, dismissed: dismissed, released: released}
}

// DeliverableWindow computes the [start, end] round window and optional user_check review cutoff.
func DeliverableWindow(createdAt, now time.Time, reopenedAt, doneAt, userCheckAt *time.Time) (start, end time.Time, cutoff *time.Time) {
	start, end = createdAt, now
	if reopenedAt != nil {
		start = *reopenedAt
	}
	if doneAt != nil {
		end = *doneAt
	}
	if userCheckAt != nil && !userCheckAt.IsZero() && userCheckAt.Before(end) {
		at := *userCheckAt
		cutoff, end = &at, at
	}
	return start, end, cutoff
}

// DeliverableFlightKey fingerprints the task snapshot inputs read by taskDeliverables so concurrent calls
// observing the exact same (taskID, updatedAt, state, agents) coalesce while distinct snapshots never alias.
func DeliverableFlightKey(
	taskID string,
	updatedAt, start time.Time,
	doneAt *time.Time,
	origin, notes, supervisionState, supervisor string,
	reviewCutoff *time.Time,
	agents []DeliverableAgentKey,
) string {
	h := sha256.New()
	writeKeyString(h, "deliv1")
	writeKeyString(h, taskID)
	writeKeyTime(h, updatedAt)
	writeKeyTime(h, start)
	writeKeyOptTime(h, doneAt)
	writeKeyString(h, origin)
	writeKeyString(h, notes)
	writeKeyString(h, supervisionState)
	writeKeyString(h, supervisor)
	writeKeyOptTime(h, reviewCutoff)
	writeKeyU64(h, uint64(len(agents)))
	for _, a := range agents {
		writeKeyString(h, a.machine)
		writeKeyString(h, a.session)
		writeKeyTime(h, a.linkedAt)
		writeKeyString(h, a.cwd)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// AppendUniqueDeliverables deduplicates criterion artifacts using the same equality rule as registeredDeliverables.
func AppendUniqueDeliverables(out, arts []assistantwire.CriterionArtifact) []assistantwire.CriterionArtifact {
	for _, a := range arts {
		if !slices.ContainsFunc(out, func(b assistantwire.CriterionArtifact) bool {
			return a.Kind == b.Kind && a.MachineID == b.MachineID && a.Path == b.Path && a.URL == b.URL && a.Build == b.Build &&
				(a.Kind != assistantwire.CriterionArtifactKindDeploy || a.HeadOid == b.HeadOid)
		}) {
			out = append(out, a)
		}
	}
	return out
}

// HasFileAndImageDeliverables reports whether out already holds both a file and an image artifact.
func HasFileAndImageDeliverables(arts []assistantwire.CriterionArtifact) bool {
	hasFile, hasImage := false, false
	for _, a := range arts {
		hasFile = hasFile || a.Kind == assistantwire.CriterionArtifactKindFile
		hasImage = hasImage || a.Kind == assistantwire.CriterionArtifactKindImage
	}
	return hasFile && hasImage
}

// DoneReportBoundClosing returns the single closing product attributed to a persisted done report
// when exactly one non-dismissed bound agent covers reportAt within [start, end].
func DoneReportBoundClosing(
	start, end, reportAt time.Time,
	detail, text string,
	agents []DeliverableAgentKey,
) ([]assistantwire.TodoClosingProducts, bool) {
	chosen := -1
	for i, a := range agents {
		if a.dismissed || reportAt.Before(start) || reportAt.After(end) || reportAt.Before(a.linkedAt) {
			continue
		}
		if a.released != nil && reportAt.After(*a.released) {
			continue
		}
		if chosen >= 0 {
			return nil, false
		}
		chosen = i
	}
	if chosen < 0 {
		return nil, false
	}
	body := detail
	if body == "" {
		body = text
	}
	if body == "" {
		return nil, false
	}
	a := agents[chosen]
	return []assistantwire.TodoClosingProducts{{
		Text:      body,
		MachineID: wireids.MachineID(a.machine),
		SessionID: wireids.SessionID(a.session),
		Cwd:       a.cwd,
	}}, true
}

func writeKeyU64(w io.Writer, v uint64) {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], v)
	_, _ = w.Write(buf[:])
}

func writeKeyString(w io.Writer, s string) {
	writeKeyU64(w, uint64(len(s)))
	_, _ = io.WriteString(w, s)
}

func writeKeyTime(w io.Writer, t time.Time) {
	if t.IsZero() {
		writeKeyU64(w, 0)
		return
	}
	writeKeyU64(w, 1)
	writeKeyString(w, t.UTC().Format(time.RFC3339Nano))
}

func writeKeyOptTime(w io.Writer, t *time.Time) {
	if t == nil {
		writeKeyU64(w, 0)
		return
	}
	writeKeyU64(w, 1)
	writeKeyTime(w, *t)
}
