package assistant

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

var errRuntimeDeliveryAssociation = errors.New("delivery_pr association failed")

const unobservedExternalWait = 2 * time.Hour

// Match an explicit next actor. A mention such as "the supervisor said to wait for CI" is not a handoff.
var supervisorWaitReason = lazyre.New(`(?i)^(?:` +
	`(?:wait(?:ing)? (?:for|on)|need|needs|ask|asked) (?:the |my |our )?(?:supervisor|task leader)\b|` +
	`(?:the |my |our )?(?:supervisor|task leader) (?:must|needs? to|has to|to)\b|` +
	`(?:等待?|由|需要|请)(?:当前|本任务的)?(?:主管|督办)(?:来|先|启动|开|派|继续|处理|决定|确认|批准|接手|操作|回复)|` + // i18n-ignore: matches Agent input.
	`(?:主管|督办)(?:需要|必须|需|来|将)(?:先|启动|开|派|继续|处理|决定|确认|批准|接手|操作|回复)|` + // i18n-ignore: matches Agent input.
	`(?:監督者|タスクリーダー)(?:の対応待ち|の判断待ち|が対応する必要))`) // i18n-ignore: matches Agent input.

func waitsForSupervisor(t Todo, w *assistantwire.TaskWaitState) bool {
	if w == nil || w.WaitingOn != assistantwire.WaitExternal {
		return false
	}
	if t.Supervision != nil && t.Supervision.Supervisor != "" {
		supervisor := t.Supervision.Supervisor
		if w.Target.Ref == supervisor {
			return true
		}
		if u, err := url.Parse(w.Target.Ref); err == nil {
			path := parkPathSegments(u.EscapedPath())
			for i, segment := range path {
				if (segment == "persona" || segment == "j") && i+1 < len(path) && path[i+1] == supervisor {
					return true
				}
			}
		}
	}
	switch strings.ToLower(w.Target.Ref) {
	case "supervisor", "task leader", "主管", "督办", "監督者", "タスクリーダー": // i18n-ignore: literal Agent report inputs.
		return true
	}
	return supervisorWaitReason.MatchString(w.Reason)
}

// Match a PR's checks tab to the same bound PR. Its checks come from the
// existing forge observer; the hub does not fetch the Agent-supplied URL.
func runtimeWaitPR(ref string) (string, bool) {
	u, err := url.Parse(ref)
	if err != nil || !strings.EqualFold(u.Hostname(), "github.com") || u.User != nil ||
		!strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/checks") {
		return ref, false
	}
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/checks")
	u.RawPath, u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = "", "", "", "", false
	_, link, err := repository.ParseTaskLink(u.String())
	if err != nil || link.Kind != "pull_request" {
		return ref, false
	}
	return link.CanonicalURL, true
}

// Bound PRs and GitHub issues have an existing provider observation path.
func runtimeWaitSource(t Todo, w *assistantwire.TaskWaitState) string {
	ref, _ := runtimeWaitPR(w.Target.Ref)
	for _, u := range polledPRs(t) {
		if sameReplyPR(u, ref) {
			return u
		}
	}
	return githubIssueURL(w.Target.Ref)
}

func (t Todo) hasTaskRuntime() bool { return t.Phase != "" || t.WaitState != nil }

func (st todoStage) hasTaskRuntime() bool { return st.Phase != "" || st.WaitState != nil }

func (st todoStage) applyRuntime(t *Todo) {
	t.Phase, t.WaitState, t.runtimeAt = st.Phase, st.WaitState, st.RuntimeAt
	t.runtimeObservedWait, t.runtimeBlock = st.ObservedWait, st.BlockedReport
	t.mergeTrain = st.MergeTrain
}

func sameTaskWait(a, b *assistantwire.TaskWaitState) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.WaitingOn == b.WaitingOn && a.Target == b.Target && a.Reason == b.Reason && a.Until.Equal(b.Until)
}

func sameTaskRuntime(a, b Todo) bool {
	return a.Phase == b.Phase && a.runtimeObservedWait == b.runtimeObservedWait &&
		a.runtimeAt.Equal(b.runtimeAt) && sameTaskWait(a.WaitState, b.WaitState) && sameRuntimeBlock(a.runtimeBlock, b.runtimeBlock)
}

func taskRuntimeWork(t Todo, lang i18n.Lang) *proto.WorkState {
	switch t.Phase {
	case assistantwire.TaskPhaseDone:
		return &proto.WorkState{Phase: proto.WorkDone, Line: i18n.T(lang, "assistant-agents_triage.done")}
	case assistantwire.TaskPhaseWaiting:
		if w := t.WaitState; w != nil && w.WaitingOn.Valid() {
			on := proto.WaitExternal
			if w.WaitingOn == assistantwire.WaitUser {
				on = "" // supervision owns the decision until it opens a question for the owner
			}
			return &proto.WorkState{Phase: proto.WorkBlocked, On: on, Wait: clip(oneLine(w.Reason), 80), Line: clip(oneLine(w.Reason), 60)}
		}
	}
	return &proto.WorkState{}
}

// readTaskRuntimeReport validates at admission. Stored enums keep unknown values
// readable across a rolling upgrade.
func readTaskRuntimeReport(phase *assistantwire.TaskPhase, wait *assistantwire.TaskWaitState) (assistantwire.TaskPhase, error) {
	var p assistantwire.TaskPhase
	if phase != nil {
		p = *phase
		if !p.Valid() {
			return "", errors.New("phase must be preparing, working, waiting, reviewing or done")
		}
	}
	if wait == nil {
		return p, nil
	}
	if !wait.WaitingOn.Valid() {
		return "", errors.New("wait_state.waiting_on must be user, external, dependency or date")
	}
	if p != "" && p != assistantwire.TaskPhaseWaiting {
		return "", errors.New("wait_state requires phase waiting")
	}
	target := &wait.Target
	if target.Kind != "" && !target.Kind.Valid() {
		return "", errors.New("wait_target.kind must be todo, pr, issue, chat, url or time")
	}
	target.Ref = strings.TrimSpace(target.Ref)
	if target.Ref == "" && !wait.Until.IsZero() {
		target.Kind, target.Ref = assistantwire.WaitTargetTime, wait.Until.UTC().Format(time.RFC3339Nano)
	}
	wait.Reason = strings.TrimSpace(wait.Reason)
	if target.Ref == "" || len(target.Ref) > 600 || wait.Reason == "" || len(wait.Reason) > 600 {
		return "", errors.New("wait_target.ref and wait_state.reason are required and can hold up to 600 bytes")
	}
	target.Summary = clip(oneLine(target.Summary), 200)
	wait.Until = wait.Until.UTC()
	return assistantwire.TaskPhaseWaiting, nil
}

func (s *Service) recordTaskRuntimeReport(ctx context.Context, t Todo, machine, session, kind string,
	phase assistantwire.TaskPhase, wait *assistantwire.TaskWaitState, deliveryPR string, block *taskRuntimeBlock, at time.Time) error {
	if phase == assistantwire.TaskPhaseWaiting && wait != nil && wait.WaitingOn == assistantwire.WaitExternal &&
		wait.Until.IsZero() && !waitsForSupervisor(t, wait) {
		source := runtimeWaitSource(t, wait)
		if source == "" && ciPRURL.MatchString(wait.Target.Ref) && sameReplyPR(deliveryPR, wait.Target.Ref) {
			source = wait.Target.Ref
		}
		// A local deployment wait is observed too: the serving-commit observer wakes it (report_wait_deployment.go).
		if !ciPRURL.MatchString(source) && githubIssueURL(source) == "" && runtimeDeploymentWait(wait) == nil {
			return errors.New("external wait requires an explicit until recheck time or a blocked report with a command watch")
		}
	}
	if phase == "" && deliveryPR == "" && block == nil && t.hasTaskRuntime() {
		return nil // reports omitting runtime fields leave the last explicit state in place
	}
	brief, _ := s.committedBriefOfTodo(t.ID)
	var initial assistantwire.TaskPhase
	if phase == "" {
		if deliveryPR != "" || brief.WorkModeNow.Valid() {
			switch kind {
			case upReportProgress, upReportQuestion:
				initial = assistantwire.TaskPhaseWorking
			case upReportBlocked:
				initial = assistantwire.TaskPhaseWorking
			case upReportDone:
				initial = assistantwire.TaskPhaseDone
			}
		}
		if initial == "" && block == nil {
			return nil
		}
	}
	var pr string
	if deliveryPR != "" {
		var err error
		pr, err = s.reportedRuntimeDeliveryPR(ctx, t, machine, session, deliveryPR)
		if err != nil {
			return err
		}
	}
	excluded, err := s.stagePRExclusions(ctx, t.ID)
	if err != nil {
		return err
	}
	changed, err := s.updateTaskRuntime(ctx, t.ID, func(current Todo, st *todoStage) (bool, error) {
		if linked := taskRepositoryAgentLinkedAt(t, machine, session); linked.IsZero() ||
			!taskRepositoryAgentLinkedAt(current, machine, session).Equal(linked) ||
			current.ReopenedAt != nil && at.Before(*current.ReopenedAt) || at.Before(st.RuntimeAt) {
			return false, errors.New("the task changed while recording the report")
		}
		wasStructured := st.hasTaskRuntime()
		if block != nil || phase != "" {
			if old := st.BlockedReport; block != nil && old != nil && block.sameWait(*old) {
				block.Since = old.Since
				if !block.Due.IsZero() && !old.Due.IsZero() && (wait == nil || wait.Until.IsZero()) {
					block.Due = old.Due
				}
			}
			st.BlockedReport = block
		}
		if phase != "" || !wasStructured && initial != "" {
			p := phase
			if p == "" {
				p = initial
			}
			if block != nil && block.Recheck && wait != nil && wait.Until.IsZero() {
				wait.Until = block.Due
			}
			if wait != nil && wait.WaitingOn == assistantwire.WaitExternal && wait.Until.IsZero() && runtimeWaitSource(current, wait) == "" && runtimeDeploymentWait(wait) == nil && !sameReplyPR(pr, wait.Target.Ref) {
				wait.Until = at.Add(unobservedExternalWait).UTC()
				if old := st.WaitState; old != nil && old.WaitingOn == wait.WaitingOn && old.Target.Ref == wait.Target.Ref {
					if !old.Until.IsZero() {
						wait.Until = old.Until
					} else if !st.RuntimeAt.IsZero() {
						wait.Until = st.RuntimeAt.Add(unobservedExternalWait).UTC()
					}
				}
			}
			if p != assistantwire.TaskPhaseWaiting || wait != nil {
				st.WaitState, st.ObservedWait = wait, false
			}
			st.Phase = p
			st.advanceRuntimeStage()
		} else if pr == "" && block == nil {
			return false, nil
		}
		st.RuntimeAt = at.UTC()
		newPR := st.bindPR(pr)
		if newPR || !wasStructured {
			st.refreshRuntimeDelivery(at, brief.CompletionModeNow, excluded)
		}
		return true, nil
	})
	if err == nil && changed && wait != nil && (wait.WaitingOn == assistantwire.WaitExternal || wait.WaitingOn == assistantwire.WaitDate) {
		s.retryCloseoutBackfill(t.ID)
	}
	return err
}

// An explicit PR can name a stored delivery link or a PR whose ownership is
// independently established by the existing report importer.
func (s *Service) reportedRuntimeDeliveryPR(ctx context.Context, t Todo, machine, session, raw string) (string, error) {
	_, link, err := repository.ParseTaskLink(raw)
	if err != nil || link.Kind != "pull_request" {
		// Extension providers can define custom review paths; accept them when
		// already saved on this to-do as a pull_request link.
		if repository.CheckLinkInput(repository.LinkInput{URL: raw}) == nil {
			if rows, ok := s.replyRepositoryBindings(ctx, t.ID); ok {
				for _, row := range rows {
					for _, saved := range row.Links {
						if saved.Kind != "pull_request" || saved.CanonicalURL != raw {
							continue
						}
						role, _ := repository.NormalizeLinkRole(saved.Role)
						switch role {
						case repository.LinkRoleDelivery:
							return saved.CanonicalURL, nil
						case repository.LinkRoleReference:
							return "", fmt.Errorf("%w: delivery_pr is recorded as a reference", errRuntimeDeliveryAssociation)
						}
					}
				}
			}
		}
		return "", fmt.Errorf("%w: delivery_pr must be a full pull request URL", errRuntimeDeliveryAssociation)
	}
	pr := link.CanonicalURL
	rows, ok := s.replyRepositoryBindings(ctx, t.ID)
	if !ok {
		return "", errors.New("task repository links could not be read")
	}
	for _, row := range rows {
		for _, saved := range row.Links {
			if saved.Kind != "pull_request" || !sameReplyPR(saved.CanonicalURL, pr) {
				continue
			}
			role, _ := repository.NormalizeLinkRole(saved.Role)
			switch role {
			case repository.LinkRoleDelivery:
				return saved.CanonicalURL, nil
			case repository.LinkRoleReference:
				return "", fmt.Errorf("%w: delivery_pr is recorded as a reference", errRuntimeDeliveryAssociation)
			}
		}
	}
	if sameReplyPR(t.PRURL, pr) {
		return t.PRURL, nil
	}
	links, err := s.importOwnedTaskRepositoryLinks(ctx, t, machine, session, []string{pr}, pr, "", time.Time{}, nil)
	if err != nil {
		return "", err
	}
	if accepted := taskReplyAcceptedPR(pr, links); accepted.canonical != "" {
		return accepted.canonical, nil
	}
	return "", fmt.Errorf("%w: delivery_pr needs a bound delivery link or proof from the Agent's checkout", errRuntimeDeliveryAssociation)
}

func (st *todoStage) advanceRuntimeStage() {
	var stage string
	switch st.Phase {
	case assistantwire.TaskPhasePreparing:
		stage = "plan"
	case assistantwire.TaskPhaseWorking:
		stage = "develop"
	case assistantwire.TaskPhaseReviewing:
		stage = "review"
	}
	if stageIndex(stage) > stageIndex(st.Stage) {
		st.Stage = stage
	}
}

// runtimePR selects an outstanding delivery before a resolved one. An
// unreadable link stays outstanding until the forge can answer for it.
func (st todoStage) runtimePR(excluded map[string]bool) *TodoPRStatus {
	current := st.PRStatus
	if excluded[normalizePRKey(st.PR)] {
		current = nil
	}
	if p := current; p != nil && p.State == "open" {
		return p
	}
	var merged, closed *TodoPRStatus
	unread := st.PR != "" && current == nil && !excluded[normalizePRKey(st.PR)]
	if p := current; p != nil {
		switch p.State {
		case "merged":
			merged = p
		case "closed":
			closed = p
		default:
			unread = true
		}
	}
	for _, url := range slices.Backward(st.PRs) {
		if url == st.PR || excluded[normalizePRKey(url)] {
			continue
		}
		p := st.EarlierPRStatus[url]
		switch p.State {
		case "open":
			return &p
		case "merged":
			if merged == nil {
				merged = &p
			}
		case "closed":
			if closed == nil {
				closed = &p
			}
		default:
			unread = true
		}
	}
	if unread {
		return nil
	}
	if merged != nil {
		return merged
	}
	return closed
}

func (st todoStage) runtimeDeploy(p *TodoPRStatus) *deployWatch {
	w := st.Deploy
	if w != nil && (p != nil && p.URL == w.PR || p == nil &&
		(st.PR == w.PR && len(st.PRs) == 0 || st.PR == "" && len(st.PRs) == 1 && st.PRs[0] == w.PR)) {
		return w
	}
	return nil
}

func (st *todoStage) refreshRuntimeDelivery(at time.Time, mode assistantwire.CompletionMode, excluded map[string]bool) {
	if st.PR == "" && len(st.PRs) == 0 {
		return
	}
	p := st.runtimePR(excluded)
	w := st.runtimeDeploy(p)
	d := TodoDelivery{State: deliveryPR, At: at.UTC()}
	switch {
	case w != nil && w.State == deployIn:
		d.State = deliveryLive
	case w != nil && (w.State == deployOut || w.State == deployNotIn && w.Merged):
		d.State, d.Unblock = deliveryMerged, unblockAgent
		if mode != assistantwire.CompletionModeLanded {
			d.Gate, d.Unblock = w.Gate, unblockOther
		}
	case p != nil && p.State == "merged":
		d.State, d.Unblock = deliveryMerged, unblockAgent
	}
	if prev := st.Delivery; prev == nil || prev.State != d.State || prev.Gate != d.Gate || prev.Unblock != d.Unblock {
		st.Delivery = &d
	}
}

func prNeedsWork(p TodoPRStatus) bool {
	return p.Draft || p.Conflicts || p.Review == "changes_requested" || p.Checks == "failure" || p.Checks == "failing"
}

// Structured waits for other people, dates and dependencies live independently
// of delivery. Only evidence about the exact observed dependency can clear it.
func (st *todoStage) refreshRuntimeFromProviders(at time.Time, checksReason string, mode assistantwire.CompletionMode, deliveryPending bool, excluded map[string]bool) {
	if !deliveryPending {
		st.refreshRuntimeDelivery(at, mode, excluded)
	} else if st.Delivery == nil || st.Delivery.State != deliveryPR {
		st.Delivery = &TodoDelivery{State: deliveryPR, At: at.UTC()}
	}
	if !st.Phase.Valid() || at.Before(st.RuntimeAt) {
		return
	}
	p := st.runtimePR(excluded)
	w := st.runtimeDeploy(p)
	if wait := st.WaitState; st.ObservedWait && wait != nil && excluded[normalizePRKey(wait.Target.Ref)] {
		st.Phase, st.WaitState, st.ObservedWait = assistantwire.TaskPhaseReviewing, nil, false
	}
	if wait := st.WaitState; wait != nil && !st.ObservedWait {
		if wait.WaitingOn != assistantwire.WaitExternal || wait.Target.Kind != assistantwire.WaitTargetPR || excluded[normalizePRKey(wait.Target.Ref)] {
			return
		}
		fact := st.PRStatus
		if fact == nil || !sameReplyPR(fact.URL, wait.Target.Ref) {
			fact = nil
			for url, earlier := range st.EarlierPRStatus {
				if sameReplyPR(url, wait.Target.Ref) {
					fact = &earlier
					break
				}
			}
		}
		if fact == nil || fact.State == "open" && !prNeedsWork(*fact) &&
			(w == nil || w.State != deployIn || !sameReplyPR(w.PR, fact.URL)) {
			return
		}
		if p == nil {
			p = fact
		}
	}
	var reason, url string
	switch {
	case p != nil && (p.State == "closed" || p.State == "open" && prNeedsWork(*p)):
		st.Phase = assistantwire.TaskPhaseWorking
	case p != nil && p.State == "open" && p.Checks == "pending":
		st.Phase, url, reason = assistantwire.TaskPhaseWaiting, p.URL, checksReason
	case w != nil && w.State == deployIn:
		st.Phase = assistantwire.TaskPhaseReviewing
	case w != nil && (w.State == deployOut || w.State == deployNotIn && w.Merged):
		st.Phase = assistantwire.TaskPhaseReviewing
		if mode != assistantwire.CompletionModeLanded {
			st.Phase, url, reason = assistantwire.TaskPhaseWaiting, w.PR, w.Gate
		}
	case w != nil && w.State == deployUnmerged && p == nil:
		st.Phase = assistantwire.TaskPhaseWorking
	case p == nil:
		return // no usable observation
	default:
		st.Phase = assistantwire.TaskPhaseReviewing
	}
	st.WaitState, st.ObservedWait = nil, url != ""
	if url != "" {
		st.WaitState = &assistantwire.TaskWaitState{
			WaitingOn: assistantwire.WaitExternal,
			Target:    assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetPR, Ref: url},
			Reason:    reason,
		}
	}
}

func (s *Service) taskRuntimeWorking(ctx context.Context, t Todo, at time.Time) {
	if !t.hasTaskRuntime() && t.runtimeBlock == nil {
		return
	}
	if _, err := s.updateTaskRuntime(ctx, t.ID, func(_ Todo, st *todoStage) (bool, error) {
		if at.Before(st.RuntimeAt) || !st.Phase.Valid() && st.BlockedReport == nil {
			return false, nil
		}
		st.BlockedReport = nil
		st.WaitState, st.ObservedWait, st.RuntimeAt = nil, false, at.UTC()
		if st.Phase.Valid() {
			st.Phase = assistantwire.TaskPhaseWorking
		}
		st.advanceRuntimeStage()
		return true, nil
	}); err != nil {
		s.logf("task %s: runtime start: %v", t.ID, err)
	}
}

// updateTaskRuntime serializes runtime, delivery and PR changes through the
// stage ledger. Failed writes leave both the published task and its saved row intact.
func (s *Service) updateTaskRuntime(ctx context.Context, id string, update func(Todo, *todoStage) (bool, error)) (bool, error) {
	b := &s.reports
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	current, ok := s.todoNow(id)
	if !ok || current.DoneAt != nil {
		return false, errors.New("task is no longer open")
	}
	b.mu.Lock()
	if !s.loadStagesLocked(ctx) {
		b.mu.Unlock()
		return false, errors.New("task stages could not be read")
	}
	st := b.stages[id]
	changed, err := update(current, &st)
	if changed && err == nil {
		err = s.keepTodoStageLocked(ctx, id, st)
	}
	b.mu.Unlock()
	if err != nil || !changed {
		return false, err
	}
	s.publishRuntimeStage(id, st)
	s.todosChanged(ctx)
	return true, nil
}

func (s *Service) keepTodoStageLocked(ctx context.Context, id string, st todoStage) error {
	return s.keepTodoStageWithClaimLocked(ctx, id, st, nil)
}

func (s *Service) keepTodoStageWithClaimLocked(ctx context.Context, id string, st todoStage, claim *prStatusClaim) error {
	next := maps.Clone(s.reports.stages)
	next[id] = st
	if store := s.store(); store != nil {
		var err error
		if claim == nil {
			err = store.PutSetting(ctx, reportStagesKey, next)
		} else {
			err = putPRStatusClaim(ctx, store, *claim, next)
		}
		if err != nil {
			return fmt.Errorf("save task stage: %w", err)
		}
	}
	s.reports.stages = next
	return nil
}

func (s *Service) publishRuntimeStage(id string, st todoStage) {
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	if t := s.todos.todos[id]; t != nil {
		s.todos.indexTodoLocked(t, false)
		st.applyRuntime(t)
		t.Stage, t.StageKind, t.Delivery = st.Stage, st.Kind, st.Delivery
		t.PRURL, t.PRs, t.PRStatus, t.OtherPRs = st.PR, st.PRs, st.PRStatus, st.otherPRFacts()
		s.todos.indexTodoLocked(t, true)
	}
}

// waitReportedInTurn distinguishes retrospective start repair from actual new work.
// The node's prompt timestamp binds the persisted declaration to the current turn,
// including reports made through the scoped CLI rather than an MCP transcript tool.
func (t Todo) waitReportedInTurn(items []proto.Item) bool {
	if t.Phase != assistantwire.TaskPhaseWaiting || t.WaitState == nil || t.runtimeAt.IsZero() {
		return false
	}
	_, last := splitLastTurn(items)
	for _, it := range last {
		if it.Kind == proto.KindText && it.Role == "user" && !it.Queued && strings.TrimSpace(it.Text) != "" {
			if !it.TS.IsZero() {
				return !t.runtimeAt.Before(it.TS)
			}
			break
		}
	}
	// Older transcripts may lack timestamps. Require this turn's explicit closeout
	// to reaffirm the same wait; a prior turn's declaration alone is insufficient.
	reply := taskReplyItem(last)
	if reply.FullSize > 0 {
		return false
	}
	c, _, ok := closeout.ParseForWait(turnReplyText(reply.Text, reply.FullSize > 0))
	return ok && c.Waiting != "" && clip(oneLine(c.Waiting), 600) == t.WaitState.Reason
}
