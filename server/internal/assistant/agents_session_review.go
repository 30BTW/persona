package assistant

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// An explicit independent review of one Agent session's work (#1808). The source is read only: the reviewer starts in
// enforced read-only mode in a disposable snapshot, so even an engine recovering it without that mode cannot edit the
// source tree. The manager's acknowledged review book, never node state.put, owns identity, recovery and the result card.

const (
	sessionReviewSetting = "assistant.session_reviews"
	sessionReviewTool    = codereview.ToolName
	sessionReviewPrefix  = "review_"

	sessionReviewRunning   = "running"
	sessionReviewPending   = "pending"
	sessionReviewFailed    = "failed"
	sessionReviewSent      = "sent"
	sessionReviewDismissed = "dismissed"
	sessionReviewExpired   = "expired"
	sessionReviewReplaced  = "replaced"

	sessionReviewDeliverySent = "sent"
	sessionReviewAnswerSend   = codereview.AnswerSend
	sessionReviewAnswerResume = codereview.AnswerResume

	sessionReviewTimeout   = 30 * time.Minute
	sessionReviewStartWait = 3 * time.Minute
	sessionReviewSendWait  = 5 * time.Minute
	sessionReviewKeepDone  = 50
)

type sessionReview struct {
	ID            string     `json:"id"`
	MachineID     string     `json:"machine_id"`
	SessionID     string     `json:"session_id"`
	ReviewerID    string     `json:"reviewer_session_id"`
	SessionTitle  string     `json:"session_title,omitempty"`
	Cwd           string     `json:"cwd,omitempty"`
	ReviewCwd     string     `json:"review_cwd,omitempty"`
	Worktree      string     `json:"worktree,omitempty"`
	Launcher      string     `json:"launcher,omitempty"`
	Model         string     `json:"model,omitempty"`
	Effort        string     `json:"effort,omitempty"`
	Language      string     `json:"language,omitempty"`
	Scope         string     `json:"scope,omitempty"`
	State         string     `json:"state"`
	Findings      string     `json:"findings,omitempty"`
	FindingsCount *int       `json:"findings_count,omitempty"`
	BlockingCount *int       `json:"blocking_count,omitempty"`
	Delivery      string     `json:"delivery,omitempty"`
	AnswerMode    string     `json:"answer_mode,omitempty"`
	Error         string     `json:"error,omitempty"`
	StartedAt     time.Time  `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at,omitempty"`
	ResolvedAt    *time.Time `json:"resolved_at,omitempty"`
	CleanedAt     *time.Time `json:"cleaned_at,omitempty"`
}

type sessionReviewDocument struct {
	Revision int64           `json:"revision"`
	Reviews  []sessionReview `json:"reviews"`
}

type sessionReviewBook struct {
	mu     sync.Mutex
	loaded bool
	doc    sessionReviewDocument
	taking map[string]bool
}

var (
	errSessionReviewRunning  = errors.New("an independent review is already running")
	errSessionReviewConflict = errors.New("the independent review book changed concurrently")
	errSessionReviewStore    = errors.New("the independent review book is unavailable")
)

func newSessionReviewUUID() string { return codereview.NewUUID() }

func cloneSessionReviewDocument(doc sessionReviewDocument) sessionReviewDocument {
	doc.Reviews = slices.Clone(doc.Reviews)
	return doc
}

// sessionReviewRecords reads the book once. A failed read never becomes an empty book that a later write could erase.
func (s *Service) sessionReviewRecords(ctx context.Context) ([]sessionReview, error) {
	if s.storeFn.Load() == nil {
		return nil, errSessionReviewStore
	}
	b := &s.sessionReviews
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		st := s.store()
		if st == nil {
			return nil, errSessionReviewStore
		}
		var doc sessionReviewDocument
		if _, err := st.Setting(ctx, sessionReviewSetting, &doc); err != nil {
			return slices.Clone(b.doc.Reviews), err
		}
		doc.Reviews = slices.Clone(doc.Reviews)
		b.doc, b.loaded = doc, true
	}
	return slices.Clone(b.doc.Reviews), nil
}

// changeSessionReviews serializes local writers, uses acknowledged CAS on the real store, and updates memory only
// after the write succeeds. The in-memory test store uses its acknowledged PutSetting; production always has CAS.
func (s *Service) changeSessionReviews(ctx context.Context, change func(*sessionReviewDocument) error) error {
	if s.storeFn.Load() == nil {
		return errSessionReviewStore
	}
	b := &s.sessionReviews
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		st := s.store()
		if st == nil {
			return errSessionReviewStore
		}
		var doc sessionReviewDocument
		if _, err := st.Setting(ctx, sessionReviewSetting, &doc); err != nil {
			return err
		}
		b.doc, b.loaded = doc, true
	}
	doc := cloneSessionReviewDocument(b.doc)
	if err := change(&doc); err != nil {
		return err
	}
	// Never evict live work. Keep only the newest terminal records when the history exceeds its bound.
	if len(doc.Reviews) > sessionReviewKeepDone*2 {
		kept, terminal := make([]sessionReview, 0, len(doc.Reviews)), 0
		for i := len(doc.Reviews) - 1; i >= 0; i-- {
			e := doc.Reviews[i]
			active := e.State == sessionReviewRunning || e.State == sessionReviewPending
			if !active {
				terminal++
			}
			if active || terminal <= sessionReviewKeepDone {
				kept = append(kept, e)
			}
		}
		slices.Reverse(kept)
		doc.Reviews = kept
	}
	expected := doc.Revision
	doc.Revision++
	st := s.store()
	if st == nil {
		return errSessionReviewStore
	}
	if cas, ok := st.(standingCASStore); ok {
		saved, err := cas.CompareSetting(ctx, sessionReviewSetting, expected, doc)
		if err != nil {
			return err
		}
		if !saved {
			b.loaded = false
			return errSessionReviewConflict
		}
	} else if err := st.PutSetting(ctx, sessionReviewSetting, doc); err != nil {
		return err
	}
	b.doc = doc
	return nil
}

func sessionReviewByID(reviews []sessionReview, id string) (sessionReview, bool) {
	for _, e := range reviews {
		if e.ID == id {
			return e, true
		}
	}
	return sessionReview{}, false
}

func sessionReviewRunningOn(reviews []sessionReview, machine, sid string) (sessionReview, bool) {
	for _, e := range reviews {
		if e.MachineID == machine && e.SessionID == sid && e.State == sessionReviewRunning {
			return e, true
		}
	}
	return sessionReview{}, false
}

func (s *Service) mutateSessionReview(ctx context.Context, id string, change func(*sessionReview) error) error {
	return s.changeSessionReviews(ctx, func(doc *sessionReviewDocument) error {
		for i := range doc.Reviews {
			if doc.Reviews[i].ID == id {
				return change(&doc.Reviews[i])
			}
		}
		return errGone(id)
	})
}

// ---- explicit start and lightweight menu state ----

func (s *Service) sessionReviewRoutes() {
	s.handle("POST /api/v1/sessions/{mid}/{sid}/review", s.startSessionReview)
	s.handle("GET /api/v1/sessions/{mid}/{sid}/review", s.sessionReviewState)
}

func (s *Service) startSessionReview(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot start a review"))
		return
	}
	m, ok := s.fleetMachine(r.PathValue("mid"))
	if !ok {
		apierr.Write(w, http.StatusNotFound, i18n.Err("devices-api.unknown_machine"))
		return
	}
	req, err := codereview.DecodeRequest(r)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	ctx := r.Context()
	lang := s.models().RequestCtxLang(ctx)
	c, ok := s.session(ctx, m.ID, r.PathValue("sid"))
	if !ok || c.Assistant {
		apierr.WriteCode(w, http.StatusNotFound, "no_session", codereview.Err(lang, "no_session"))
		return
	}
	if c.Starting || c.Status == proto.StatusWorking || c.Status == proto.StatusBlocked {
		apierr.WriteCode(w, http.StatusConflict, "session_busy", codereview.Err(lang, "session_busy"))
		return
	}
	cwd := cmp.Or(c.WorkspaceCwd, c.Cwd)
	if cwd == "" {
		apierr.WriteCode(w, http.StatusConflict, "no_change", codereview.Err(lang, "no_change_not_git"))
		return
	}
	reviewCode, err := s.models().ResolveModel(ctx, models.PurposeReviewCode)
	if err != nil {
		reviewCode = assistantwire.ModelBinding{}
	}
	target := codereview.ResolveTarget(req, reviewCode, c.Launcher)
	now := time.Now().UTC()
	e := sessionReview{
		ID: sessionReviewPrefix + randomHex(8), MachineID: m.ID, SessionID: c.SessionID,
		ReviewerID: codereview.NewUUID(), SessionTitle: agentLabel(c), Cwd: c.Cwd, ReviewCwd: cwd,
		Launcher: target.Launcher, Model: target.Model, Effort: target.Effort,
		Language: string(lang), StartedAt: now, State: sessionReviewRunning,
	}
	if err := s.changeSessionReviews(ctx, func(doc *sessionReviewDocument) error {
		if _, running := sessionReviewRunningOn(doc.Reviews, m.ID, c.SessionID); running {
			return errSessionReviewRunning
		}
		doc.Reviews = append(doc.Reviews, e)
		return nil
	}); err != nil {
		if errors.Is(err, errSessionReviewRunning) {
			apierr.WriteCode(w, http.StatusConflict, "review_running", codereview.Err(lang, "review_running"))
		} else {
			apierr.Write(w, http.StatusServiceUnavailable, codereview.Err(lang, "store_failed"))
		}
		return
	}
	rev, scope, err := s.reviewChange(ctx, m.ID, cwd)
	if err != nil {
		s.abortSessionReview(ctx, e, "no_diff")
		apierr.Call(w, err)
		return
	}
	if len(rev.Files) == 0 && !rev.Truncated {
		s.abortSessionReview(ctx, e, "no_change")
		apierr.WriteCode(w, http.StatusConflict, "no_change", codereview.Err(lang, "no_change"))
		return
	}
	var startAgent models.StartAgent
	writeStartErr := func(err error) {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == "readonly_unsupported" {
			reviewer := codereview.ReviewerDisplayName(target.Launcher, startAgent)
			apierr.WriteCode(w, http.StatusConflict, "read_only_unsupported", codereview.Err(lang, "read_only_unsupported", i18n.Args{"agent": reviewer}))
			return
		}
		apierr.WriteCode(w, http.StatusConflict, "not_supported", codereview.Err(lang, "start_failed", i18n.Args{"error": err.Error()}))
	}
	// Resolve and validate read-only support BEFORE creating a disposable worktree snapshot (zero snapshot leaks).
	rctx, rcancel := context.WithTimeout(ctx, sessionReviewStartWait)
	resolved, _, err := s.models().ResolveLaunch(rctx, models.LaunchResolveReq{
		Draft: assistantwire.LaunchDraftInput{
			Machine: m.ID, Workdir: cwd, Launcher: target.Launcher, Model: target.Model, Effort: target.Effort,
			Capability: "readonly", ReadonlyWork: true,
		},
		DraftFn:            launchadapt.DraftFromSessionReview,
		Caller:             assistantwire.LaunchCallerInput{Ceiling: "readonly", ParentMachine: m.ID, ParentSession: c.SessionID, Outbound: "denied"},
		SkipModelDefaults:  true,
		KeepLegacyDefaults: true,
		OutAgent:           &startAgent,
	})
	rcancel()
	if err == nil {
		err = codereview.ValidateReadonlyReviewer(resolved, startAgent)
	}
	if err != nil {
		s.abortSessionReview(ctx, e, "start")
		writeStartErr(err)
		return
	}
	diff, omitted := codereview.RenderDiff(*rev)
	e.Scope = scope
	e.Launcher = cmp.Or(resolved.LegacyLauncher, e.Launcher)
	e.Model = cmp.Or(resolved.EffectiveModel(), e.Model)
	e.Effort = cmp.Or(resolved.Effort, e.Effort)

	coord, host := s.codeReviewCoord(), s.codeReviewHost()
	sfKey := codereview.BuildKey(wireids.MachineID(m.ID), cmp.Or(rev.Root, cwd), *rev, e.Launcher, e.Model, e.Effort, proto.ModePlan)
	fl, waiterID, isLeader := coord.Flights().Acquire(sfKey)
	coord.BindFlight(e.ID, fl, waiterID)
	if !isLeader {
		select {
		case <-fl.Started():
		case <-ctx.Done():
			coord.ReleaseOrClean(ctx, host, e.ID, m.ID, "", "")
			s.abortSessionReview(context.WithoutCancel(ctx), e, "cancelled")
			apierr.Write(w, http.StatusRequestTimeout, ctx.Err())
			return
		}
		info := fl.StartInfo()
		if info.FailureText != "" {
			coord.UnbindFlight(e.ID)
			s.abortSessionReview(ctx, e, "start")
			writeStartErr(errors.New(info.FailureText))
			return
		}
		e.ReviewerID, e.Worktree = string(info.ReviewerSessionID), info.Worktree
		e.Launcher, e.Model, e.Effort = cmp.Or(info.Launcher, e.Launcher), cmp.Or(info.Model, e.Model), cmp.Or(info.Effort, e.Effort)
		if err := s.mutateSessionReview(ctx, e.ID, func(v *sessionReview) error {
			if v.State != sessionReviewRunning {
				return errGone(v.ID)
			}
			v.ReviewerID, v.Worktree, v.Scope, v.Launcher, v.Model, v.Effort = e.ReviewerID, e.Worktree, e.Scope, e.Launcher, e.Model, e.Effort
			return nil
		}); err != nil {
			coord.ReleaseOrClean(ctx, host, e.ID, m.ID, e.ReviewerID, e.Worktree)
			s.abortSessionReview(ctx, e, "store")
			apierr.Write(w, http.StatusServiceUnavailable, codereview.Err(lang, "store_failed"))
			return
		}
		go s.followSessionReviewFlight(e, fl)
		s.publishSoon()
		apierr.WriteJSON(w, assistantwire.SessionReviewStartResponse{
			Running: true, ReviewerSessionID: wireids.SessionID(e.ReviewerID), StartedAt: now.Format(time.RFC3339),
		})
		return
	}
	published := false
	failFlight := func(wt, why string) {
		published = true
		info, clean := coord.Flights().PublishStart(fl, assistantwire.CodeReviewStartInfo{
			MachineID: wireids.MachineID(m.ID), Worktree: wt, FailureText: why,
			Outcome: assistantwire.AutoReviewOutcomeFailed, CloseAction: assistantwire.CodeReviewCloseSessionStop,
		})
		if clean {
			coord.CleanResources(ctx, host, fl, info)
		}
		coord.UnbindFlight(e.ID)
	}
	defer func() {
		if !published {
			failFlight(e.Worktree, "review start aborted")
		}
	}()

	ask := codereview.SessionReviewAsks(ctx, host, m.ID, c.SessionID)
	var snap proto.WorktreeSnapshot
	qctx, cancel := context.WithTimeout(ctx, sessionReviewStartWait)
	err = s.call(qctx, m.ID, "worktree.snapshot", map[string]any{"cwd": cwd, "name_hint": c.Title}, &snap)
	cancel()
	if err != nil || snap.Path == "" {
		failFlight("", errText(err))
		s.abortSessionReview(ctx, e, "snapshot")
		if err != nil {
			apierr.Call(w, err)
		} else {
			apierr.WriteCode(w, http.StatusConflict, "not_supported", codereview.Err(lang, "not_supported"))
		}
		return
	}
	e.Worktree = snap.Path
	if info, clean := coord.Flights().SetWorktree(fl, wireids.MachineID(m.ID), snap.Path, assistantwire.CodeReviewCloseSessionStop); clean {
		coord.CleanResources(ctx, host, fl, info)
	}
	if err := s.mutateSessionReview(ctx, e.ID, func(v *sessionReview) error {
		if v.State != sessionReviewRunning {
			return errGone(v.ID)
		}
		v.Worktree, v.Scope, v.Launcher, v.Model, v.Effort = e.Worktree, e.Scope, e.Launcher, e.Model, e.Effort
		return nil
	}); err != nil {
		failFlight(snap.Path, err.Error())
		s.abortSessionReview(ctx, e, "store")
		apierr.Write(w, http.StatusServiceUnavailable, codereview.Err(lang, "store_failed"))
		return
	}
	resolved.Workdir = snap.Path
	prompt := prompts.RenderAgentReview(prompts.AgentReview{
		Language: answerLanguage(string(lang)), Title: c.Title,
		Ask: ask, Scope: scope, Diff: diff, Omitted: omitted, DiffHealth: codereview.PromptDiffHealth(*rev, omitted),
	})
	params := map[string]any{
		"cwd": snap.Path, "permission_mode": "plan", "prompt": prompt,
		"tab_name": "review-" + short(c.SessionID), "async": true, "session_id": e.ReviewerID,
	}
	sctx, cancel := context.WithTimeout(ctx, sessionReviewStartWait)
	started, err := s.startResolved(sctx, resolved, params, launchCustodyMeta{
		ParentMachine: m.ID, ParentSession: c.SessionID, Origin: sourceReview,
	})
	cancel()
	if err == nil && (started.SessionID == "" || started.StartError != "") {
		err = errors.New(cmp.Or(started.StartError, "no session"))
	}
	if err != nil {
		failFlight(snap.Path, err.Error())
		s.abortSessionReview(ctx, e, "start")
		writeStartErr(err)
		return
	}
	e.ReviewerID = started.SessionID // a node that assigned its own id is correlated by this acknowledged answer
	published = true
	if info, clean := coord.Flights().PublishStart(fl, assistantwire.CodeReviewStartInfo{
		MachineID: wireids.MachineID(m.ID), ReviewerSessionID: wireids.SessionID(e.ReviewerID), Worktree: snap.Path,
		Launcher: e.Launcher, Model: e.Model, Effort: e.Effort, CloseAction: assistantwire.CodeReviewCloseSessionStop,
	}); clean {
		coord.CleanResources(ctx, host, fl, info)
	}
	if err := s.mutateSessionReview(ctx, e.ID, func(v *sessionReview) error {
		if v.State != sessionReviewRunning {
			return errGone(v.ID)
		}
		v.ReviewerID = e.ReviewerID
		return nil
	}); err != nil {
		coord.ReleaseOrClean(ctx, host, e.ID, m.ID, e.ReviewerID, e.Worktree)
		s.abortSessionReview(ctx, e, "store")
		apierr.Write(w, http.StatusServiceUnavailable, codereview.Err(lang, "store_failed"))
		return
	}
	s.publishSoon()
	apierr.WriteJSON(w, assistantwire.SessionReviewStartResponse{
		Running:           true,
		ReviewerSessionID: wireids.SessionID(e.ReviewerID),
		StartedAt:         now.Format(time.RFC3339),
	})
}

func (s *Service) sessionReviewOptions(ctx context.Context, machine string) []assistantwire.SessionReviewOption {
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	launchers, err := s.models().PickerLaunchers(lctx, machine)
	if err != nil {
		return nil
	}
	return codereview.ListReadonlyReviewers(launchers, s.models().StoredLaunchers(ctx), s.models().HiddenLaunchers(ctx), func(l models.StoredLauncher) bool {
		return s.models().UsableOn(lctx, l, machine)
	})
}

func (s *Service) sessionReviewState(w http.ResponseWriter, r *http.Request) {
	m, ok := s.fleetMachine(r.PathValue("mid"))
	if !ok {
		apierr.Write(w, http.StatusNotFound, i18n.Err("devices-api.unknown_machine"))
		return
	}
	ctx := r.Context()
	lang := s.models().RequestCtxLang(ctx)
	c, ok := s.session(ctx, m.ID, r.PathValue("sid"))
	if !ok || c.Assistant {
		apierr.WriteCode(w, http.StatusNotFound, "no_session", codereview.Err(lang, "no_session"))
		return
	}
	reviews, err := s.sessionReviewRecords(ctx)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, codereview.Err(lang, "store_failed"))
		return
	}
	reviewCode, err := s.models().ResolveModel(ctx, models.PurposeReviewCode)
	if err != nil {
		reviewCode = assistantwire.ModelBinding{}
	}
	def := codereview.ResolveTarget(assistantwire.SessionReviewRequest{}, reviewCode, c.Launcher)
	out := assistantwire.SessionReviewStateResponse{
		HasChanges:      true,
		DefaultLauncher: def.Launcher,
		DefaultModel:    def.Model,
		DefaultEffort:   def.Effort,
	}
	if running, ok := sessionReviewRunningOn(reviews, m.ID, c.SessionID); ok {
		out.Running, out.StartedAt = true, running.StartedAt.Format(time.RFC3339)
		apierr.WriteJSON(w, out)
		return
	}
	out.Reviewers = s.sessionReviewOptions(ctx, m.ID)
	if c.Starting || c.Status == proto.StatusWorking || c.Status == proto.StatusBlocked {
		apierr.WriteJSON(w, out)
		return
	}
	if err := codereview.FillSessionReviewState(&out, cmp.Or(c.WorkspaceCwd, c.Cwd), func(dir string) (*proto.GitReview, string, error) { return s.reviewChange(ctx, m.ID, dir) }); err != nil {
		apierr.Call(w, err)
		return
	}
	apierr.WriteJSON(w, out)
}

func (s *Service) abortSessionReview(ctx context.Context, e sessionReview, why string) {
	now := time.Now().UTC()
	_ = s.mutateSessionReview(ctx, e.ID, func(v *sessionReview) error {
		if v.State == sessionReviewRunning {
			v.State, v.Error, v.EndedAt = sessionReviewFailed, why, &now
		}
		return nil
	})
	e.State = sessionReviewFailed
	s.publishSoon()
	s.cleanSessionReview(ctx, e)
}

func (s *Service) cleanSessionReview(ctx context.Context, e sessionReview) {
	if e.State == sessionReviewRunning || e.CleanedAt != nil {
		return
	}
	if s.codeReviewCoord().CleanEnded(ctx, s.codeReviewHost(), e.ID, e.MachineID, e.ReviewerID, e.Worktree, assistantwire.CodeReviewCloseSessionStop, "") {
		now := time.Now().UTC()
		_ = s.mutateSessionReview(context.Background(), e.ID, func(v *sessionReview) error {
			v.CleanedAt = &now
			return nil
		})
	}
}
