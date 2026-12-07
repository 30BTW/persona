package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// A supervisor's accepted closes a task. Draft and ready completion use the task's acceptance criteria.
// Landed and verified completion select the merged and live gates respectively. An inherited or omitted
// completion mode uses assistant.delivery_gate (defaults to merged).
//
//   - off: close strictly on done_when with no delivery gate.
//   - merged (default): tasks with linked PR(s) (t.PRURL, review link, or repository pull_request links) or linked
//     issue(s) (repository issue links) stay open until every PR is merged and every linked issue is closed, unless
//     outcome is "cannot".
//   - live (legacy done_needs_delivery=true): in addition to merged + linked issue closure, a GitHub PR must also be
//     contained in the running hub (the deploy check, deploy_check.go), or at least merged where the running hub cannot
//     be checked against.
//
// A review request or issue on another host is read by the code host claiming that host (code_host.go): refused while
// readably open/unmerged, accepted once merged/closed. A host no code host reads, or one that cannot answer now, never
// holds the task: note says its delivery was not checked, for the supervisor's reply.

var ciIssueURL = lazyre.New(`https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/issues/([1-9][0-9]*)\b`)

func (s *Service) deliveryGateForMode(ctx context.Context, mode assistantwire.CompletionMode) string {
	switch mode {
	case assistantwire.CompletionModeDraft, assistantwire.CompletionModeReady:
		return deliveryGateOff
	case assistantwire.CompletionModeLanded:
		return deliveryGateMerged
	case assistantwire.CompletionModeVerified:
		return deliveryGateLive
	default:
		return s.deliveryGate(ctx)
	}
}

// reviewDelivery identifies the delivery inputs used outside the closure transaction.
type reviewDelivery struct {
	RepoRevision   *int64                       `json:"repo_revision,omitempty"`
	Stage          *db.TodoReviewStage          `json:"stage,omitempty"`
	CompletionMode assistantwire.CompletionMode `json:"completion_mode,omitempty"`
}

func (p *reviewDelivery) guard(g db.TodoReviewGuard) db.TodoReviewGuard {
	if p != nil {
		g.RepoRevision, g.Stage, g.CheckCompletion = p.RepoRevision, p.Stage, p.checkCompletion
	}
	return g
}

func (p *reviewDelivery) checkCompletion(row db.TaskBriefRow) error {
	var brief taskBrief
	if len(row.Brief) > 0 {
		if err := json.Unmarshal(row.Brief, &brief.rec); err != nil {
			return err
		}
		if err := json.Unmarshal(row.State, &brief.st); err != nil {
			return err
		}
	}
	if brief.contract().CompletionMode != p.CompletionMode {
		return db.ErrTodoDeliveryChanged
	}
	return nil
}

// acceptedDeliveryError checks the delivery gate and returns the evidence the closure must still observe.
func (s *Service) acceptedDeliveryError(ctx context.Context, t Todo, link, outcome string, hasDeployArtifact bool) (note string, proof *reviewDelivery, err error) {
	if outcome == outcomeCannot || t.DoneAt != nil {
		return "", nil, nil
	}
	brief, _ := s.committedBriefOfTodo(t.ID)
	proof = &reviewDelivery{CompletionMode: brief.CompletionModeNow}
	gate := s.deliveryGateForMode(ctx, brief.CompletionModeNow)
	if gate == deliveryGateOff {
		return "", proof, nil
	}
	pr := t.PRURL
	explicitLinkPR := ciPRURL.MatchString(link) || otherReviewLink(link)
	if explicitLinkPR {
		pr = link
	}
	repoPRs, repoIssues, referencePRs, repoRevision, err := s.todoLinkedDeliveryRefs(ctx, t.ID, pr)
	if err != nil {
		return "", nil, err
	}
	if taskapp.ReviewLinkIsDisplayOnly(hasDeployArtifact, t.PRURL, len(repoPRs) != 0 || len(repoIssues) != 0) {
		link, pr, explicitLinkPR = "", "", false
	}
	// Older tasks can recover a missing delivery binding from a verified legacy artifact.
	stageFallback := !explicitLinkPR && len(repoIssues) == 0 && !slices.ContainsFunc(repoPRs, func(link repository.TaskLink) bool {
		return link.Provenance == repository.LinkProvenanceExplicit || !stageMirrorsLink(t.PRURL, t.PRs, link)
	})
	legacyRecovery := stageFallback && !t.hasStructuredDelivery(brief)
	if legacyRecovery {
		replacement, noPR, err := s.reportedTaskPR(ctx, t, pr)
		if err != nil {
			s.logf("task %s: delivery artifact recovery skipped: %v", t.ID, err)
		} else if noPR || replacement != "" && replacement != pr {
			if err := s.forgetTaskPR(ctx, t.ID, pr, replacement); err != nil {
				return "", nil, err
			}
			current, ok := s.todoNow(t.ID)
			if !ok {
				return "", nil, fmt.Errorf("task %s no longer exists", t.ID)
			}
			if current.PRURL != replacement {
				return "", nil, fmt.Errorf("task %s: its delivery record changed during verification; retry the review", t.ID)
			}
			t, pr = current, current.PRURL
			// Recovery can import a delivery binding or remove a stale reference.
			repoPRs, repoIssues, referencePRs, repoRevision, err = s.todoLinkedDeliveryRefs(ctx, t.ID, pr)
			if err != nil {
				return "", nil, err
			}
		}
	}

	prs := make([]string, 0, 1+len(repoPRs))
	seenPR := map[string]bool{}
	addPR := func(u string) {
		u = strings.TrimSpace(u)
		if u == "" {
			return
		}
		key := u
		if ciPRURL.MatchString(u) {
			key = triageNormalizePRURL(u)
		}
		if seenPR[key] {
			return
		}
		seenPR[key] = true
		prs = append(prs, u)
	}
	if stageFallback && !referencePRs[normalizePRKey(pr)] {
		addPR(pr) // the recovered stage PR first, so a disproved PR's leftover mirror cannot answer for it
	}
	for _, link := range repoPRs {
		addPR(link.CanonicalURL)
	}
	if (explicitLinkPR || otherReviewCandidate(link)) && !referencePRs[normalizePRKey(link)] {
		addPR(link)
	}

	var notes []string
	allowLegacyCleanup := legacyRecovery
	for _, curPR := range prs {
		allowNonPRCleanup := allowLegacyCleanup && curPR == t.PRURL
		var n string
		if ciPRURL.MatchString(curPR) {
			var refreshed *Todo
			n, refreshed, err = s.checkGitHubPRDelivery(ctx, t, curPR, gate, allowNonPRCleanup)
			if refreshed != nil {
				return s.acceptedDeliveryError(ctx, *refreshed, "", outcome, hasDeployArtifact)
			}
		} else {
			n, err = s.otherHostDelivery(ctx, t, curPR, gate)
		}
		if err != nil {
			return "", nil, err
		}
		if n != "" {
			notes = append(notes, n)
		}
	}

	for _, issueURL := range repoIssues {
		n, err := s.checkIssueDelivery(ctx, t, issueURL, gate)
		if err != nil {
			return "", nil, err
		}
		if n != "" {
			notes = append(notes, n)
		}
	}

	if s.todoDB() == nil {
		if current, _ := s.committedBriefOfTodo(t.ID); current.CompletionModeNow != brief.CompletionModeNow {
			return "", nil, fmt.Errorf("task %s changed its completion mode during delivery verification. Read its current brief and retry the review", t.ID)
		}
	}
	proof.RepoRevision = repoRevision
	proof.Stage = &db.TodoReviewStage{PR: t.PRURL, PRs: slices.Clone(t.PRs)}
	return strings.Join(notes, ""), proof, nil
}

// checkGitHubPRDelivery checks one GitHub PR against gate ("merged" or "live").
func (s *Service) checkGitHubPRDelivery(ctx context.Context, t Todo, pr, gate string, allowNonPRCleanup bool) (note string, refreshed *Todo, err error) {
	m := ciPRURL.FindStringSubmatch(pr)
	if m == nil {
		return "", nil, nil
	}
	number, _ := strconv.Atoi(m[2])
	if gate == deliveryGateMerged {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		merged, _, err := s.forge().PRMerge(cctx, m[1], number)
		cancel()
		if err != nil {
			if errors.Is(err, errGitHubUnconfigured) {
				s.logf("task %s: delivery %s not checked: GitHub is not connected (%v)", t.ID, pr, err)
				recordFollowupWatchHint(ctx, pr, repository.PRFollowupWatchHostNotConnected, repository.PRFollowupReasonHostNotConnected)
				return i18n.T(s.lang(ctx), "assistant-reports.delivery_host_not_connected", i18n.Args{"pr": pr, "host": "github.com"}), nil, nil
			}
			if allowNonPRCleanup {
				if refreshed, err := s.tryForgetNonPR(ctx, t, pr, m[1], number); refreshed != nil || err != nil {
					return "", refreshed, err
				}
			}
			s.logf("task %s: delivery status temporarily unverifiable: %v", t.ID, err)
			return "", nil, fmt.Errorf("%s", i18n.T(s.lang(ctx), "assistant-reports.delivery_verification_unavailable",
				i18n.Args{"task": t.ID, "pr": pr, "reason": fmt.Sprint(err)}))
		}
		if !merged {
			return "", nil, notMergedError(s, t, pr)
		}
		return "", nil, nil
	}

	r := s.checkDeployed(ctx, pr)
	if r.State == deployUnverified {
		// Nothing to check it against: it is at least merged.
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		status, err := githubHost{forge: s.forge()}.ReviewStatus(cctx, pr)
		cancel()
		switch {
		case err != nil:
			r = deployResult{State: deployUnknown, Err: err}
		case !status.Merged():
			r = deployResult{State: deployUnmerged}
		default:
			return "", nil, nil
		}
	}
	if r.Err != nil && !errors.Is(r.Err, errGitHubUnconfigured) && allowNonPRCleanup {
		if refreshed, err := s.tryForgetNonPR(ctx, t, pr, m[1], number); refreshed != nil || err != nil {
			return "", refreshed, err
		}
	}
	if !r.held() {
		return "", nil, nil
	}
	if r.State == deployUnknown || r.State == deployNotIn && r.Err != nil {
		s.logf("task %s: delivery status temporarily unverifiable: %v", t.ID, r.Err)
		return "", nil, fmt.Errorf("%s", i18n.T(s.lang(ctx), "assistant-reports.delivery_verification_unavailable",
			i18n.Args{"task": t.ID, "pr": pr, "reason": fmt.Sprint(r.Err)}))
	}
	return "", nil, notLiveError(s, t, pr, r)
}

// tryForgetNonPR checks whether a failing PR lookup on pr was actually a non-PR (e.g. an issue number saved as a PR);
// when confirmed, it drops the false PR record and returns the refreshed task for a new delivery check.
func (s *Service) tryForgetNonPR(ctx context.Context, t Todo, pr, repo string, number int) (*Todo, error) {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	isPR, err := s.forge().IsPR(cctx, repo, number)
	cancel()
	if err != nil || isPR {
		return nil, nil
	}
	for _, previous := range t.PRs {
		if previous != pr {
			return nil, fmt.Errorf("task %s: earlier PR references have no delivery ownership evidence; "+
				"report this task's explicit delivery artifact or completed non-PR closeout before accepting", t.ID)
		}
	}
	if err := s.forgetTaskPR(ctx, t.ID, pr, ""); err != nil {
		return nil, err
	}
	current, ok := s.todoNow(t.ID)
	if !ok {
		return nil, fmt.Errorf("task %s no longer exists", t.ID)
	}
	if current.PRURL == pr {
		return nil, fmt.Errorf("task %s: its non-PR record changed during verification; retry the review", t.ID)
	}
	// A concurrent, genuine delivery still has to pass the gate; reference history is not ownership proof.
	return &current, nil
}

// checkIssueDelivery verifies that a linked repository issue is closed before closing the task.
func (s *Service) checkIssueDelivery(ctx context.Context, t Todo, issueURL, gate string) (string, error) {
	if m := ciIssueURL.FindStringSubmatch(issueURL); m != nil {
		f, ok := s.forge().(issueStateForge)
		if !ok {
			return "", nil
		}
		number, _ := strconv.Atoi(m[2])
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		state, err := f.IssueState(cctx, m[1], number)
		cancel()
		if err != nil {
			if gate == deliveryGateMerged && errors.Is(err, errGitHubUnconfigured) {
				s.logf("task %s: linked issue %s not checked: GitHub is not connected (%v)", t.ID, issueURL, err)
				return i18n.T(s.lang(ctx), "assistant-reports.delivery_host_not_connected", i18n.Args{"pr": issueURL, "host": "github.com"}), nil
			}
			s.logf("task %s: linked issue %s temporarily unverifiable: %v", t.ID, issueURL, err)
			return "", fmt.Errorf("%s", i18n.T(s.lang(ctx), "assistant-reports.delivery_verification_unavailable",
				i18n.Args{"task": t.ID, "pr": issueURL, "reason": fmt.Sprint(err)}))
		}
		if state != "closed" {
			return "", issueOpenError(s, t, issueURL, state)
		}
		return "", nil
	}
	return s.otherHostIssueDelivery(ctx, t, issueURL)
}

// otherHostIssueDelivery checks a linked issue on a non-GitHub provider host, matching otherHostDelivery's graceful
// convention: an unreadable or disconnected host never holds the task.
func (s *Service) otherHostIssueDelivery(ctx context.Context, t Todo, issueURL string) (string, error) {
	host, ok := repository.RemoteHost(issueURL)
	if !ok || s.repoExt == nil || slices.Contains(repository.BuiltinHosts, host) {
		return "", nil
	}
	wait, cancel := providerCall(withProviderBudget(ctx))
	s.awaitProviders(wait)
	cancel()
	info, ok := s.repoExt.RepositoryProviderForHost(host)
	if !ok {
		return "", nil
	}
	lang := s.lang(ctx)
	if info.State != repository.ProviderAvailable {
		err := &repository.ProviderError{Code: "provider_off", Provider: info.Name}
		s.logf("task %s: issue %s not checked on %s: %v", t.ID, issueURL, info.Name, err)
		return i18n.T(lang, "assistant-reports.delivery_host_unchecked", i18n.Args{"pr": issueURL, "host": host, "reason": err.Error()}), nil
	}
	call, cancel := providerCall(withProviderBudget(ctx))
	d, err := s.repoExt.RepositoryDescribe(call, info.ID, issueURL)
	cancel()
	if err != nil {
		s.logf("task %s: issue %s not checked on %s: %v", t.ID, issueURL, info.Name, err)
		return i18n.T(lang, "assistant-reports.delivery_host_unchecked", i18n.Args{"pr": issueURL, "host": host, "reason": err.Error()}), nil
	}
	if d.State == "" || strings.EqualFold(d.State, "closed") {
		return "", nil
	}
	return "", issueOpenError(s, t, issueURL, d.State)
}

// todoLinkedDeliveryRefs reads saved delivery PRs with their provenance and delivery issue URLs (#14050).
// referencePRs carries normalized keys so legacy stage tracking cannot re-add a reference PR to the gate.
func (s *Service) todoLinkedDeliveryRefs(ctx context.Context, id, pr string) (prs []repository.TaskLink, issues []string, referencePRs map[string]bool, revision *int64, err error) {
	if _, ok := s.store().(todoRepositoryStore); !ok {
		return nil, nil, nil, nil, nil
	}
	set, err := s.savedTodoRepositories(ctx, id)
	if err != nil {
		s.logf("task %s: linked repository delivery status temporarily unverifiable: %v", id, err)
		return nil, nil, nil, nil, fmt.Errorf("%s", i18n.T(s.lang(ctx), "assistant-reports.delivery_verification_unavailable",
			i18n.Args{"task": id, "pr": cmp.Or(pr, id), "reason": fmt.Sprint(err)}))
	}
	referencePRs = map[string]bool{}
	seenIssue := map[string]bool{}
	for _, row := range set.Repositories {
		for _, l := range row.Links {
			u := strings.TrimSpace(l.CanonicalURL)
			if u == "" {
				continue
			}
			switch l.Kind {
			case "pull_request":
				role, _ := repository.NormalizeLinkRole(l.Role)
				if role == repository.LinkRoleReference {
					referencePRs[normalizePRKey(u)] = true
				} else if role == repository.LinkRoleDelivery {
					prs = append(prs, l)
				}
			case "issue":
				// A reference issue is related work, never this task's delivery: only a delivery (or role-less) issue
				// has to be closed (#14050).
				if role, _ := repository.NormalizeLinkRole(l.Role); role == repository.LinkRoleReference {
					continue
				}
				key := strings.ToLower(u)
				if !seenIssue[key] {
					seenIssue[key] = true
					issues = append(issues, u)
				}
			}
		}
	}
	return prs, issues, referencePRs, &set.Revision, nil
}

// notMergedError refuses accepting t under delivery_gate=merged while its PR is not merged yet.
func notMergedError(s *Service, t Todo, pr string) error {
	s.logf("task %s: accepted refused (merged gate): %s: unmerged", t.ID, pr)
	return fmt.Errorf("task %s is not accepted: %s is not merged yet, and this task's delivery gate "+
		"keeps PR/Issue tasks open until the PR is merged and linked issues are closed. Keep it open: park it with "+
		"waiting_on external_event (evidence.kind=external_event, url=%s, pr_event=terminal) or waiting_on someone_else "+
		"(evidence.kind=merge_review) until merge, send what is missing to its agent (rework / agent_send), or cancel it "+
		"if the work is dropped. If nothing could be delivered at all, accept it with outcome cannot", t.ID, pr, pr)
}

// issueOpenError refuses accepting t while a linked issue is still open.
func issueOpenError(s *Service, t Todo, issueURL, state string) error {
	st := cmp.Or(strings.TrimSpace(state), "open")
	s.logf("task %s: accepted refused (delivery gate): %s: %s", t.ID, issueURL, st)
	return fmt.Errorf("task %s is not accepted: linked issue %s is still %s, and the delivery gate keeps PR/Issue "+
		"tasks open until linked issues are closed. Keep it open: park it with waiting_on external_event or someone_else "+
		"until the PR merges and closes the issue (or close the issue once verified), send what is missing to its agent "+
		"(rework / agent_send), or cancel it if the work is dropped. If nothing could be delivered at all, accept it with "+
		"outcome cannot. If the work is delivered and only the issue was left open (a follow-up PR merged without closing "+
		"it, or it is broader than this task), ask its maintainer to close it, or set that issue link's role to reference "+
		"with todo_repository_links_set and accept again: a reference issue is not checked", t.ID, issueURL, st)
}

// notLiveError refuses accepting t while its PR pr is held as r says.
func notLiveError(s *Service, t Todo, pr string, r deployResult) error {
	why := map[string]string{
		deployUnmerged: "the PR is not merged",
		deployOut:      "the PR is merged but the running hub does not contain it yet",
		deployNotIn:    "the running hub's deployed commits do not name the PR",
		deployUnknown:  "whether the PR is merged and live could not be checked",
	}[r.State]
	if r.Err != nil {
		why += " (" + r.Err.Error() + ")"
	}
	s.logf("task %s: accepted refused: %s: %s", t.ID, pr, cmp.Or(r.State, "held"))
	return fmt.Errorf("task %s is not accepted: %s is not live: %s. This task's delivery gate requires a live result. "+
		"Keep it open: send what is missing to its agent (rework, or agent_send to merge and "+
		"deploy), park it with waiting_on external_event until the merge or deploy, or cancel it if the work is dropped. "+
		"If nothing could be delivered at all, accept it with outcome cannot", t.ID, pr, why)
}

// otherReviewLink: link is a review request on a host other than GitHub.
func otherReviewLink(link string) bool {
	if link == "" || ciPRURL.MatchString(link) {
		return false
	}
	if prLink.FindString(link) == link {
		return true
	}
	_, parsed, err := repository.ParseTaskLink(link)
	return err == nil && parsed.Kind == "pull_request"
}

// otherHostDelivery holds t while its review request pr, not a GitHub pull request, is readably not merged by the code
// host of its host; a host none reads, or one that cannot answer now, only gets the reply's note. A pr that is no
// review request at all (none recorded) holds nothing, as before.
func (s *Service) otherHostDelivery(ctx context.Context, t Todo, pr, gate string) (string, error) {
	if !otherReviewCandidate(pr) {
		return "", nil
	}
	ctx = s.withTaskRepoMachine(ctx, t.ID)
	known := otherReviewLink(pr)
	if known {
		wait, cancel := providerCall(withProviderBudget(ctx))
		s.awaitProviders(wait)
		cancel()
	}
	h, host := s.codeHostFor(ctx, pr)
	lang := s.lang(ctx)
	if h == nil {
		if !known {
			return "", nil
		}
		s.logf("task %s: delivery %s not checked: no code host reads %s", t.ID, pr, host)
		if s.repoExt == nil || s.providersListed() {
			recordFollowupWatchHint(ctx, pr, repository.PRFollowupWatchHostNotConnected, repository.PRFollowupReasonUnsupportedHost)
		}
		return i18n.T(lang, "assistant-reports.delivery_host_not_connected", i18n.Args{"pr": pr, "host": host}), nil
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	status, err := h.ReviewStatus(cctx, pr)
	cancel()
	switch {
	case !known && errors.Is(err, errNotReviewRequest):
		return "", nil
	case errors.Is(err, errReviewUnsupported):
		s.logf("task %s: delivery %s not checked: %s cannot read its state", t.ID, pr, h.Name())
		recordFollowupWatchHint(ctx, pr, repository.PRFollowupWatchHostNotConnected, repository.PRFollowupReasonUnsupportedHost)
		return i18n.T(lang, "assistant-reports.delivery_host_not_connected", i18n.Args{"pr": pr, "host": host}), nil
	case err != nil:
		var pe *repository.ProviderError
		var ce *repository.CheckError
		if errors.Is(err, errGitLabTokenUnreadable) ||
			(errors.As(err, &ce) && ce.Code == "authentication") ||
			(errors.As(err, &pe) && (pe.Code == "no_provider" || pe.Code == "provider_off" || pe.Code == "not_signed_in")) {
			recordFollowupWatchHint(ctx, pr, repository.PRFollowupWatchHostNotConnected, repository.PRFollowupReasonHostNotConnected)
		}
		s.logf("task %s: delivery %s not checked on %s: %v", t.ID, pr, h.Name(), err)
		return i18n.T(lang, "assistant-reports.delivery_host_unchecked", i18n.Args{"pr": pr, "host": host, "reason": err.Error()}), nil
	case status.Merged():
		return "", nil
	}
	if gate == deliveryGateMerged {
		return "", notMergedError(s, t, pr)
	}
	return "", notLiveError(s, t, pr, deployResult{State: deployUnmerged})
}
