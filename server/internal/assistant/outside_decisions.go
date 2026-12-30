package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Outside decisions (#8235): an authorized script or extension raises the same
// rich owner decision as a supervisor, without holding a model turn or an Agent
// session open. Every request gets a backing to-do row because the existing web
// and native cards answer a to-do ask. Naming todo_id makes that row a piece of
// the named request; it never replaces an ask already on the request itself.
//
// The acceptance book holds the open card. acceptance.OutsideDecision holds the caller's
// durable view beside it, atomically saved by saveAcceptErrLocked. Answers are
// returned to this caller, never relayed to an Agent or answered by the
// assistant. In particular decide_yourself is a fixed answer for the caller to
// act on, not permission for Persona to choose on the owner's behalf.

type outsideCaller struct {
	key, name string
	kind      assistantwire.OutsideDecisionSourceKind
}

type outsideFailure struct {
	status int
	code   string
	err    error
}

func (e *outsideFailure) Error() string { return e.err.Error() }
func (e *outsideFailure) Unwrap() error { return e.err }

func outsideErr(status int, code string, err error) error {
	return &outsideFailure{status: status, code: code, err: err}
}

var errOutsideDecisionPending = i18n.Err("assistant-todos.outside_decision_pending")

func outsideView(rec *acceptance.OutsideDecision, waits bool) assistantwire.OutsideDecision {
	a := &rec.Ask
	out := assistantwire.OutsideDecision{
		ID: assistantwire.OutsideDecisionID(rec.ID), TodoID: wireids.TodoID(rec.TodoID),
		AskTodoID: wireids.TodoID(rec.AskTodoID), State: assistantwire.OutsideDecisionPending,
		Source: assistantwire.OutsideDecisionSource{Kind: assistantwire.OutsideDecisionSourceKind(rec.SourceKind), Name: rec.SourceName},
		Title:  a.Reason, Background: a.OutsideBackground, WhyOwner: a.WhyOwner, Recommend: a.Recommend,
		CostOfWaiting: fullCostOfWaiting(a), Reversible: a.Reversible, Default: defaultNever, CreatedAt: a.AskedAt,
	}
	for i, o := range a.Options {
		out.Options = append(out.Options, assistantwire.OutsideDecisionOption{ID: assistantwire.OutsideDecisionOptionID(o.ID), Label: o.Label, LeadsTo: fullOptionLeadsTo(a, i)})
	}
	if a.DefaultAllowed && a.Reversible && !acceptance.NeverDefault(a.WhyOwner) && !a.Deadline.IsZero() && (a.DueAt.IsZero() && !waits || a.ByDefault) {
		out.Default = defaultTaken
		out.Deadline = a.Deadline
	}
	if !a.WithdrawnAt.IsZero() {
		out.State = assistantwire.OutsideDecisionWithdrawn
		out.WithdrawnAt = a.WithdrawnAt
	} else if !a.AcceptedAt.IsZero() {
		out.State = assistantwire.OutsideDecisionAnswered
	}
	if a.OutsideAnswer != nil {
		answer := *a.OutsideAnswer
		out.Answer = &answer
	}
	return out
}

func (s *Service) outsideReply(ctx context.Context, rec *acceptance.OutsideDecision, inserted bool) assistantwire.OutsideDecisionReply {
	view := outsideView(rec, s.directionDecisionWaits(ctx, rec.Ask.WhyOwner))
	if rec.Action != nil {
		receipt := rec.Action.Receipt
		view = assistantwire.OutsideDecision{ID: view.ID, AskTodoID: view.AskTodoID, State: view.State, CreatedAt: view.CreatedAt}
		return assistantwire.OutsideDecisionReply{Decision: &view, Receipt: &receipt, Inserted: inserted}
	}
	return assistantwire.OutsideDecisionReply{Decision: &view, Inserted: inserted}
}

func outsideErrorReply(err error) assistantwire.OutsideDecisionReply {
	var failure *outsideFailure
	if errors.As(err, &failure) {
		return assistantwire.OutsideDecisionReply{Code: failure.code, Error: failure.err.Error()}
	}
	return assistantwire.OutsideDecisionReply{Code: "store_unavailable", Error: err.Error()}
}

// normalizeOutsideDecision applies the supervisor's complete-decision rules,
// including moving the recommended option first. The caller's background and
// reversibility are additional required facts; allow_default only controls the
// automatic deadline, never whether a reversible answer is one tap.
func normalizeOutsideDecision(in assistantwire.OutsideDecisionRequest) (reviewDecision, string, bool, string, error) {
	if in.Reversible == nil {
		return reviewDecision{}, "", false, "", outsideErr(http.StatusBadRequest, "invalid_decision", errors.New("reversible is required"))
	}
	reversible := *in.Reversible
	in.Title = textfmt.StripTerminalEscapes(in.Title)
	in.Background = textfmt.StripTerminalEscapes(in.Background)
	in.WhyOwner = textfmt.StripTerminalEscapes(in.WhyOwner)
	in.Recommend = textfmt.StripTerminalEscapes(in.Recommend)
	in.CostOfWaiting = textfmt.StripTerminalEscapes(in.CostOfWaiting)
	seenIDs := make(map[string]bool, len(in.Options))
	for i := range in.Options {
		in.Options[i].Label = textfmt.StripTerminalEscapes(in.Options[i].Label)
		in.Options[i].LeadsTo = textfmt.StripTerminalEscapes(in.Options[i].LeadsTo)
		id := string(in.Options[i].ID)
		if id == "" {
			continue
		}
		if strings.TrimSpace(id) != id || len(id) > 64 || seenIDs[id] {
			return reviewDecision{}, "", false, "", outsideErr(http.StatusBadRequest, "invalid_decision", errors.New("option ids must be unique, trimmed and at most 64 characters"))
		}
		for _, r := range id {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.' {
				continue
			}
			return reviewDecision{}, "", false, "", outsideErr(http.StatusBadRequest, "invalid_decision", errors.New("option ids use only ASCII letters, digits, '.', '_' and '-'"))
		}
		seenIDs[id] = true
	}
	// An existing exact label keeps its legacy meaning. Otherwise recommend may
	// name the stable id while the owner sees and answers the localized label.
	labelRecommended := false
	for _, option := range in.Options {
		labelRecommended = labelRecommended || option.Label == in.Recommend
	}
	if !labelRecommended {
		for _, option := range in.Options {
			if option.ID != "" && string(option.ID) == in.Recommend {
				in.Recommend = option.Label
				break
			}
		}
	}
	options := make([]DecisionOption, 0, len(in.Options))
	for _, o := range in.Options {
		options = append(options, DecisionOption{ID: assistantwire.TodoDecisionOptionID(o.ID), Label: o.Label, LeadsTo: o.LeadsTo})
	}
	d, err := readDecision(in.WhyOwner, in.Title, in.Recommend, in.CostOfWaiting, options)
	if err != nil {
		return reviewDecision{}, "", false, "", outsideErr(http.StatusBadRequest, "invalid_decision", err)
	}
	seen := make(map[string]bool, len(d.Options))
	for _, option := range d.Options {
		// Owner replies and polling identify an option by label. Use the same
		// whitespace/punctuation-insensitive comparison as exactDecisionOption.
		key := strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) || unicode.IsPunct(r) {
				return -1
			}
			return r
		}, option.Label)
		if seen[key] {
			return reviewDecision{}, "", false, "", outsideErr(http.StatusBadRequest, "invalid_decision",
				errors.New("option labels must be distinct ignoring whitespace and punctuation"))
		}
		seen[key] = true
	}
	background := clip(oneLine(in.Background), 500)
	if background == "" {
		return reviewDecision{}, "", false, "", outsideErr(http.StatusBadRequest, "invalid_decision", errors.New("background is required"))
	}
	if strings.Contains(in.Ref, "#") || utf8.RuneCountInString(in.Ref) > decisionRefMax {
		return reviewDecision{}, "", false, "", outsideErr(http.StatusBadRequest, "invalid_decision",
			fmt.Errorf("ref must be at most %d characters without '#'", decisionRefMax))
	}
	allowDefault := in.AllowDefault == nil || *in.AllowDefault
	in.TodoID = wireids.TodoID(strings.TrimSpace(string(in.TodoID)))
	in.Ref = strings.TrimSpace(in.Ref)
	in.Title, in.Background, in.WhyOwner = d.Reason, background, d.WhyOwner
	in.Recommend, in.CostOfWaiting, in.Options = d.Recommend, cmp.Or(d.CostOfWaitingFull, d.CostOfWaiting), nil
	for i, o := range d.Options {
		in.Options = append(in.Options, assistantwire.OutsideDecisionOption{
			ID:      assistantwire.OutsideDecisionOptionID(o.ID),
			Label:   o.Label,
			LeadsTo: fullOptionLeadsToSlice(d.Options, d.OptionLeadsFull, i),
		})
	}
	in.AllowDefault = &allowDefault
	in.Reversible = &reversible
	raw, _ := json.Marshal(in)
	if d.EvidenceDetail != "" {
		raw = append(raw, 0)
		raw = append(raw, d.EvidenceDetail...)
	}
	sum := sha256.Sum256(raw)
	return d, background, allowDefault, hex.EncodeToString(sum[:]), nil
}

// raiseOutsideDecision persists the complete owner-facing ask before sending
// its push. The HTTP request or local CLI returns after that work, never after
// an owner answer. A caller ref makes a lost create response safe to retry.
func (s *Service) raiseOutsideDecision(ctx context.Context, caller *outsideCaller, in assistantwire.OutsideDecisionRequest) (acceptance.OutsideDecision, bool, error) {
	var action *acceptance.OutsideAction
	if len(in.TypedAction) != 0 {
		var err error
		in, action, err = s.prepareOutsideAction(ctx, json.RawMessage(in.TypedAction))
		if err != nil {
			return acceptance.OutsideDecision{}, false, err
		}
	}
	d, background, allowDefault, fingerprint, err := normalizeOutsideDecision(in)
	if err != nil {
		return acceptance.OutsideDecision{}, false, err
	}
	if action != nil {
		fingerprint = action.Digest
		in.Ref = "action#" + in.Ref
	}
	callerCopy := *caller
	callerCopy.name = clip(oneLine(textfmt.StripTerminalEscapes(callerCopy.name)), 80)
	if callerCopy.name == "" {
		callerCopy.name = "Outside caller"
	}
	caller = &callerCopy
	rec, raised, err := s.accept.RaiseOutside(ctx, caller.key, strings.TrimSpace(in.Ref), fingerprint,
		&outsideRaise{s: s, caller: caller, in: in, d: d, background: background, fingerprint: fingerprint, allowDefault: allowDefault, action: action})
	if err != nil || !raised {
		return rec, false, outsideStoreErr(err)
	}
	s.askChanged(ctx)
	if _, err := s.pushDecisionErr(ctx, rec.AskTodoID); err != nil {
		// The durable card is already raised. A push transport failure must not
		// turn a successful create into a retry that asks the owner twice.
		s.logf("outside decision %s: initial push: %v", rec.ID, err)
	}
	return rec, true, nil
}

// outsideRaise is one checked request, for the book to open the to-do that shows it.
type outsideRaise struct {
	s                       *Service
	caller                  *outsideCaller
	in                      assistantwire.OutsideDecisionRequest
	d                       reviewDecision
	background, fingerprint string
	allowDefault            bool
	action                  *acceptance.OutsideAction
}

func (o *outsideRaise) Open(ctx context.Context) (none acceptance.OutsideDecision, _ error) {
	s, caller, in, d, background, action, allowDefault := o.s, o.caller, o.in, o.d, o.background, o.action, o.allowDefault
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return none, outsideErr(http.StatusServiceUnavailable, "store_unavailable", err)
	}
	todoID := strings.TrimSpace(string(in.TodoID))
	origin := ""
	if todoID != "" {
		parent, ok := s.todoNow(todoID)
		switch {
		case !ok:
			return none, outsideErr(http.StatusNotFound, "todo_not_found", db.ErrTodoNotFound)
		case parent.DoneAt != nil:
			return none, outsideErr(http.StatusConflict, "todo_closed", errors.New("the to-do is closed"))
		default:
			origin = parent.Origin
		}
	}

	now := time.Now().UTC()
	id := "odc_" + randomHex(8)
	askTodoID := acceptance.OutsideTaskPrefix + randomHex(8)
	// This row is the decision's one owner-facing home, not a quiet background
	// round: it must be in Needs-you lists and badges. NoCard below only keeps
	// the Lark retry from adding another card; the explicit decide push follows.
	row := db.TodoRow{ID: askTodoID, Title: d.Reason, Notes: background, CreatedAt: now, UpdatedAt: now,
		Origin: origin, PartOf: todoID}
	if _, err := s.insertTodo(ctx, row); err != nil {
		var piece *pieceError
		if errors.As(err, &piece) || errors.Is(err, db.ErrTodoNotFound) {
			return none, outsideErr(http.StatusBadRequest, "invalid_todo", err)
		}
		return none, outsideErr(http.StatusServiceUnavailable, "store_unavailable", err)
	}
	a := acceptance.Ask{Conclusion: true, Outcome: acceptance.OutcomeDecide, Headline: d.Headline, Reason: d.Reason,
		EvidenceDetail: d.EvidenceDetail, Recommend: d.Recommend,
		AskedAt: now, NoCard: true, WhyOwner: d.WhyOwner, Options: d.Options, OptionLeadsFull: d.OptionLeadsFull,
		CostOfWaiting: d.CostOfWaiting, CostOfWaitingFull: d.CostOfWaitingFull,
		Reversible: *in.Reversible, OutsideID: id, OutsideSource: caller.name, OutsideKind: string(caller.kind),
		OutsideBackground: background, DefaultAllowed: allowDefault, From: &assistantwire.TodoDecisionOrigin{At: now, ByAssistant: true}}
	if allowDefault && a.Reversible && !acceptance.NeverDefault(a.WhyOwner) && !s.directionDecisionWaits(ctx, a.WhyOwner) {
		a.Deadline = now.Add(decisionDefaultAfter)
	}
	if action != nil {
		action.Receipt.CreatedAt = now
	}
	return acceptance.OutsideDecision{ID: id, Caller: caller.key, Ref: strings.TrimSpace(in.Ref), Fingerprint: o.fingerprint, Action: action,
		TodoID: todoID, AskTodoID: askTodoID, SourceKind: string(caller.kind), SourceName: caller.name, Ask: a}, nil
}

func (o *outsideRaise) Remove(ctx context.Context, rec *acceptance.OutsideDecision) {
	if err := o.s.removeTodo(ctx, rec.AskTodoID); err != nil {
		o.s.logf("outside decision %s: clean up an unsaved backing to-do: %v", rec.ID, err)
	}
}

// outsideStoreErr is err of the book as the routes and the CLI answer it.
func outsideStoreErr(err error) error {
	switch {
	case err == nil || errors.As(err, new(*outsideFailure)):
		return err
	case errors.Is(err, acceptance.ErrOutsideRef):
		return outsideErr(http.StatusConflict, "decision_ref_conflict", err)
	case errors.Is(err, acceptance.ErrOutsideNotFound):
		return outsideErr(http.StatusNotFound, "decision_not_found", err)
	case errors.Is(err, acceptance.ErrOutsideClosed):
		return outsideErr(http.StatusConflict, "decision_closed", err)
	}
	return outsideErr(http.StatusServiceUnavailable, "store_unavailable", err)
}

func (s *Service) outsideForCaller(ctx context.Context, caller *outsideCaller, id string) (acceptance.OutsideDecision, error) {
	rec, err := s.accept.OutsideFor(ctx, caller.key, id)
	return rec, outsideStoreErr(err)
}

func (s *Service) withdrawOutsideDecision(ctx context.Context, caller *outsideCaller, id string) (acceptance.OutsideDecision, error) {
	rec, withdrawn, err := s.accept.WithdrawOutside(ctx, caller.key, id)
	if withdrawn {
		s.askChanged(ctx)
		s.todoPushOver(rec.AskTodoID)
		s.closeOutsideBacking(ctx, rec.AskTodoID)
	}
	return rec, outsideStoreErr(err)
}

// answerOutside records one owner/default answer without any Agent or
// supervisor delivery. Its caller has the backing row's turn.
func (s *Service) answerOutside(ctx context.Context, id, asked string, answer assistantwire.OutsideDecisionAnswer, byDefault bool) (acceptResult, error) {
	a, err := s.askRound(ctx, id, asked)
	if err != nil || a == nil {
		return acceptResult{}, err
	}
	cp, rec, ok, err := s.accept.AnswerOutside(ctx, id, a.AskedAt, answer, byDefault)
	if err != nil || !ok {
		return acceptResult{}, err
	}
	s.askChanged(ctx)
	s.updateAskCards(ctx, id, cp)
	if answer.Response != respondExplainFirst {
		s.todoPushOver(id)
		s.recordOutsideDecision(ctx, id, &cp)
		s.closeOutsideBacking(ctx, id)
		s.handoffDecided(ctx, rec.Caller, rec.Ref, cp.OutsideAnswer.Option)
	}
	return acceptSucceeded(), nil
}

// recordOutsideDecision keeps the ordinary to-do decision history too. The
// caller's polling answer is already durable; a failure here is logged rather
// than rolling the owner's answered card back.
func (s *Service) recordOutsideDecision(ctx context.Context, id string, a *acceptance.Ask) {
	if a.OutsideAnswer == nil || a.OutsideAnswer.Response != "" {
		return
	}
	choice := a.OutsideAnswer.Option
	if a.OutsideAnswer.Text != "" {
		choice = a.OutsideAnswer.Text
	}
	if choice == "" {
		return
	}
	st := s.todoDB()
	if st == nil {
		return
	}
	at := decisionNow()
	row := db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: id, Question: a.Reason,
		Choice: decisionText(choice), Source: db.DecisionManual, CreatedAt: at}
	if a.ByDefault {
		row.Source, row.Reason = db.DecisionAgent, askround.DefaultReason(s.botLang(ctx), s.location(ctx), a.Deadline)
	}
	if ok, err := s.insertDecision(ctx, st, row); err != nil {
		s.logf("outside decision %s: record answer: %v", a.OutsideID, err)
	} else if ok {
		s.decisionsChanged(ctx, id, at)
	}
}

func isOutsideStoreError(err error) bool {
	return errors.Is(err, acceptance.ErrStore) || errors.Is(err, acceptance.ErrOutsideStore)
}

// outsideWithdrawnByClose tells the cards and the caller of the decision that the owner's close c withdrew.
func (s *Service) outsideWithdrawnByClose(ctx context.Context, c *acceptance.OutsideClosing) {
	if rec, ok := c.Withdrawn(); ok {
		s.askChanged(ctx)
		s.updateAskCards(ctx, rec.AskTodoID, rec.Ask)
		s.todoPushOver(rec.AskTodoID)
		s.handoffDecided(ctx, rec.Caller, rec.Ref, "")
	}
}

// withdrawOutsideForOwnerBacking lets a direct owner to-do delete dismiss a pending outside decision.
func (s *Service) withdrawOutsideForOwnerBacking(ctx context.Context, id string) error {
	c, err := s.accept.CloseOutside(ctx, id)
	if err != nil {
		return err
	}
	err = c.Withdraw(ctx)
	c.End()
	s.outsideWithdrawnByClose(ctx, c)
	return err
}

func (s *Service) closeOutsideBacking(ctx context.Context, id string) {
	t, ok := s.todoNow(id)
	if !ok || t.DoneAt != nil {
		return
	}
	now := time.Now().UTC()
	done := true
	_, err := s.markTodo(ctx, id, func(st todoStore) (*db.TodoRow, error) {
		return st.UpdateTodo(ctx, id, nil, nil, &done, now)
	}, func(row *db.TodoRow) error {
		row.DoneAt, row.UpdatedAt = &now, now
		row.StateRevision++
		return nil
	})
	if err != nil && !errors.Is(err, db.ErrTodoNotFound) {
		s.logf("outside decision backing to-do %s: close: %v", id, err)
	}
}

func outsideHTTPCaller(r *http.Request) (*outsideCaller, error) {
	if fullRole(r) {
		return &outsideCaller{key: "full", kind: assistantwire.OutsideDecisionSourceKindApp, name: "Persona"}, nil
	}
	if r.Header.Get(RoleHeader) == roleExtension {
		ext := strings.TrimSpace(r.Header.Get(ExtensionHeader))
		if ext == "" {
			return nil, outsideErr(http.StatusBadRequest, "extension_unknown", errors.New("extension unknown"))
		}
		return &outsideCaller{key: "extension:" + ext, kind: assistantwire.OutsideDecisionSourceKindExtension, name: ext}, nil
	}
	return nil, outsideErr(http.StatusForbidden, "forbidden", i18n.ErrEnglish("http-status.forbidden"))
}

func writeOutsideError(w http.ResponseWriter, err error) {
	var failure *outsideFailure
	if errors.As(err, &failure) {
		writeTypedNothing(w, failure.status, failure.code, failure.err)
		return
	}
	if errors.Is(err, acceptance.ErrStore) {
		writeTypedNothing(w, http.StatusServiceUnavailable, "store_unavailable", err)
		return
	}
	apierr.Write(w, http.StatusInternalServerError, err)
}

func (s *Service) outsideDecisionRoutes() {
	s.handle("POST /api/v1/decisions", lifecycleapi.ServeOutsideDecisionCreate(
		func(r *http.Request, in assistantwire.OutsideDecisionRequest) (any, error) {
			caller, err := outsideHTTPCaller(r)
			if err != nil {
				return nil, err
			}
			rec, inserted, err := s.raiseOutsideDecision(r.Context(), caller, in)
			if err != nil {
				return nil, err
			}
			return s.outsideReply(r.Context(), &rec, inserted), nil
		},
		func(w http.ResponseWriter) {
			writeTypedNothing(w, http.StatusBadRequest, "invalid_decision", errActionRequest)
		},
		writeOutsideError,
	))
	byID := func(fn func(context.Context, *outsideCaller, string) (acceptance.OutsideDecision, error)) http.HandlerFunc {
		return lifecycleapi.ServeOutsideDecisionByID(func(r *http.Request, id string) (any, error) {
			caller, err := outsideHTTPCaller(r)
			if err != nil {
				return nil, err
			}
			rec, err := fn(r.Context(), caller, id)
			if err != nil {
				return nil, err
			}
			return s.outsideReply(r.Context(), &rec, false), nil
		}, writeOutsideError)
	}
	s.handle("GET /api/v1/decisions/{id}", byID(s.outsideForCaller))
	s.handle("POST /api/v1/decisions/{id}/withdraw", byID(s.withdrawOutsideDecision))
}

var errActionRequest = errors.New("invalid action request")
var actionTodoPattern = lazyre.New(`^todo_[A-Za-z0-9_-]{1,80}$`)

func nodeActionEnvelope(params json.RawMessage) bool {
	var fields map[string]json.RawMessage
	_, err := ownercard.CanonicalAction(params)
	return err == nil && json.Unmarshal(params, &fields) == nil && fields["decision"] != nil
}

func (s *Service) prepareOutsideAction(ctx context.Context, raw json.RawMessage) (assistantwire.OutsideDecisionRequest, *acceptance.OutsideAction, error) {
	var empty assistantwire.OutsideDecisionRequest
	bad := outsideErr(http.StatusBadRequest, "invalid_action", errActionRequest)
	canonical, err := ownercard.CanonicalAction(raw)
	if err != nil {
		return empty, nil, bad
	}
	target, priority, key, version, ok := lifecycleapi.ParseOutsideActionPayload(raw, actionTodoPattern.MatchString)
	if !ok {
		return empty, nil, bad
	}
	if !s.accept.TakesActions() {
		return empty, nil, outsideErr(http.StatusServiceUnavailable, "store_unavailable", acceptance.ErrOutsideStore)
	}
	action := &acceptance.OutsideAction{Target: target, Priority: priority, Digest: ownercard.ActionDigest(canonical),
		Receipt: assistantwire.ActionReceipt{Status: "pending", ExpectedVersion: version}}
	ask := actionDecision(s.botLang(ctx), action)
	ask.Ref = ownercard.ActionDigest([]byte(key))
	return ask, action, nil
}

func actionDecision(lang i18n.Lang, a *acceptance.OutsideAction) assistantwire.OutsideDecisionRequest {
	return lifecycleapi.ActionDecisionRequest(lang, a.Target, a.Priority, a.Receipt.ExpectedVersion)
}
