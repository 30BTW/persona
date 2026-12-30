package stages

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The kind of work a task's stage strip follows (#3380, #11590, docs/assistant/todos.md "Data model"): code is a change
// on its way to production, drawn as the six steps (plan → develop → review → merge → deploy → verified); general is
// anything else (research, a verification, an errand), whose status already says how it goes, so no strip is drawn.
// Evidence outranks words, and a doubt reads general: a strip drawn for work that changes no code stays on Develop for
// good, while a code task read as general only goes without a strip until its change shows up.

// KindEvidence is what tells a task's kind besides its stage: the brief's work mode, goal and criteria, and whether a
// repository is bound to it. The zero value is a task without a brief.
type KindEvidence struct {
	mode     assistantwire.WorkMode
	goal     string
	criteria []string
	bound    bool
	unread   bool
}

// Restage tells told a kind that changed. evidence is read before the stages are looked at. It
// updates the stage kind from the current work mode and delivery evidence. mark supplies a start's
// read-only flag or a reply's change artifact. A repository binding gives execute work a code stage before it
// produces an artifact. Actual code delivery evidence also gives research or coordination work a stage.
func (b *Book) Restage(ctx context.Context, id string, mark Mark, evidence func() KindEvidence, told func(TodoStage)) {
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	brief := evidence()
	b.mu.Lock()
	if !b.loadLocked(ctx) {
		b.mu.Unlock()
		b.host.Logf("task %s: stage kind not kept: the stages could not be read", id)
		return
	}
	was := b.stages[id]
	cur := was
	if mark.apply != nil {
		mark.apply(&cur)
	}
	changedCode := cur.PR != "" || cur.Change
	switch {
	case changedCode, brief.bound:
		cur.Kind = "code"
	case brief.mode == "":
		cur.Kind = taskapp.TaskStageKind(cur.Readonly, brief.goal, brief.criteria, false)
	case !brief.unread:
		cur.Kind = "general"
	}
	if cur.Kind == was.Kind && cur.Readonly == was.Readonly && cur.ReadonlyOrigin == was.ReadonlyOrigin &&
		cur.ReadonlyAt.Equal(was.ReadonlyAt) && slices.Equal(cur.NoReportChannelSessions, was.NoReportChannelSessions) &&
		slices.Equal(cur.VerifiedReportChannelSessions, was.VerifiedReportChannelSessions) && cur.Change == was.Change {
		b.mu.Unlock()
		return
	}
	b.stages[id] = cur
	if err := b.save(ctx, id, b.stages, nil); err != nil {
		b.host.Logf("task %s: stage kind: %v", id, err)
	}
	b.mu.Unlock()
	if cur.Kind == was.Kind {
		return
	}
	told(cur.Clone())
}

// StripDone: the task's work ended where its strip stands, with nothing left to deploy (#11590): it was closed as done
// (not cancelled, not a failed start), its strip is drawn (not general) and short of deploy, and nothing waits to ship:
// no delivery held at a PR, a merge or a switch, and with a PR only a delivery that says nothing ships. The apps end
// the strip with Done after the steps it went through. Work that went out keeps Deploy, or Verified once checked
// (#3240): acceptance alone is no check of a deployment.
func StripDone(closedAsDone bool, stage, kind, pr string, delivery *TodoDelivery) bool {
	at := projection.StageIndex(stage)
	if !closedAsDone || kind == "general" || at < 0 || at >= projection.StageIndex("deploy") {
		return false
	}
	if delivery.Held() {
		return false
	}
	return pr == "" || delivery != nil && delivery.State == DeliveryNone
}
