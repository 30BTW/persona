package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// Extension visibility for assistant conversations and feeds (#10941, #12216): GET /api/v1/assistant filters
// conversations by category-based policy (extensionViewConversations), feeds answer 404 when hidden
// (feedHiddenFromExtension), and visible feeds/briefs/Today cards filter items fail-closed by todo/session visibility.

// errNoSuchConversation is the feed's 404 to an extension's token, as /sessions answers it for a chat it is not shown.
var errNoSuchConversation = i18n.Err("hub-deleted_sessions.unknown")

// todoFeedKinds are the feed's kinds about one to-do, by its id in ref (tasks.go). feedAnswered is one too, never shown.
var todoFeedKinds = []string{feedTask, feedReceipt, feedRouted, feedReport, feedReview, feedStartRemedy}

// extensionViewConversations filters list (GET /api/v1/assistant) for an extension's token by the same category-based
// policy as trackConversations and feedHiddenFromExtension, failing closed on placeholders with unknown space.
func (s *Service) extensionViewConversations(ctx context.Context, list []proto.Session) []proto.Session {
	return slices.DeleteFunc(list, func(c proto.Session) bool {
		if sp := runSpace(c); sp != "" && s.extensionHides(ctx, sp) {
			return true
		}
		return s.extensionHidesConversation(ctx, c)
	})
}

// feedHiddenFromExtension: an extension's token is not shown conversation id's feed: one of a space hidden from
// extensions, or one whose space cannot be told. One noted in such a space is one whatever a computer lists under its
// id now; else one a computer lists (the assistant's, the one the main conversation is routed to, the one it was
// opened on) as the assistant's conversation or in such a space, by its space or its directory; else as
// conversationSpace tells it (its note, a task leader's agent, the record of its deletion). A session started under
// the id in a terminal (a resume of an id its computer has no transcript of) is not the conversation the feed is of
// (#10941).
func (s *Service) feedHiddenFromExtension(ctx context.Context, id string) bool {
	if _, _, leader := parseLeaderRef(id); !leader {
		if s.extensionHides(ctx, s.notedSpaces(ctx, []string{id})[id]) {
			return true
		}
		if m := s.conversationMachine(ctx, id, ""); m != "" {
			if c, ok := s.session(ctx, m, id); ok {
				if hidden := s.extensionHides(ctx, runSpace(c)); hidden {
					return true
				}
				if s.isAssistantRow(c) && !(s.isLogicalOfflineRow(c) && c.Space == "" && c.Cwd == "") &&
					s.spaceMachineAllowed(ctx, s.settings(ctx), m, id) {
					return false
				}
			}
		}
	}
	space, known := s.conversationSpace(ctx, id)
	return !known || s.extensionHides(ctx, space)
}

// extBriefAcceptRow preserves the runtime "handled" annotation added by presentBriefAcceptance
// while filtering a brief feed item's accept rows for an extension caller (#12216).
type extBriefAcceptRow struct {
	modapi.BriefBodyRow
	Handled bool `json:"handled,omitempty"`
}

// extBriefBody is modapi.BriefBody with extBriefAcceptRow on Accept so filtering keeps the
// "handled" field while leaving unknown future sections out until explicitly reviewed (#12216).
type extBriefBody struct {
	DeferredSupervision []modapi.BriefDeferredSupervision `json:"deferred_supervision,omitempty"`
	Contributions       []modapi.RoutineContribution      `json:"contributions,omitempty"`
	NorthStar           modapi.BriefBodyNorthStar         `json:"north_star"`
	Confirmations       modapi.BriefConfirmations         `json:"confirmations"`
	Title               string                            `json:"title"`
	At                  time.Time                         `json:"at"`
	Hours               int                               `json:"hours"`
	WaitingUnknown      bool                              `json:"waiting_unknown,omitempty"`
	Waiting             []modapi.BriefBodyRow             `json:"waiting"`
	Done                []modapi.BriefBodyDone            `json:"done"`
	DoneTotal           int                               `json:"done_total"`
	Failed              []modapi.BriefFailure             `json:"failed"`
	FailedTotal         int                               `json:"failed_total"`
	Accept              []extBriefAcceptRow               `json:"accept"`
	Later               []modapi.BriefBodyRow             `json:"later,omitempty"`
	LaterTotal          int                               `json:"later_total,omitempty"`
	Progress            []modapi.BriefBodyProgress        `json:"progress"`
	ProgressTotal       int                               `json:"progress_total"`
	Directions          []modapi.BriefDirection           `json:"directions,omitempty"`
	DisabledRoutines    []modapi.BriefDisabledRoutine     `json:"disabled_routines,omitempty"`
	Notice              string                            `json:"notice,omitempty"`
	Setup               []modapi.BriefSetupSuggestion     `json:"setup,omitempty"`
	PRFollowups         []modapi.BriefPRFollowup          `json:"pr_followups,omitempty"`
}

// extensionFeed is what of a feed's items and of the plans they name (feedPlans) an extension's token is shown, and
// which of the task cards worked out from them (above). One read (todosHidden) decides every to-do the items, their
// message cards, the plans and the digest rows name; a plan is judged as it is now and as its item keeps it.
func (s *Service) extensionFeed(ctx context.Context, items []FeedItem, plans map[string]*TaskPlan) ([]FeedItem, map[string]*TaskPlan, func(TaskCard) bool) {
	aboutTodo := func(it FeedItem) bool {
		return slices.Contains(todoFeedKinds, it.Kind) || it.Kind == feedNotice && it.Ref != ""
	}
	messageTodo := func(it FeedItem) string {
		var c MessageCard
		_ = json.Unmarshal(it.Body, &c)
		return c.TodoID
	}
	itemPlan := func(it FeedItem) *TaskPlan {
		var b struct {
			Plan *TaskPlan `json:"plan"`
		}
		_ = json.Unmarshal(it.Body, &b)
		return b.Plan
	}
	var ids []string
	planTodos := func(p *TaskPlan) {
		for _, t := range p.Tasks {
			ids = append(ids, t.TodoID)
		}
	}

	var f *extFeedDigestFilter
	needFilter := func() *extFeedDigestFilter {
		if f == nil {
			f = &extFeedDigestFilter{
				s:             s,
				ctx:           ctx,
				sessionsByM:   map[string]map[string]proto.Session{},
				sessionOkByM:  map[string]bool{},
				ixRecords:     map[string]*db.InteractionRecord{},
				ixLoaded:      map[string]bool{},
				sessionTodos:  map[[2]string][]string{},
				dirHidden:     map[string]bool{},
				routineHidden: map[string]bool{},
			}
		}
		return f
	}

	todayBodies := map[int]todayBody{}
	briefBodies := map[int]extBriefBody{}
	for idx, it := range items {
		switch {
		case aboutTodo(it):
			ids = append(ids, it.Ref)
		case it.Kind == feedMessage:
			ids = append(ids, messageTodo(it))
		case it.Kind == feedPlan:
			if p := itemPlan(it); p != nil {
				planTodos(p)
			}
		case it.Kind == feedToday:
			var b todayBody
			if len(it.Body) > 0 && json.Unmarshal(it.Body, &b) == nil {
				todayBodies[idx] = b
				needFilter().collectTodayTodos(b, &ids)
			}
		case it.Kind == modapi.FeedKindBrief:
			var b extBriefBody
			if len(it.Body) > 0 && json.Unmarshal(it.Body, &b) == nil {
				briefBodies[idx] = b
				needFilter().collectBriefTodos(b, &ids)
			}
		}
	}
	for _, p := range plans {
		planTodos(p)
	}

	todosLoaded := false
	if len(ids) > 0 || f != nil {
		todosLoaded = s.ensureTodosLoaded(ctx) == nil
	}
	if f != nil {
		f.todosLoaded = todosLoaded
		if todosLoaded {
			f.collectSessionHolders(&ids)
		}
	}

	ids = slices.DeleteFunc(ids, func(id string) bool { return id == "" })
	slices.Sort(ids)
	ids = slices.Compact(ids)
	hidden := map[string]bool{} // none judged when the to-dos cannot be read: none shown
	if len(ids) > 0 && todosLoaded {
		hidden = s.todosHidden(ctx, ids, nil)
	}
	todoShown := func(id string) bool {
		h, judged := hidden[id]
		return judged && !h
	}
	if f != nil {
		f.todoShown = todoShown
	}
	planShown := func(p *TaskPlan) bool {
		return p != nil && !slices.ContainsFunc(p.Tasks, func(t PlanTask) bool {
			return t.TodoID != "" && !todoShown(t.TodoID) || s.extensionHides(ctx, identity.SpaceAt(t.Cwd))
		})
	}

	shownPlans := make(map[string]*TaskPlan, len(plans))
	for id, p := range plans {
		if planShown(p) {
			shownPlans[id] = p
		}
	}
	planItems := map[string]bool{} // the plans whose items it is shown
	out := make([]FeedItem, 0, len(items))
	for idx, it := range items {
		// A report-only routine stores its provider digest as an ordinary notice for older
		// clients. Give it the same extension visibility as the structured brief item.
		if it.Kind == feedNotice && strings.HasPrefix(it.ID, routineContributionNoticePrefix) {
			continue
		}
		var shown bool
		switch {
		case aboutTodo(it):
			shown = todoShown(it.Ref)
		case it.Kind == feedMessage:
			shown = todoShown(messageTodo(it))
		case it.Kind == feedPlan:
			now, ok := plans[it.Ref]
			shown = planShown(itemPlan(it)) && (!ok || planShown(now))
			planItems[it.Ref] = planItems[it.Ref] || shown
		case it.Kind == feedNotice, it.Kind == feedInboxSuggestion:
			shown = true // the conversation's own: a line the manager writes, an Inbox item handed to it
		case it.Kind == views.FeedView:
			// The conversation passed feedHiddenFromExtension and its feed snapshot already serves
			// views, view_actions and view_blocks; keep non-health live view items aligned (#12216).
			shown = it.Ref != "" && !extensionViewHidden(it.Ref)
		case it.Kind == feedToday:
			if b, ok := todayBodies[idx]; ok {
				if raw, ok := f.filterTodayBody(b); ok {
					it.Body = raw
					shown = true
				}
			}
		case it.Kind == modapi.FeedKindBrief:
			if b, ok := briefBodies[idx]; ok {
				if raw, ok := f.filterBriefBody(it.Ref, b); ok {
					it.Body = raw
					shown = true
				}
			}
		}
		if shown {
			out = append(out, it)
		}
	}
	cardShown := func(c TaskCard) bool {
		if c.TodoID != "" {
			return todoShown(c.TodoID)
		}
		return planItems[c.PlanID] // a task of a plan not started yet: only of a plan whose item is shown
	}
	return out, shownPlans, cardShown
}

// extFeedDigestFilter filters feedToday and feedBrief rows fail-closed for extension callers (#12216).
type extFeedDigestFilter struct {
	s           *Service
	ctx         context.Context
	todosLoaded bool
	todoShown   func(string) bool

	sessionsByM  map[string]map[string]proto.Session
	sessionOkByM map[string]bool

	pendingLoaded bool
	pendingByID   map[string]proto.Interaction
	ixRecords     map[string]*db.InteractionRecord
	ixLoaded      map[string]bool

	laterLoaded bool
	laterOK     bool
	laterTodo   map[string]string

	scheduleLoaded  bool
	scheduleOK      bool
	routineSessions map[string]string

	sessionRefs  [][2]string
	sessionTodos map[[2]string][]string

	dirHidden     map[string]bool
	routineHidden map[string]bool
}

func (f *extFeedDigestFilter) addSessionRef(machine, session string) {
	if machine != "" && session != "" {
		f.sessionRefs = append(f.sessionRefs, [2]string{machine, session})
	}
}

func (f *extFeedDigestFilter) collectTodayTodos(b todayBody, ids *[]string) {
	for _, r := range b.Done {
		*ids = append(*ids, string(r.ID))
	}
	for _, r := range b.PendingReview {
		*ids = append(*ids, string(r.ID))
	}
	for _, r := range b.Waiting {
		*ids = append(*ids, string(r.ID))
	}
	for _, r := range b.Failed {
		if r.Kind == assistantwire.TodayFailureKindTask {
			*ids = append(*ids, string(r.ID))
		}
	}
}

func (f *extFeedDigestFilter) collectBriefTodos(b extBriefBody, ids *[]string) {
	for _, r := range b.Waiting {
		f.addSessionRef(r.MachineID, r.SessionID)
		if rec := f.lookupInteraction(r.ID); rec != nil {
			f.addSessionRef(rec.Interaction.MachineID, rec.Interaction.SessionID)
		}
	}
	for _, r := range b.Accept {
		*ids = append(*ids, r.ID)
	}
	for _, r := range b.Done {
		*ids = append(*ids, r.ID)
	}
	for _, r := range b.Progress {
		*ids = append(*ids, r.ID)
	}
	for _, r := range b.Failed {
		if r.Kind == "task" {
			*ids = append(*ids, r.ID)
		}
	}
	for _, r := range b.DeferredSupervision {
		*ids = append(*ids, string(r.TodoID))
	}
	for _, r := range b.PRFollowups {
		*ids = append(*ids, r.TodoID)
	}
	if len(b.Later) > 0 {
		f.ensureLaterLoaded()
		for _, r := range b.Later {
			f.addSessionRef(r.MachineID, r.SessionID)
			if tid := f.laterTodo[r.ID]; tid != "" {
				*ids = append(*ids, tid)
			}
		}
	}
	for _, d := range b.Directions {
		for _, w := range d.Waits {
			if w.TodoID != "" {
				*ids = append(*ids, w.TodoID)
			}
			if w.InteractionID != "" {
				if rec := f.lookupInteraction(w.InteractionID); rec != nil {
					f.addSessionRef(rec.Interaction.MachineID, rec.Interaction.SessionID)
				}
			}
		}
	}
	for _, src := range b.Confirmations.Sources {
		if src.TodoID != "" {
			*ids = append(*ids, src.TodoID)
		}
		f.addSessionRef(src.MachineID, src.SessionID)
	}
}

func (f *extFeedDigestFilter) collectSessionHolders(ids *[]string) {
	if len(f.sessionRefs) == 0 {
		return
	}
	want := make(map[[2]string]bool, len(f.sessionRefs))
	for _, ref := range f.sessionRefs {
		want[ref] = true
	}
	f.s.todos.mu.RLock()
	for id, t := range f.s.todos.todos {
		for _, a := range t.Agents {
			ref := [2]string{a.MachineID, a.SessionID}
			if want[ref] {
				f.sessionTodos[ref] = append(f.sessionTodos[ref], id)
				*ids = append(*ids, id)
			}
		}
	}
	f.s.todos.mu.RUnlock()
}

func (f *extFeedDigestFilter) ensureLaterLoaded() {
	if f.laterLoaded {
		return
	}
	f.laterLoaded = true
	f.laterTodo = map[string]string{}
	b := &f.s.later
	b.mu.Lock()
	err := f.s.loadLaterLocked(f.ctx)
	if err == nil {
		f.laterOK = true
		for _, a := range b.asks {
			if a.ID != "" && a.TodoID != "" {
				f.laterTodo[a.ID] = a.TodoID
			}
		}
	}
	b.mu.Unlock()
}

func (f *extFeedDigestFilter) ensureScheduleLoaded() {
	if f.scheduleLoaded {
		return
	}
	f.scheduleLoaded = true
	f.routineSessions = map[string]string{}
	sc, err := f.s.schedule().LockedSchedule(f.ctx)
	if err != nil {
		return
	}
	f.scheduleOK = true
	for _, t := range sc.Tasks {
		f.routineSessions[t.ID] = t.SessionID
	}
	sc.Mu.Unlock()
}

func (f *extFeedDigestFilter) lookupInteraction(id string) *db.InteractionRecord {
	if id == "" {
		return nil
	}
	if !f.pendingLoaded {
		f.pendingLoaded = true
		f.pendingByID = map[string]proto.Interaction{}
		for _, ix := range f.s.pendingInteractions() {
			f.pendingByID[ix.ID] = ix
		}
	}
	if ix, ok := f.pendingByID[id]; ok {
		return &db.InteractionRecord{Interaction: ix}
	}
	if f.ixLoaded[id] {
		return f.ixRecords[id]
	}
	f.ixLoaded[id] = true
	st, ok := f.s.store().(interactionRecorder)
	if !ok {
		return nil
	}
	rec, err := st.InteractionRecord(f.ctx, id)
	if err != nil {
		return nil
	}
	f.ixRecords[id] = rec
	return rec
}

func (f *extFeedDigestFilter) sessionShown(machine, session string) bool {
	if machine == "" || session == "" || !f.todosLoaded {
		return false
	}
	for _, tid := range f.sessionTodos[[2]string{machine, session}] {
		if !f.todoShown(tid) {
			return false
		}
	}
	if space := f.s.notedSpaces(f.ctx, []string{session})[session]; f.s.extensionHides(f.ctx, space) {
		return false
	}
	if !f.sessionOkByM[machine] {
		f.sessionOkByM[machine] = true
		if list, err := f.s.sessions(f.ctx, machine); err == nil {
			byID := make(map[string]proto.Session, len(list))
			for _, c := range list {
				byID[c.SessionID] = c
			}
			f.sessionsByM[machine] = byID
		}
	}
	if c, ok := f.sessionsByM[machine][session]; ok {
		if f.s.extensionHides(f.ctx, runSpace(c)) {
			return false
		}
		if f.s.isLogicalOfflineRow(c) {
			sp, known := f.s.logicalRowSpace(f.ctx, c)
			return known && !f.s.extensionHides(f.ctx, sp)
		}
		return true
	}
	space, known := f.s.conversationSpace(f.ctx, session)
	return known && !f.s.extensionHides(f.ctx, space)
}

func (f *extFeedDigestFilter) interactionShown(id string) bool {
	rec := f.lookupInteraction(id)
	if rec == nil {
		return false
	}
	if f.s.extensionHidesInteraction(f.ctx, *rec) {
		return false
	}
	ix := rec.Interaction
	if ix.SessionID != "" && !f.sessionShown(ix.MachineID, ix.SessionID) {
		return false
	}
	return true
}

func (f *extFeedDigestFilter) conversationShown(id string) bool {
	if id == "" {
		return false
	}
	if hidden, ok := f.dirHidden[id]; ok {
		return !hidden
	}
	hidden := f.s.feedHiddenFromExtension(f.ctx, id)
	f.dirHidden[id] = hidden
	return !hidden
}

func (f *extFeedDigestFilter) routineShown(id string) bool {
	if id == "" {
		return false
	}
	if hidden, ok := f.routineHidden[id]; ok {
		return !hidden
	}
	f.ensureScheduleLoaded()
	if !f.scheduleOK {
		f.routineHidden[id] = true
		return false
	}
	sid := f.routineSessions[id]
	hidden := sid == "" || !f.conversationShown(sid)
	f.routineHidden[id] = hidden
	return !hidden
}

func (f *extFeedDigestFilter) laterRowShown(row modapi.BriefBodyRow) bool {
	f.ensureLaterLoaded()
	if !f.laterOK {
		return false
	}
	if tid := f.laterTodo[row.ID]; tid != "" {
		if !f.todoShown(tid) {
			return false
		}
		if row.MachineID == "" && row.SessionID == "" {
			return true
		}
	}
	return f.sessionShown(row.MachineID, row.SessionID)
}

func (f *extFeedDigestFilter) filterTodayBody(b todayBody) (json.RawMessage, bool) {
	filterTasks := func(in []todayTask) []todayTask {
		if len(in) == 0 {
			return nil
		}
		var out []todayTask
		for _, r := range in {
			if f.todoShown(string(r.ID)) {
				out = append(out, r)
			}
		}
		return out
	}
	b.Done = filterTasks(b.Done)
	b.PendingReview = filterTasks(b.PendingReview)
	b.Waiting = filterTasks(b.Waiting)
	if len(b.Failed) > 0 {
		var kept []todayFailed
		dropped := 0
		for _, r := range b.Failed {
			ok := false
			switch r.Kind {
			case assistantwire.TodayFailureKindTask:
				ok = f.todoShown(string(r.ID))
			case assistantwire.TodayFailureKindRoutine:
				ok = f.routineShown(string(r.ID))
			}
			if ok {
				kept = append(kept, r)
			} else {
				dropped++
			}
		}
		b.Failed = kept
		b.FailedTotal = max(0, b.FailedTotal-dropped)
	}
	raw, err := json.Marshal(b)
	return raw, err == nil
}

func (f *extFeedDigestFilter) filterBriefBody(ref string, b extBriefBody) (json.RawMessage, bool) {
	if ref != "" {
		f.ensureScheduleLoaded()
		if f.scheduleOK {
			if sid, exists := f.routineSessions[ref]; exists && sid != "" && !f.conversationShown(sid) {
				return nil, false
			}
		}
	}
	// Provider contributions carry external/other-provider digests and stay hidden from extension feeds.
	b.Contributions = nil

	waiting := make([]modapi.BriefBodyRow, 0, len(b.Waiting))
	for _, r := range b.Waiting {
		if f.interactionShown(r.ID) && (r.MachineID == "" && r.SessionID == "" || f.sessionShown(r.MachineID, r.SessionID)) {
			waiting = append(waiting, r)
		}
	}
	b.Waiting = waiting

	accept := make([]extBriefAcceptRow, 0, len(b.Accept))
	for _, r := range b.Accept {
		if f.todoShown(r.ID) {
			accept = append(accept, r)
		}
	}
	b.Accept = accept

	done := make([]modapi.BriefBodyDone, 0, len(b.Done))
	droppedDone := 0
	for _, r := range b.Done {
		if f.todoShown(r.ID) {
			done = append(done, r)
		} else {
			droppedDone++
		}
	}
	b.Done = done
	b.DoneTotal = max(0, b.DoneTotal-droppedDone)

	progress := make([]modapi.BriefBodyProgress, 0, len(b.Progress))
	droppedProgress := 0
	for _, r := range b.Progress {
		if f.todoShown(r.ID) {
			progress = append(progress, r)
		} else {
			droppedProgress++
		}
	}
	b.Progress = progress
	b.ProgressTotal = max(0, b.ProgressTotal-droppedProgress)

	failed := make([]modapi.BriefFailure, 0, len(b.Failed))
	droppedFailed := 0
	for _, r := range b.Failed {
		ok := false
		switch r.Kind {
		case "task":
			ok = f.todoShown(r.ID)
		case "routine":
			ok = f.routineShown(r.ID)
		}
		if ok {
			failed = append(failed, r)
		} else {
			droppedFailed++
		}
	}
	b.Failed = failed
	b.FailedTotal = max(0, b.FailedTotal-droppedFailed)

	if len(b.Later) > 0 {
		var later []modapi.BriefBodyRow
		droppedLater := 0
		for _, r := range b.Later {
			if f.laterRowShown(r) {
				later = append(later, r)
			} else {
				droppedLater++
			}
		}
		b.Later = later
		b.LaterTotal = max(0, b.LaterTotal-droppedLater)
	}

	if len(b.DeferredSupervision) > 0 {
		var deferred []modapi.BriefDeferredSupervision
		for _, r := range b.DeferredSupervision {
			if f.todoShown(string(r.TodoID)) {
				deferred = append(deferred, r)
			}
		}
		b.DeferredSupervision = deferred
	}

	if len(b.PRFollowups) > 0 {
		var fups []modapi.BriefPRFollowup
		for _, r := range b.PRFollowups {
			if f.todoShown(r.TodoID) {
				fups = append(fups, r)
			}
		}
		b.PRFollowups = fups
	}

	if len(b.DisabledRoutines) > 0 {
		var disabled []modapi.BriefDisabledRoutine
		for _, r := range b.DisabledRoutines {
			if f.routineShown(r.ID) {
				disabled = append(disabled, r)
			}
		}
		b.DisabledRoutines = disabled
	}

	if len(b.Directions) > 0 {
		var dirs []modapi.BriefDirection
		for _, d := range b.Directions {
			if !f.conversationShown(d.ID) {
				continue
			}
			var waits []modapi.BriefWait
			for _, w := range d.Waits {
				if w.TodoID == "" && w.InteractionID == "" {
					continue
				}
				if w.TodoID != "" && !f.todoShown(w.TodoID) {
					continue
				}
				if w.InteractionID != "" && !f.interactionShown(w.InteractionID) {
					continue
				}
				waits = append(waits, w)
			}
			d.Waits = waits
			dirs = append(dirs, d)
		}
		b.Directions = dirs
	}

	sources := make([]modapi.BriefConfirmationCount, 0, len(b.Confirmations.Sources))
	for _, src := range b.Confirmations.Sources {
		if src.TodoID != "" && !f.todoShown(src.TodoID) {
			continue
		}
		if !f.sessionShown(src.MachineID, src.SessionID) {
			continue
		}
		sources = append(sources, src)
	}
	b.Confirmations.Sources = sources

	raw, err := json.Marshal(b)
	return raw, err == nil
}

// extensionViewHidden keeps health-prefixed live cards out of extension feed items, views and view_actions
// even if one were ever stored against an otherwise visible conversation (#12216).
func extensionViewHidden(id string) bool {
	return strings.HasPrefix(id, healthhost.CardPrefix)
}
