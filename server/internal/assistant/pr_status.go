package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deliveryverify"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/prfacts"
	"github.com/nwverse/persona/server/internal/assistant/prwait"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
)

type prStatusForge interface {
	PRStatus(context.Context, string, int) (stages.TodoPRStatus, error)
}

// prFeedback is an observation for the routing pass. It stays out of persisted PR status and park evidence.
type prFeedback struct {
	pullPath      string
	commentsPath  string
	author        string
	viewer        string
	viewerChecked bool
	reviews       []prFeedbackItem
}

type githubPRFeedbackPost struct {
	ID                int64  `json:"id"`
	Body              string `json:"body"`
	HTMLURL           string `json:"html_url"`
	AuthorAssociation string `json:"author_association"`
	User              struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
}

type githubPRReview struct {
	githubPRFeedbackPost
	State       string    `json:"state"`
	CommitID    string    `json:"commit_id"`
	SubmittedAt time.Time `json:"submitted_at"`
}

type githubPRIssueComment struct {
	githubPRFeedbackPost
	CreatedAt time.Time `json:"created_at"`
}

type githubPRInlineComment struct {
	ID           int64  `json:"id"`
	Body         string `json:"body"`
	Path         string `json:"path"`
	Line         int    `json:"line"`
	OriginalLine int    `json:"original_line"`
}

func (g githubForge) prViewer(ctx context.Context) string {
	var viewer struct {
		Login string `json:"login"`
	}
	if err := g.get(ctx, "/user", &viewer); err != nil {
		return ""
	}
	return strings.TrimSpace(viewer.Login)
}

func readPRPages[T any](ctx context.Context, g githubForge, path string) ([]T, error) {
	return prfacts.ReadPages[T](ctx, g.get, path)
}

func (g githubForge) prReviewComments(ctx context.Context, path string, reviewID int64) ([]githubPRInlineComment, error) {
	return readPRPages[githubPRInlineComment](ctx, g, fmt.Sprintf("%s/reviews/%d/comments", path, reviewID))
}

func (g githubForge) checkPRFeedbackSource(ctx context.Context, path, head string) error {
	var pr struct {
		State string `json:"state"`
		Head  struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := g.get(ctx, path, &pr); err != nil {
		return err
	}
	if pr.State != "open" || head != "" && pr.Head.SHA != head {
		return fmt.Errorf("PR changed while reading feedback")
	}
	return nil
}

func (g githubForge) PRStatus(ctx context.Context, repo string, number int) (stages.TodoPRStatus, error) {
	return g.readPRStatus(ctx, repo, number, nil)
}

func (g githubForge) readPRStatus(ctx context.Context, repo string, number int, feedback *prFeedback) (stages.TodoPRStatus, error) {
	got, fb, branch, err := prfacts.ReadTaskPR(ctx, g.get, repo, number, feedback != nil)
	if err != nil {
		return stages.TodoPRStatus{}, err
	}
	sr, ar, fc := got.SubmittedReview(), got.ActionableReview(), got.FailingCheck()
	out := stages.TodoPRStatus{
		Title: got.Title(), HeadOID: got.HeadOID(), BaseOID: got.BaseOID(),
		Mergeable: got.Mergeable(), State: got.State(), Draft: got.Draft(), Own: got.Own(),
		Review: got.Review(), ChangesRequestedAt: got.ChangesRequestedAt(), MergedAt: got.MergedAt(),
		Checks: got.Checks(), Conflicts: got.Conflicts(),
		TerminalAt: got.TerminalAt(), MergeProof: got.MergeProof(), CurrentHeadReviewed: got.CurrentHeadReviewed(),
		SubmittedReview:  stages.PrSubmittedReview{ID: sr.ID(), SubmittedAt: sr.SubmittedAt(), State: sr.State()},
		ActionableReview: stages.PrActionableReview{ID: ar.ID(), Author: ar.Author(), State: ar.State(), Body: ar.Body(), URL: ar.URL(), SubmittedAt: ar.SubmittedAt()},
		FailingCheck:     stages.PrFailingCheck{Branch: branch, ID: fc.ID(), Name: fc.Name(), Conclusion: fc.Conclusion(), URL: fc.URL(), Summary: fc.Summary(), Count: fc.Count(), Digest: fc.Digest()},
	}
	if feedback != nil && fb.PullPath() != "" {
		res := prFeedback{
			pullPath: fb.PullPath(), commentsPath: fb.CommentsPath(),
			author: fb.Author(), viewer: fb.Viewer(), viewerChecked: fb.ViewerChecked(),
		}
		for _, r := range fb.Reviews() {
			post := githubPRFeedbackPost{ID: r.ID(), Body: r.Body(), HTMLURL: r.HTMLURL(), AuthorAssociation: r.AuthorAssociation()}
			post.User.Login, post.User.Type = r.UserLogin(), r.UserType()
			res.reviews = append(res.reviews, prFeedbackItem{githubPRFeedbackPost: post, at: r.At(), commitID: r.CommitID()})
		}
		*feedback = res
	}
	return out, nil
}

// prsPolled bounds the earlier PRs per task, including the rotating slot.
const prsPolled = 4

// polledPRs retains the current PR and bounded earlier sample (#7935), then includes a typed wait's source if needed.
// A bound source outside that sample adds at most one read, never displacing another open or unknown PR.
func polledPRs(t Todo) []string {
	return polledPRsExcept(t, nil)
}

func todoParking(t Todo) *TaskReview {
	if t.Supervision == nil {
		return nil
	}
	return t.Supervision.parking()
}

func polledPRsExcept(t Todo, excluded map[string]bool) []string {
	return observedPRsExcept(t, excluded, 0)
}

// Criterion-only reference PRs are updated by Inbox events, outside this delivery sample.
func observedPRsExcept(t Todo, excluded map[string]bool, round uint64) []string {
	var out []string
	if t.PRURL != "" && !excluded[taskapp.NormalizePRURL(t.PRURL)] {
		out = append(out, t.PRURL)
	}
	known := map[string]stages.TodoPRStatus{}
	for _, f := range t.OtherPRs {
		known[f.URL] = f
	}
	earlier := prfacts.PollHistory(t.PRs, prsPolled, round, func(u string) bool {
		if u == t.PRURL || excluded[taskapp.NormalizePRURL(u)] || !ciPRURL.MatchString(u) && !otherReviewCandidate(u) {
			return false
		}
		if f, ok := known[u]; ok && (f.State == "merged" || f.State == "closed") {
			// A reopened concern gets one fresh look at its previous generation's terminal PRs.
			return t.isConcern() && t.ReopenedAt != nil && f.CheckedAt.Before(*t.ReopenedAt)
		}
		return true
	})
	out = append(out, earlier...)
	if r := todoParking(t); r != nil && r.Evidence != nil {
		for i := len(t.PRs) - 1; i >= 0; i-- {
			u := t.PRs[i]
			if excluded[taskapp.NormalizePRURL(u)] || slices.Contains(out, u) || !parkWaitsOnPR(r, u) {
				continue
			}
			if f, ok := known[u]; !ok || f.State != "merged" && f.State != "closed" || f.CheckedAt.Before(r.At) {
				out = append(out, u)
			}
			break
		}
		if u := externalParkPRURL(r); u != "" && !slices.ContainsFunc(out, func(known string) bool {
			return triageNormalizePRURL(known) == u
		}) {
			out = append(out, u)
		}
	}
	return out
}

// prFacts are t's last observed facts for PR url: its current PR's, or an earlier one's.
func prFacts(t Todo, url string) *stages.TodoPRStatus {
	if url == t.PRURL {
		if t.PRStatus != nil && t.PRStatus.URL == url {
			return t.PRStatus
		}
		return nil
	}
	for i := range t.OtherPRs {
		if t.OtherPRs[i].URL == url {
			return &t.OtherPRs[i]
		}
	}
	return nil
}

// The existing minute deploy pass owns polling. Reads never block a task list or
// snapshot, and failures leave the last observation to expire rather than invent success.
// A review request on another host is polled through its code host (code_host.go) for any facts the host supplies.
func (s *Service) sweepPRStatuses(ctx context.Context, now time.Time) {
	s.resetFailedPRSeenOnAuthRecovery(ctx)
	f, github := s.forge().(prStatusForge)
	if s.ensureTodosLoaded(ctx) != nil {
		return
	}
	s.followLinkedDeliveryPRs(ctx, now) // delivery PRs only in repository links (#14049)
	s.todos.mu.RLock()
	var tasks []Todo
	for _, t := range s.todos.todos {
		if isAskTodo(t.ID) {
			continue
		}
		if t.DoneAt == nil && (t.PRURL != "" || len(t.PRs) > 0 || externalParkPRURL(todoParking(*t)) != "") ||
			t.DoneAt != nil && prsStillFollowed(*t, now) && (t.PRURL != "" || len(t.PRs) > 0) {
			tasks = append(tasks, copyTodoLocked(t))
		}
	}
	s.todos.mu.RUnlock()
	// Rotate once per recheck window, even if the previous read failed.
	round := uint64(now.Unix()) / uint64(deployRecheck/time.Second)
	for _, t := range tasks {
		if t.Cancelled() {
			continue
		}
		if t.DoneAt != nil {
			s.finalPRLook(ctx, f, github, t, now)
			if ctx.Err() != nil {
				return
			}
			continue
		}
		excluded, err := s.stagePRExclusions(ctx, t.ID)
		if err != nil {
			s.logf("task %s: read repository links for PR status: %v", t.ID, err)
			continue
		}
		held := todoParking(t)
		source := externalParkPRURL(held)
		prCtx := s.withTaskRepoMachine(ctx, t.ID)
		for _, url := range observedPRsExcept(t, excluded, round) {
			m := ciPRURL.FindStringSubmatch(url)
			if m != nil && !github {
				continue
			}
			var checkedAt time.Time
			bound := source != "" && source == triageNormalizePRURL(url)
			if bound {
				if held.ExternalPR != nil {
					checkedAt = held.ExternalPR.CheckedAt
				}
			} else if old := prFacts(t, url); old != nil {
				checkedAt = old.CheckedAt
			}
			if !checkedAt.IsZero() && now.Sub(checkedAt) < deployRecheck {
				continue
			}
			if ctx.Err() != nil {
				return
			}
			var other codeHost
			if m == nil {
				if !otherReviewCandidate(url) {
					continue
				}
				if other, _ = s.codeHostFor(prCtx, url); other == nil {
					continue
				}
			}
			key := t.ID
			if url != t.PRURL {
				key = t.ID + "|" + url
			}
			p := &s.deploy
			p.mu.Lock()
			last := p.seen[key]
			if last.statusPR == url && now.Sub(last.statusAt) < deployRecheck {
				p.mu.Unlock()
				continue
			}
			if p.seen == nil || len(p.seen) > 2000 {
				p.seen = map[string]prSeen{}
			}
			last.statusPR, last.statusAt = url, now
			p.seen[key] = last // failures are attempts too, not fresh evidence
			p.mu.Unlock()
			var status stages.TodoPRStatus
			var feedback prFeedback
			g, canReadFeedback := f.(githubForge)
			var err error
			if other != nil {
				status, err = otherPRStatus(prCtx, other, url)
			} else {
				number, _ := strconv.Atoi(m[2])
				if canReadFeedback && url == t.PRURL && !excluded[taskapp.NormalizePRURL(url)] && s.prEventsRouteToAgentOn(ctx) {
					status, err = g.readPRStatus(ctx, m[1], number, &feedback)
				} else {
					status, err = f.PRStatus(ctx, m[1], number)
				}
			}
			if err != nil {
				s.logf("task %s: PR status: %v", t.ID, err)
				continue
			}
			observedAt := now.UTC()
			// The pass may have started before this captured wait. Its source request cannot predate that wait.
			if held != nil && held.Evidence != nil && (parkWaitsOnPR(held, url) || bound) && observedAt.Before(held.At) {
				observedAt = held.At
			}
			status.URL, status.CheckedAt = url, observedAt
			s.observeCriterionPR(ctx, t.ID, status)
			if err := s.applyPRStatus(ctx, t, status); err != nil {
				s.logf("task %s: keep PR status: %v", t.ID, err)
				continue
			}
			if report := todoDeliveryVerification(t); deliveryverify.HasPRReadFailure(report) || deliveryverify.HasMissingGate(report) {
				if cur, ok := s.todoNow(t.ID); ok && cur.DoneAt == nil && cur.Supervision != nil {
					reviewDeliveryEvidence(ctx, s, cur, true)
				}
			}
			if feedback.pullPath != "" {
				if err := s.routePRFeedback(ctx, t.ID, status, g, feedback); err != nil {
					s.logf("task %s: route PR feedback: %v", t.ID, err)
				}
			}
		}
	}
}

// mergedPRsSince counts unique merged PRs across open and closed to-dos whose merged_at lies in (since, now].
func (s *Service) mergedPRsSince(since, now time.Time) int {
	var records []prfacts.MergedRecord
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil {
			continue
		}
		if t.PRStatus != nil {
			records = append(records, prfacts.NewMergedRecord(t.PRStatus.URL, t.PRStatus.State, t.PRStatus.MergedAt))
		}
		for _, p := range t.OtherPRs {
			records = append(records, prfacts.NewMergedRecord(p.URL, p.State, p.MergedAt))
		}
	}
	s.todos.mu.RUnlock()
	return prfacts.CountMergedSince(records, since, now, triageNormalizePRURL)
}

const prFinalLookWindow = prfacts.FinalLookWindow

func prsStillFollowed(t Todo, now time.Time) bool {
	return prfacts.StillFollowed(t.DoneAt, t.Cancelled(), now)
}

// finalPRLook reads closed task t's own non-terminal PRs once more for saved facts alone (no review feedback, park, or claim).
func (s *Service) finalPRLook(ctx context.Context, f prStatusForge, github bool, t Todo, now time.Time) {
	excluded, err := s.stagePRExclusions(ctx, t.ID)
	if err != nil {
		s.logf("task %s: read repository links for PR status: %v", t.ID, err)
		return
	}
	skip := make(map[string]bool, len(excluded)+1+len(t.PRs))
	for k, v := range excluded {
		skip[k] = v
	}
	for _, u := range append([]string{t.PRURL}, t.PRs...) {
		if old := prFacts(t, u); old != nil && (old.State == "merged" || old.State == "closed" || !old.CheckedAt.Before(*t.DoneAt)) {
			skip[taskapp.NormalizePRURL(u)] = true
		}
	}
	prCtx := s.withTaskRepoMachine(ctx, t.ID)
	for _, url := range polledPRsExcept(t, skip) {
		if url != t.PRURL && !slices.Contains(t.PRs, url) {
			continue
		}
		m := ciPRURL.FindStringSubmatch(url)
		if m != nil && !github {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		var other codeHost
		if m == nil {
			if !otherReviewCandidate(url) {
				continue
			}
			if other, _ = s.codeHostFor(prCtx, url); other == nil {
				continue
			}
		}
		key := t.ID + "|closed|" + url
		p := &s.deploy
		p.mu.Lock()
		if last := p.seen[key]; last.statusPR == url && now.Sub(last.statusAt) < deployRecheck {
			p.mu.Unlock()
			continue
		}
		if p.seen == nil || len(p.seen) > 2000 {
			p.seen = map[string]prSeen{}
		}
		p.seen[key] = prSeen{statusPR: url, statusAt: now}
		p.mu.Unlock()
		var status stages.TodoPRStatus
		if other != nil {
			status, err = otherPRStatus(prCtx, other, url)
		} else {
			number, _ := strconv.Atoi(m[2])
			status, err = f.PRStatus(ctx, m[1], number)
		}
		if err != nil {
			s.logf("task %s: PR status after close: %v", t.ID, err)
			continue
		}
		status.URL, status.CheckedAt = url, now.UTC()
		if err := s.applyPRStatus(ctx, t, status); err != nil {
			s.logf("task %s: keep PR status after close: %v", t.ID, err)
		}
	}
}

// keepClosedTodoPRFacts persists only observed PR facts for closed task t without claims, signals, or state changes.
func (s *Service) keepClosedTodoPRFacts(ctx context.Context, t Todo, status stages.TodoPRStatus) error {
	if excluded, err := s.stagePRExclusions(ctx, t.ID); err != nil || excluded[taskapp.NormalizePRURL(status.URL)] {
		return nil
	}
	return s.stages().ObserveClosed(ctx, t.ID, status, func(st stages.TodoStage) {
		s.publishRuntimeStage(t.ID, st)
		s.todosChanged(ctx)
	})
}

// stagePRExclusions lets saved link roles and removal receipts override old stage records when applying or routing PR facts.
func (s *Service) stagePRExclusions(ctx context.Context, todoID string) (map[string]bool, error) {
	bound, err := s.todoRepositoryBindings(ctx, todoID)
	if err != nil {
		return nil, err
	}
	return s.prExclusions(ctx, todoID, bound)
}

// stagePRDelivers says task id delivers the PR at url: its stage follows it and its roles read and do not exclude it.
func (s *Service) stagePRDelivers(ctx context.Context, id, url string) bool {
	delivers, _ := s.stageDelivery(ctx, id, url)
	return delivers
}
func (s *Service) stageDelivery(ctx context.Context, id, url string) (bool, error) {
	excluded, err := s.stagePRExclusions(ctx, id)
	return err == nil && !excluded[taskapp.NormalizePRURL(url)] && s.stages().Follows(id, url), err
}

func prConflictSignal(todoID, url, head string) superviseSignal {
	return superviseSignal{Todo: todoID, Kind: sigPRConflict, PRURL: url, Key: url + "@" + head,
		Detail: fmt.Sprintf("PR %s at head %s is open and has merge conflicts.", url, head)}
}

func (s *Service) applyExternalParkOnlyPRStatus(ctx context.Context, current Todo, held *TaskReview, status stages.TodoPRStatus) error {
	if !externalParkAcceptsStatus(current, held, status) {
		return nil
	}
	claim := s.newPRStatusClaim(current, status, held)
	claim.ExternalOnly = true
	st := s.store()
	if st == nil {
		return s.applyPRStatusClaim(ctx, claim)
	}
	if err := s.tasks.judging.Gated(st).PutSetting(ctx, claim.key(), claim); err != nil {
		return err
	}
	return s.completePRStatusClaim(ctx, claim.key())
}

func (s *Service) applyPRStatus(ctx context.Context, t Todo, status stages.TodoPRStatus) error {
	s.observeWorkspaceMerge(ctx, t.ID, status)
	// The wait belongs to the snapshot taken before the forge request, not a park created while it was in flight.
	held := todoParking(t)
	status.Title = repository.ObservedLinkTitle(status.Title)
	externalSource := externalParkPRURL(held)
	isExternalParkPR := externalSource != "" && externalSource == triageNormalizePRURL(status.URL)
	terminalState := strings.EqualFold(status.State, "merged") || strings.EqualFold(status.State, "closed")
	reconcileTerminalBlockers := func() {
		if _, err := s.reconcileTodoBlockersForPR(ctx, status); err != nil {
			s.logf("task %s: reconcile blockers for PR %s: %v", t.ID, status.URL, err)
		}
	}
	current, ok := s.todoNow(t.ID)
	if !ok || current.DoneAt != nil {
		var err error
		if ok {
			err = s.keepClosedTodoPRFacts(ctx, current, status)
		}
		if terminalState {
			reconcileTerminalBlockers()
		}
		return err
	}
	in, roleErr := s.runtimeInputs(ctx, current.ID)
	if in.Excludes(status.URL) || roleErr != nil && isExternalParkPR ||
		current.PRURL != status.URL && !slices.Contains(current.PRs, status.URL) {
		if isExternalParkPR {
			if err := s.applyExternalParkOnlyPRStatus(ctx, current, held, status); err != nil {
				return err
			}
		}
		if terminalState {
			reconcileTerminalBlockers()
		}
		return nil
	}
	t = current
	claim := s.newPRStatusClaim(t, status, held)
	// Save the forwarding plan with the observation, before Inbox can archive it.
	claim.InboxCI = status.Own && status.Checks == "failure" && s.inboxTodoForwardOn(ctx)
	settle := &in
	if roleErr != nil {
		settle = nil
	}
	// The ledger checks the stage's PRs first: an observation of a PR an Agent reply replaced while the request was in
	// flight changes nothing, neither the facts nor the supervision.
	st, seen, err := s.stages().ObservePR(ctx, t.ID, status, settle, func(status stages.TodoPRStatus, previous *stages.TodoPRStatus) (map[string]any, error) {
		claim.Status, claim.Previous = status, previous
		// A legacy PR-stage hold may first be observed when its source is already terminal.
		claim.LegacyHold = previous == nil && (t.Delivery != nil && t.Delivery.State == stages.DeliveryPR ||
			t.Stage == "review" || t.Stage == "merge" && len(t.PRs) > 0)
		return s.prStatusClaimSettings(claim)
	}, func(st stages.TodoStage, seen stages.Observed) {
		s.publishRuntimeStage(t.ID, st)
		if seen.Settled() {
			s.todosChanged(ctx)
			return
		}
		// Keep title writes in observation order, even if two polls for the same PR finish together.
		if db, ok := s.store().(todoPRLinkTitleStore); ok && roleErr == nil && status.Title != "" {
			if err := db.SetTodoPRLinkTitle(ctx, t.ID, triageNormalizePRURL(status.URL), status.Title); err != nil {
				// A link metadata error can retry on the next poll without delaying delivery or supervision.
				s.logf("task %s: save PR link title: %v", t.ID, err)
			}
		}
	})
	if err != nil {
		return err
	}
	switch {
	case seen.Stale():
		return nil // an older response must not replace newer facts or resolve a wait
	case seen.Replaced():
		if isExternalParkPR {
			if err := s.applyExternalParkOnlyPRStatus(ctx, current, held, claim.Status); err != nil {
				return err
			}
		}
		if terminalState {
			reconcileTerminalBlockers()
		}
		return nil // a new Agent reply replaced the PR while the request was in flight
	case seen.Same():
		if seen.Settled() {
			s.syncTaskRuntimeWork(ctx, t.ID, st)
		}
		if s.store() == nil {
			return nil
		}
		return s.completePRStatusClaim(ctx, claim.key()) // preserve the observation's original transition evidence
	}
	if roleErr != nil {
		// The observation can be reused after storage recovers. Role-dependent effects wait for the binding read.
		s.logf("task %s: kept PR observation while repository links are unavailable: %v", t.ID, roleErr)
		return nil
	}
	s.syncTaskRuntimeWork(ctx, t.ID, st)
	s.refreshTodoFreshness(ctx, t.ID)
	if s.store() == nil {
		return s.applyPRStatusClaim(ctx, claim)
	}
	return s.completePRStatusClaim(ctx, claim.key())
}

func (s *Service) applyPRStatusClaim(ctx context.Context, claim prStatusClaim) error {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	t, ok := s.todoNow(claim.TodoID)
	status, held := claim.Status, claim.Held
	terminal := status.State == "merged" || status.State == "closed"
	reconcileTerminalBlockers := func() error {
		_, err := s.reconcileTodoBlockersForPR(ctx, status)
		return err
	}
	if !ok || !taskOpen(t) {
		if terminal {
			return reconcileTerminalBlockers()
		}
		return nil
	}
	isExternalParkPR := externalParkPRURL(held) != "" && externalParkPRURL(held) == triageNormalizePRURL(status.URL)
	bound, err := s.todoRepositoryBindings(ctx, t.ID)
	excluded := repository.ExcludedPRKeys(bound, nil, taskapp.NormalizePRURL)
	if err == nil {
		excluded, err = s.prExclusions(ctx, t.ID, bound)
	}
	if err != nil && !claim.ExternalOnly {
		return err
	}
	if !claim.ExternalOnly {
		f := prFacts(t, status.URL)
		if f == nil || !f.SameRuntimeFacts(status) || !f.FailureEpisodeAt.Equal(status.FailureEpisodeAt) || !s.stages().Follows(t.ID, status.URL) || excluded[taskapp.NormalizePRURL(status.URL)] {
			if terminal {
				return reconcileTerminalBlockers()
			}
			return nil
		}
	}
	// Publish only after the observation's task/link freshness checks. The durable
	// status claim retries ingestion failures instead of losing the event.
	parkedRoute := parkedPREvent(todoParking(t), status) && parkedPREvent(held, status) &&
		todoParking(t).At.Equal(held.At)
	if !claim.ExternalOnly && (!parkedRoute || status.Mergeable) {
		if err := s.publishReviewConflict(ctx, t.ID, status); err != nil {
			return err
		}
	}
	inboxConflict := !parkedRoute && s.inboxTodoForwardOn(ctx) && inboxcontext.ReviewConflictPublishable(status.Own, status.State, status.Conflicts, status.HeadOID, status.BaseOID)
	eventStatus := status
	if prev := claim.Previous; !claim.ExternalOnly && prev != nil && prev.Own && prev.Checks == "failure" && (status.State != "open" || status.HeadOID != prev.HeadOID || status.Checks != "failure") {
		if err := s.leaveInboxFailure(ctx, status); err != nil {
			return err
		}
	}
	if !claim.ExternalOnly && status.Own && status.State == "open" && status.HeadOID != "" && status.Checks == "failure" && inboxlink.FilesCI(status.URL) {
		if err := s.forwardInboxFailure(ctx, t, held, status, claim.Previous, claim.InboxCI || s.inboxTodoForwardOn(ctx)); err != nil {
			return err
		}
		eventStatus.Checks = "" // The Inbox claim owns the handoff, including direct mode.
	}
	if inboxConflict {
		eventStatus.Conflicts = false // Inbox owns this wake; retain the actual observed facts.
	}
	s.discardStalePRFeedback(ctx, t.ID, claim.Previous, status)
	// A recheck that found the same facts, only later, leaves the to-do list and its cached copies as they were (#36284):
	// they show the earlier checked_at until the next change.
	if claim.Previous == nil || !claim.Previous.SameListedFacts(status) {
		defer s.todosChanged(ctx)
	}

	var routes prStatusRoutes
	var wakeErr error
	wake := func(g superviseSignal) {
		if inboxConflict && g.Kind == sigPRConflict {
			return
		}
		var fallback, covers []todoruntime.Key
		switch g.Kind {
		case sigPRConflict:
			fallback = append(fallback, routes.conflictFallback)
		case supervisequeue.SigReview:
			if routes.terminal {
				return
			}
			fallback = append(fallback, routes.terminalFallback)
			fallback = append(fallback, routes.reviewFallback)
			if isExternalParkPR {
				fallback = append(fallback, routes.conflictFallback)
			}
		}
		if status.State == "merged" && (g.Kind == supervisequeue.SigReview || g.Kind == sigNeedsUserExternalInfo) {
			covers = append(covers, wakeDeliveryKey(superviseSignal{Todo: t.ID, Kind: sigPRMerged,
				Key: prMergeSignalKeyFor(status.URL, concernGeneration(t))}))
		}
		wakeErr = errors.Join(wakeErr, s.enqueuePRStatusWake(ctx, g, fallback, covers...))
	}
	if eventStatus.Checks != status.Checks {
		if err := s.tellNeedsUserCI(ctx, t, status, claim.Previous, func(g superviseSignal) error { wake(g); return wakeErr }); err != nil {
			return err
		}
	}
	if claim.ExternalOnly { // a PR the task only waits on: nothing goes to its Agent, the requested event wakes the park
		_, err := s.applyExternalParkPRStatus(ctx, t, held, status, false, false, false, wake)
		return errors.Join(err, wakeErr)
	}

	wasOpen := claim.Previous != nil && claim.Previous.State == "open"
	parkWoke, needsUserMergeHandled := false, false
	if needsUserWakeEligible(t) {
		if claim.NeedsRound == s.needsUserRoundKey(t) {
			needsUserMergeHandled = s.maybeWakeNeedsUserForPR(ctx, t, claim.Previous, status, wake)
		}
	} else {
		if status.State == "open" && status.Draft && status.Own && status.HeadOID != "" && t.Supervision != nil {
			wake(superviseSignal{Todo: t.ID, Kind: sigDraftPR, PRURL: status.URL, Key: status.URL + "@" + status.HeadOID})
		}
		if t.Supervision != nil && (parkedPREvent(held, status) || s.prEventsRouteToAgentOn(ctx)) {
			routes, err = s.routePREvents(ctx, t, stages.TodoStage{PR: t.PRURL, PRs: t.PRs}, held, eventStatus)
			if err != nil {
				return err
			}
		}
		externalParkWoke := false
		if isExternalParkPR {
			var err error
			externalParkWoke, err = s.applyExternalParkPRStatus(ctx, t, held, status, true, routes.conflict || inboxConflict, routes.review, wake)
			if err != nil {
				return err
			}
			if externalParkWoke {
				parkWoke = true
				if refreshed, ok := s.todoNow(t.ID); ok {
					t = refreshed
				}
			}
		}
		if !routes.conflict && !externalParkWoke &&
			status.State == "open" && status.Conflicts && status.HeadOID != "" &&
			t.Supervision != nil && !t.Supervision.externalPRConflictWoke(status.URL, status.HeadOID) {
			wake(prConflictSignal(t.ID, status.URL, status.HeadOID))
		}
		reviewChange := !routes.review && parkReviewChangeRequested(held, status)
		if !isExternalParkPR && !externalParkWoke && held != nil && (terminal && (wasOpen || claim.LegacyHold || held.Evidence != nil) || reviewChange) {
			// Typed waits reconcile terminal facts even after a failed ledger write or a restart. Legacy parks retain
			// their transition/stage gate. A new changes-request review is actionable before other PRs resolve.
			v, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
				p := v.parking()
				if p == nil || !p.At.Equal(held.At) {
					return false
				}
				now, ok := s.todoNow(t.ID)
				if !ok || now.DoneAt != nil || now.PRURL != status.URL && !slices.Contains(now.PRs, status.URL) || !s.stages().Follows(t.ID, status.URL) {
					return false
				}
				f := prFacts(now, status.URL)
				if f == nil || f.State != status.State || f.CheckedAt.Before(status.CheckedAt) {
					return false
				}
				if terminal {
					if !parkPRsResolved(now, p, status.URL, excluded) {
						return false
					}
				} else if f.HeadOID != status.HeadOID || !parkReviewChangeRequested(p, *f) ||
					!f.ChangesRequestedAt.Equal(*status.ChangesRequestedAt) {
					return false
				}
				v.State = reviewPending
				return true
			})
			if err != nil {
				return err
			}
			if !changed {
				// A restart can find the captured park already transitioned by this claim.
				if current, ok := s.todoNow(t.ID); ok && current.Supervision != nil && current.Supervision.State == reviewPending {
					if last := triageLatestReview(current.Supervision); last != nil && last.Verdict == reviewParked && last.At.Equal(held.At) {
						v, changed = *current.Supervision, true
					}
				}
			}
			if changed {
				parkWoke = true
				detail := "PR " + status.State + ": " + status.URL
				if status.State == "closed" {
					if hint := s.closedPRSuccessors(ctx, t, status.URL); hint != "" { // continued or abandoned (#14049)
						detail += ". " + hint
					}
				}
				if reviewChange {
					detail = "PR changes requested: " + status.URL
				}
				wake(superviseSignal{Todo: t.ID, Kind: supervisequeue.SigReview, Key: reviewKey(&v), Detail: detail})
			}
		}
	}
	if terminal && t.PRURL != "" && taskview.StageIndex(t.Stage) < taskview.StageIndex("merge") && len(prerequisiteMergedPRsExcept(t, bound, excluded)) > 0 {
		s.setTaskStageOn(ctx, t.ID, "merge", "", "", false, t.PRURL)
	}
	if terminal {
		parkWoke = parkWoke || routes.terminal
		wakeErr = errors.Join(wakeErr, reconcileTerminalBlockers())
	}
	if strings.EqualFold(status.State, "merged") {
		if !parkWoke && !needsUserMergeHandled {
			wakeErr = errors.Join(wakeErr, s.maybeEmitUnparkedPRMerged(ctx, t.ID, status.URL, held, parkWoke, wasOpen, claim.PreStage))
		}
	} else if status.State == "closed" && !parkWoke && !needsUserMergeHandled {
		// The last open delivery PR closed unmerged after another merged: the delivery is as complete as it gets, which
		// its supervisor hears through the merged one (#14049). This closing is that completion, whether or not the closed
		// PR was ever read open (its earlier reads may have failed); a closing already recorded is not news again.
		if u := s.mergedDeliveryPR(ctx, t.ID); u != "" {
			newlyClosed := claim.Previous == nil || !strings.EqualFold(claim.Previous.State, "closed")
			wakeErr = errors.Join(wakeErr, s.maybeEmitUnparkedPRMerged(ctx, t.ID, u, held, parkWoke, newlyClosed, claim.PreStage))
		}
	}
	if terminal {
		s.drainWorkspaceQueuesForPrereq(ctx, t.ID)
		s.evaluateTodoAfterDependents(ctx, t.ID)
	}
	return wakeErr
}

// parkReviewChangeRequested dates an active current-head review, not the poll, against this typed wait. Ambiguous
// same-second provider times stay parked rather than attributing a possibly pre-park review to a newer wait.
func parkReviewChangeRequested(r *TaskReview, status stages.TodoPRStatus) bool {
	return r != nil && !r.At.IsZero() && r.Evidence != nil && parkWaitsOnPR(r, status.URL) &&
		status.State == "open" && status.HeadOID != "" && status.Review == "changes_requested" &&
		status.ChangesRequestedAt != nil && status.ChangesRequestedAt.After(r.At) &&
		!status.CheckedAt.IsZero() && !status.ChangesRequestedAt.After(status.CheckedAt)
}

// parkPRsResolved matches a terminal observation to the current wait under the supervision write lock.
// Legacy aggregate waits still need the sampled delivery set to resolve.
func parkPRsResolved(t Todo, r *TaskReview, observed string, excluded map[string]bool) bool {
	// Automatic closeouts with one exact GitHub source ask for review when that source
	// becomes terminal. Delivery acceptance checks the rest of the task separately.
	if r.Automatic != nil && r.WaitingOn == parkExternalEvent && r.Evidence != nil &&
		r.Evidence.Kind == parkExternalEvent && r.Evidence.PREvent == "" && githubParkPRURL(r.Evidence.URL) != "" {
		return !excluded[taskapp.NormalizePRURL(observed)] && parkWaitsOnPR(r, observed)
	}
	for _, u := range polledPRsExcept(t, excluded) {
		if f := prFacts(t, u); f == nil || f.State != "merged" && f.State != "closed" {
			return false
		}
	}
	var terminal []string
	for _, u := range append([]string{t.PRURL}, t.PRs...) {
		if excluded[taskapp.NormalizePRURL(u)] {
			continue
		}
		// An old terminal receipt is not evidence that this wait's source has stayed resolved.
		if f := prFacts(t, u); f != nil && (f.State == "merged" || f.State == "closed") &&
			(r.Evidence == nil || u == observed || !f.CheckedAt.Before(r.At)) {
			terminal = append(terminal, u)
		}
	}
	return parkWaitsOnPR(r, terminal...)
}

// parkWaitsOnPR adapts the full review's park facts to the pure PR-wait rule.
func parkWaitsOnPR(r *TaskReview, urls ...string) bool {
	if r == nil {
		return false
	}
	var evidence *prwait.ParkEvidence
	if r.Evidence != nil {
		evidence = prwait.NewParkEvidence(r.Evidence.Kind, r.Evidence.URL, r.Evidence.Ready)
	}
	review := prwait.NewParkReview(r.WaitingOn, r.Reason, evidence, r.Automatic != nil, externalParkPRURL(r) != "")
	return prwait.ParkWaitsOnPR(review, urls...)
}

// reviewFactsHost optionally supplies full observations, including verified ownership,
// head, base and conflicts. State-only hosts never invent these facts.
type reviewFactsHost interface {
	ReviewFacts(context.Context, string) (stages.TodoPRStatus, error)
}

// otherPRStatus projects the provider's observation with the same review and checks defaults as the GitHub reader.
func otherPRStatus(ctx context.Context, h codeHost, url string) (stages.TodoPRStatus, error) {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if richer, ok := h.(reviewFactsHost); ok {
		return richer.ReviewFacts(cctx, url)
	}
	st, err := h.ReviewStatus(cctx, url)
	if err == nil && st.State == "" {
		err = errReviewUnsupported
	}
	if err != nil {
		return stages.TodoPRStatus{}, fmt.Errorf("%s: %w", h.Name(), err)
	}
	return stages.TodoPRStatus{
		Mergeable: strings.EqualFold(st.Mergeable, "mergeable"), State: st.State, Title: st.Title, HeadOID: st.HeadSHA, Draft: st.Draft,
		Own: st.ViewerIsAuthor != nil && *st.ViewerIsAuthor, Conflicts: strings.EqualFold(st.Mergeable, "conflicting"),
		Review: cmp.Or(string(st.ReviewState), "pending"), Checks: cmp.Or(string(st.CIState), "none"), TerminalAt: st.TerminalAt, MergeProof: st.MergeProof,
	}, nil
}

// A shared PR can have newer observations on another task.
func (s *Service) stalePRWake(ctx context.Context, it *record.InboxItem) bool {
	if it.Connector == nil || it.Kind != "review_conflict" && it.Kind != inboxcontext.DeploymentSkipKind {
		return false
	}
	url := taskapp.NormalizePRURL(it.Connector.URL)
	matches := func(p stages.TodoPRStatus) bool { return taskapp.NormalizePRURL(p.URL) == url }
	tasks, err := s.todos.read(records.WithHeaderOnly(records.ForLiveWork(ctx)), nil, func(t *Todo) bool {
		return t.PRStatus != nil && matches(*t.PRStatus) || slices.ContainsFunc(t.OtherPRs, matches)
	})
	if err != nil {
		return false
	}
	var latest inboxcontext.LatestPR
	for _, t := range tasks {
		if p := t.PRStatus; p != nil && matches(*p) {
			latest.Observe(p.State, p.HeadOID, p.Mergeable, p.Conflicts, p.CheckedAt)
		}
		for _, p := range t.OtherPRs {
			if matches(p) {
				latest.Observe(p.State, p.HeadOID, p.Mergeable, p.Conflicts, p.CheckedAt)
			}
		}
	}
	return latest.Stale(ctx, s.store(), it.Kind, it.Connector.URL, string(it.Connector.HeadOID), it.UpdatedAt)
}
