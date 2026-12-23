package lifecycleapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistant/todo/closeguard"
	"github.com/nwverse/persona/server/internal/assistant/todo/closeguard/closeguardadapt"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

const maxCancelBodyBytes = 16 << 10

// Host supplies the narrow to-do lifecycle seam needed by ServeCancel.
type Host interface {
	TodosReadable(ctx context.Context, w http.ResponseWriter) bool
	CancelAndReply(ctx context.Context, w http.ResponseWriter, r *http.Request, id, reason string, expectedVersion *int64) error
}

// CancelStore is the narrow persistence seam satisfied by *db.DB for direct FSM cancellations.
type CancelStore interface {
	CancelTodo(ctx context.Context, id, reason string, expectedVersion *int64, updatedAt time.Time) (*db.TodoRow, error)
}

// ExecuteCancel runs the guarded DB or store-less cancellation transition and returns the committed row.
func ExecuteCancel(ctx context.Context, store any, id, reason string, expectedVersion *int64, now time.Time, readBase func() (db.TodoRow, bool, bool)) (*db.TodoRow, error) {
	if st, ok := store.(CancelStore); ok {
		return st.CancelTodo(ctx, id, reason, expectedVersion, now)
	}
	row, isConcern, ok := readBase()
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	if err := db.CheckExpectedVersion(expectedVersion, row.StateRevision); err != nil {
		return nil, err
	}
	if isConcern && row.DoneAt == nil {
		return nil, db.ErrConcernUnreported
	}
	row.ProjectCancelled(reason, now)
	return &row, nil
}

// ServeCancel handles POST /api/v1/todos/{id}/cancel and POST /api/v1/tasks/{id}/cancel.
// Full credentials are required; read-only and extension tokens are refused with 403 Forbidden.
func ServeCancel(h Host) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		if !h.TodosReadable(r.Context(), w) {
			return
		}
		var in assistantwire.TodoCancelRequest
		if r.Body != nil {
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCancelBodyBytes)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
		}
		reason := strings.TrimSpace(in.Reason)
		if utf8.RuneCountInString(reason) > db.MaxTodoWaitingOnLen {
			apierr.Write(w, http.StatusBadRequest, assistantwire.ErrTodoCancelReasonTooLong)
			return
		}
		if in.ExpectedVersion != nil && *in.ExpectedVersion < 0 {
			apierr.Write(w, http.StatusBadRequest, db.ErrInvalidExpectedVersion)
			return
		}
		id := r.PathValue("id")
		err := h.CancelAndReply(r.Context(), w, r, id, reason, in.ExpectedVersion)
		if err != nil {
			WriteCancelError(w, r, err)
		}
	}
}

// WriteVersionConflict writes a 409 Conflict JSON body with code "version_conflict" and current_version when err
// unwraps to *db.TodoVersionConflictError.
func WriteVersionConflict(w http.ResponseWriter, err error) bool {
	var vc *db.TodoVersionConflictError
	if !errors.As(err, &vc) {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(assistantwire.TodoVersionConflictReply{
		Message:        vc.Error(),
		Code:           "version_conflict",
		CurrentVersion: vc.CurrentVersion(),
	})
	return true
}

// WriteCloseBlocked writes a 409 Conflict JSON body carrying the structured blockers that prevented closure.
func WriteCloseBlocked(w http.ResponseWriter, code, message string, blockers []assistantwire.TodoCloseBlocker) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(assistantwire.TodoCloseBlockedReply{
		Message:  message,
		Code:     code,
		Blockers: blockers,
	})
}

// WriteCancelError maps cancellation errors to HTTP responses consistently across /todos and /tasks routes.
func WriteCancelError(w http.ResponseWriter, r *http.Request, err error) {
	if WriteVersionConflict(w, err) {
		return
	}
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		routes.WriteTaskItemNotFound(w, r)
	case errors.Is(err, db.ErrInvalidExpectedVersion), errors.Is(err, assistantwire.ErrTodoCancelReasonTooLong):
		apierr.Write(w, http.StatusBadRequest, err)
	case errors.Is(err, db.ErrConcernUnreported):
		apierr.Write(w, http.StatusConflict, err)
	case errors.Is(err, db.ErrTodoWorkspaceReclaiming):
		apierr.WriteCode(w, http.StatusConflict, "todo_workspace_reclaiming", i18n.Err("http-status.conflict"))
	case errors.Is(err, db.ErrTodoStateConflict):
		apierr.WriteCode(w, http.StatusConflict, "state_conflict", err)
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

// ValidateNonCloseForce rejects force or force_reason when a PATCH request is not closing the task (done != true).
func ValidateNonCloseForce(force bool, forceReason string) error {
	if force || strings.TrimSpace(forceReason) != "" {
		return errors.New("force and force_reason are only valid when done is true")
	}
	return nil
}

// WriteEditCommonError handles the shared error mapping for PATCH /api/v1/todos/{id} and PATCH /api/v1/tasks/{id}.
// It returns true when the error was written to w.
func WriteEditCommonError(w http.ResponseWriter, r *http.Request, err error) bool {
	if WriteVersionConflict(w, err) {
		return true
	}
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		routes.WriteTaskItemNotFound(w, r)
	case errors.Is(err, db.ErrConcernUnreported):
		apierr.Write(w, http.StatusConflict, err)
	case errors.Is(err, db.ErrTodoWorkspaceReclaiming):
		apierr.WriteCode(w, http.StatusConflict, "todo_workspace_reclaiming", i18n.Err("http-status.conflict"))
	case errors.Is(err, db.ErrInvalidExpectedVersion), errors.Is(err, db.ErrInvalidTodoWaitingKind),
		errors.Is(err, db.ErrTodoWaitingOnTooLong), errors.Is(err, db.ErrTodoWaitingOnRequiresKind):
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		return false
	}
	return true
}

// ParsePatchRequest decodes and validates the body of PATCH /api/v1/todos/{id} and PATCH /api/v1/tasks/{id}.
// When validation fails it writes the HTTP error to w and returns ok=false.
func ParsePatchRequest(
	w http.ResponseWriter,
	r *http.Request,
	full, curOwnerRequested bool,
	curWaitingKind, curWaitingOn string,
) (edit db.TodoEdit, project *string, partOf, after json.RawMessage, force bool, forceReason string, requireGuard, ok bool) {
	var in struct {
		Title                 *string         `json:"title"`
		Notes                 *string         `json:"notes"`
		Done                  *bool           `json:"done"`
		ExpectedVersion       *int64          `json:"expected_version"`
		Force                 bool            `json:"force"`
		ForceReason           string          `json:"force_reason"`
		RequireCloseGuard     bool            `json:"require_close_guard"`
		Project               *string         `json:"project"`
		PartOf                json.RawMessage `json:"part_of"`
		After                 json.RawMessage `json:"after"`
		RequireAcceptedAfter  *bool           `json:"require_accepted_after"`
		OwnerRequested        *bool           `json:"owner_requested"`
		OwnerPriorityOverride *bool           `json:"owner_priority_override"`
		Responsible           json.RawMessage `json:"responsible"`
		assistantwire.TodoPlanInput
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.ExpectedVersion != nil && *in.ExpectedVersion < 0 {
		apierr.Write(w, http.StatusBadRequest, db.ErrInvalidExpectedVersion)
		return
	}
	if r.Pattern == assistantwire.RouteTaskEdit {
		if err := tododir.RejectPersonalFields(in.TodoPlanInput, false); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	e := db.TodoEdit{Title: in.Title, Notes: in.Notes, Done: in.Done, ExpectedVersion: in.ExpectedVersion}
	if in.RequireAcceptedAfter != nil && !full {
		apierr.Write(w, http.StatusForbidden, errors.New("only the owner can change request prerequisite enforcement"))
		return
	}
	e.RequireAcceptedAfter = in.RequireAcceptedAfter
	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		if t == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("title cannot be empty"))
			return
		}
		e.Title = &t
	}
	if setResp, respVal, err := todolist.ParseResponsiblePatch(in.Responsible); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	} else if setResp {
		e.SetResponsible, e.Responsible = true, respVal
	}
	if err := tododir.EditPlanInput(in.TodoPlanInput, &e); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if override, err := tododir.EditOwnerOverride(full, curOwnerRequested, in.OwnerRequested, in.OwnerPriorityOverride, e.Priority); err != nil {
		apierr.Write(w, http.StatusForbidden, err)
		return
	} else {
		e.OwnerPriorityOverride = override
	}
	waitingKind, waitingOn := curWaitingKind, curWaitingOn
	if e.WaitingKind != nil {
		waitingKind = strings.TrimSpace(*e.WaitingKind)
		if waitingKind == "" && e.WaitingOn == nil {
			waitingOn = ""
		}
	}
	if e.WaitingOn != nil {
		waitingOn = strings.TrimSpace(*e.WaitingOn)
	}
	if err := db.ValidateTodoWaiting(waitingKind, waitingOn); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.ItemType != nil {
		it := strings.TrimSpace(*in.ItemType)
		if err := db.ValidateTodoItemType(it); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		e.ItemType = &it
	}
	return e, in.Project, in.PartOf, in.After, in.Force, in.ForceReason, in.RequireCloseGuard, true
}

// ParseCreatePlan validates the shared POST /api/v1/todos and POST /api/v1/tasks metadata fields.
// On error it writes the HTTP response to w and returns ok=false.
func ParseCreatePlan(
	w http.ResponseWriter,
	core, full bool,
	rawTitle, rawKind string,
	responsible json.RawMessage,
	requireAcceptedAfter, ownerRequested, ownerPriorityOverride *bool,
	planIn assistantwire.TodoPlanInput,
	errRequestGateRoot error,
) (title, kind string, plan db.TodoEdit, ownerReq, ok bool) {
	if core {
		if err := tododir.RejectPersonalFields(planIn, true); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	title = strings.TrimSpace(rawTitle)
	if title == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("title cannot be empty"))
		return
	}
	var err error
	kind, err = tododir.Kind(rawKind)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if setResp, respVal, err := todolist.ParseResponsiblePatch(responsible); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	} else if setResp {
		plan.SetResponsible, plan.Responsible = true, respVal
	}
	if requireAcceptedAfter != nil {
		if !full {
			apierr.Write(w, http.StatusForbidden, errors.New("only the owner can change request prerequisite enforcement"))
			return
		}
		if kind == db.KindConcern && *requireAcceptedAfter {
			apierr.Write(w, http.StatusBadRequest, errRequestGateRoot)
			return
		}
		plan.RequireAcceptedAfter = requireAcceptedAfter
	}
	if err := tododir.EditPlanInput(planIn, &plan); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	prio := ""
	if plan.Priority != nil {
		prio = *plan.Priority
	}
	var ownerOverride bool
	ownerReq, ownerOverride, err = tododir.CreateOwnerProvenance(full, ownerRequested, ownerPriorityOverride, prio)
	if err != nil {
		apierr.Write(w, http.StatusForbidden, err)
		return
	}
	if ownerOverride {
		plan.OwnerPriorityOverride = &ownerOverride
	}
	waitingKind, waitingOn := "", ""
	if plan.WaitingKind != nil {
		waitingKind = strings.TrimSpace(*plan.WaitingKind)
	}
	if plan.WaitingOn != nil {
		waitingOn = strings.TrimSpace(*plan.WaitingOn)
	}
	if err := db.ValidateTodoWaiting(waitingKind, waitingOn); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if core {
		itemType := db.ItemTypeTask
		plan.ItemType = &itemType
	}
	if planIn.ItemType != nil {
		it := strings.TrimSpace(*planIn.ItemType)
		if err := db.ValidateTodoItemType(it); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if core && it == "" {
			it = db.ItemTypeTask
		}
		plan.ItemType = &it
	}
	return title, kind, plan, ownerReq, true
}

// EvaluateAutoClose runs the domain closeguard in automatic mode over the collected commitment blockers.
// It returns true plus a formatted reason when auto-completion must be blocked.
func EvaluateAutoClose(blockers []assistantwire.TodoCloseBlocker) (blocked bool, reason string) {
	if len(blockers) == 0 {
		return false, ""
	}
	var fx autoCloseEffects
	if err := closeguardadapt.Act(closeguard.ModeAuto(), blockers, closeguard.ForceNone(), &fx); err != nil {
		return true, err.Error()
	}
	if !fx.blocked {
		return false, ""
	}
	return true, FormatBlockersSummary(fx.blockers)
}

type autoCloseEffects struct {
	blocked  bool
	blockers []assistantwire.TodoCloseBlocker
}

func (e *autoCloseEffects) Allow() {}
func (e *autoCloseEffects) Warn(bs []assistantwire.TodoCloseBlocker) {
	e.blocked, e.blockers = true, bs
}
func (e *autoCloseEffects) ForceAllowed(ack assistantwire.TodoCloseForceAck) {
	e.blocked, e.blockers = true, ack.Blockers
}
func (e *autoCloseEffects) Block(bs []assistantwire.TodoCloseBlocker) {
	e.blocked, e.blockers = true, bs
}

// FormatBlockersSummary renders a concise single-line summary of active commitment blockers for errors and logs.
func FormatBlockersSummary(blockers []assistantwire.TodoCloseBlocker) string {
	if len(blockers) == 0 {
		return ""
	}
	parts := make([]string, 0, len(blockers))
	for _, b := range blockers {
		if b.Ref != "" {
			parts = append(parts, fmt.Sprintf("%s (%s)", b.Summary, b.Ref))
		} else {
			parts = append(parts, b.Summary)
		}
	}
	return strings.Join(parts, "; ")
}

// EvaluateManualClose runs the domain closeguard for a manual PATCH {done: true} request.
// When blocked, it writes the 409 response directly to w and returns handled=true.
// When force-allowed, forcedReason is the validated trimmed reason and forced=true.
// Warnings contains any active commitments present at close time (for close_warnings in the reply).
func EvaluateManualClose(
	w http.ResponseWriter,
	todoID string,
	owner, requireStrict bool,
	blockers []assistantwire.TodoCloseBlocker,
	force bool,
	forceReason string,
) (forced bool, forcedReason string, warnings []assistantwire.TodoCloseBlocker, handled bool) {
	parsedForce, err := closeguardadapt.ParseForce(force, forceReason)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return false, "", nil, true
	}
	mode := closeguard.ModeManualOwner()
	if !owner || requireStrict {
		mode = closeguard.ModeManualStrict()
	}
	var fx manualCloseEffects
	if err := closeguardadapt.Act(mode, blockers, parsedForce, &fx); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return false, "", nil, true
	}
	if fx.blocked {
		code := "todo_close_blocked"
		if !requireStrict && onlyActiveAgent(fx.blockers) {
			code = "todo_close_active"
		}
		msg := fmt.Sprintf("task %s cannot be closed while active commitments remain: %s", todoID, FormatBlockersSummary(fx.blockers))
		WriteCloseBlocked(w, code, msg, fx.blockers)
		return false, "", nil, true
	}
	return fx.forced, fx.reason, fx.warnings, false
}

func onlyActiveAgent(blockers []assistantwire.TodoCloseBlocker) bool {
	if len(blockers) == 0 {
		return false
	}
	for _, b := range blockers {
		if b.Kind != assistantwire.TodoCloseBlockerActiveAgent {
			return false
		}
	}
	return true
}

type manualCloseEffects struct {
	blocked  bool
	forced   bool
	reason   string
	blockers []assistantwire.TodoCloseBlocker
	warnings []assistantwire.TodoCloseBlocker
}

func (e *manualCloseEffects) Allow() {}
func (e *manualCloseEffects) Warn(bs []assistantwire.TodoCloseBlocker) {
	e.warnings = bs
}
func (e *manualCloseEffects) ForceAllowed(ack assistantwire.TodoCloseForceAck) {
	e.forced, e.reason, e.warnings = true, ack.Reason, ack.Blockers
}
func (e *manualCloseEffects) Block(bs []assistantwire.TodoCloseBlocker) {
	e.blocked, e.blockers = true, bs
}

// CollectCommitmentBlockers gathers active commitment blockers from a to-do's live and persisted state.
// Inputs are already extracted scalar/wire facts so lifecycleapi stays decoupled from the assistant root's internal types.
func CollectCommitmentBlockers(
	activeAgentSummary, activeAgentRef string,
	parkedReason, parkedRef string,
	waitingKind, waitingOn string,
	runtimePhase assistantwire.TaskPhase,
	runtimeWaitReason, runtimeWaitRef string,
	openPRURLs []string,
	externalRun *assistantwire.TodoExternalRun,
	activeWatchCommand string,
) []assistantwire.TodoCloseBlocker {
	var out []assistantwire.TodoCloseBlocker
	if s := strings.TrimSpace(activeAgentSummary); s != "" {
		out = append(out, assistantwire.TodoCloseBlocker{
			Kind:    assistantwire.TodoCloseBlockerActiveAgent,
			Summary: s,
			Ref:     strings.TrimSpace(activeAgentRef),
		})
	}
	switch {
	case strings.TrimSpace(parkedReason) != "":
		out = append(out, assistantwire.TodoCloseBlocker{
			Kind:    assistantwire.TodoCloseBlockerExternalWait,
			Summary: "Waiting: " + strings.TrimSpace(parkedReason),
			Ref:     strings.TrimSpace(parkedRef),
		})
	case strings.TrimSpace(waitingKind) == db.WaitingKindExternal:
		summary := "Waiting on external dependency"
		if on := strings.TrimSpace(waitingOn); on != "" {
			summary = "Waiting on: " + on
		}
		out = append(out, assistantwire.TodoCloseBlocker{
			Kind:    assistantwire.TodoCloseBlockerExternalWait,
			Summary: summary,
		})
	case runtimePhase == assistantwire.TaskPhaseWaiting && strings.TrimSpace(runtimeWaitReason) != "":
		out = append(out, assistantwire.TodoCloseBlocker{
			Kind:    assistantwire.TodoCloseBlockerExternalWait,
			Summary: "Waiting: " + strings.TrimSpace(runtimeWaitReason),
			Ref:     strings.TrimSpace(runtimeWaitRef),
		})
	}
	for _, u := range openPRURLs {
		if trimmed := strings.TrimSpace(u); trimmed != "" {
			out = append(out, assistantwire.TodoCloseBlocker{
				Kind:    assistantwire.TodoCloseBlockerOpenPR,
				Summary: "Open pull request waiting to merge",
				Ref:     trimmed,
			})
		}
	}
	if externalRun != nil && (externalRun.Status == assistantwire.TodoExternalRunStatusRunning || externalRun.Status == assistantwire.TodoExternalRunStatusWaiting) {
		summary := fmt.Sprintf("External run %s (%s) is %s", externalRun.Source, externalRun.RunID, externalRun.Status)
		if s := strings.TrimSpace(externalRun.Summary); s != "" {
			summary = s
		}
		ref := strings.TrimSpace(externalRun.URL)
		if ref == "" {
			ref = string(externalRun.Source) + ":" + string(externalRun.RunID)
		}
		out = append(out, assistantwire.TodoCloseBlocker{
			Kind:    assistantwire.TodoCloseBlockerExternalRun,
			Summary: summary,
			Ref:     ref,
		})
	}
	if cmd := strings.TrimSpace(activeWatchCommand); cmd != "" {
		out = append(out, assistantwire.TodoCloseBlocker{
			Kind:    assistantwire.TodoCloseBlockerActiveWatch,
			Summary: "Active watch wake-up",
			Ref:     cmd,
		})
	}
	return out
}
