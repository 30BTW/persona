package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	orchestrationPolicyKey  = settings.OrchestrationPolicyKey
	maxReworkRoundsKey      = "assistant.max_rework_rounds"
	orchestrationGuided     = settings.OrchestrationGuided
	orchestrationModelLed   = settings.OrchestrationModelLed
	orchestrationAutonomous = settings.OrchestrationAutonomous

	supervisorBacklogLimit     = 5
	scheduledWorkQueueMaxRunes = 800

	backlogHintTaskCooldown = 15 * time.Minute
	backlogHintDirCooldown  = 2 * time.Minute
	backlogHintMaxEntries   = 256
)

type backlogHintStamp struct {
	verdict string
	digest  string
	active  int
	at      time.Time
}

type backlogHintBook struct {
	mu     sync.Mutex
	byTask map[string]backlogHintStamp
	byDir  map[string]backlogHintStamp
}

func orchestrationPolicyOf(v Settings) string {
	return settings.NormalizeOrchestrationPolicy(v.OrchestrationPolicy)
}

func (v Settings) modelLedOn() bool {
	return settings.UsesModelLedOrchestration(v.OrchestrationPolicy)
}

func (s *Service) modelLedOrchestration(ctx context.Context) bool {
	return s.settings(ctx).modelLedOn()
}

func (s *Service) setOrchestrationPolicy(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	policy, err := settings.ValidateOrchestrationPolicyToolWrite(raw)
	if err != nil {
		return nil, err
	}
	before := orchestrationPolicyOf(s.settings(ctx))
	if policy == before {
		return &ownChange{summary: orchestrationPolicyKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, fmt.Errorf("no database on this manager")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string { return settings.OrchestrationPolicyCardText(l, before, policy) },
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.OrchestrationPolicy = policy; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return settings.OrchestrationPolicyAppliedSummary(policy), nil
		},
	}, nil
}

func validMaxReworkRounds(n int) bool {
	return n >= 1 && n <= maxTotalReworkRounds
}

func effectiveMaxReworkRounds(n int) int {
	if n <= 0 {
		return maxReworkRounds
	}
	if n > maxTotalReworkRounds {
		return maxTotalReworkRounds
	}
	return n
}

func maxReworkRoundsOf(v Settings) int {
	if v.MaxReworkRounds == nil {
		return maxReworkRounds
	}
	return effectiveMaxReworkRounds(*v.MaxReworkRounds)
}

func (s *Service) maxReworkRounds(ctx context.Context) int {
	return maxReworkRoundsOf(s.settings(ctx))
}

func (s *Service) setMaxReworkRounds(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var n *int
	if err := json.Unmarshal(raw, &n); err != nil || n == nil || !validMaxReworkRounds(*n) {
		return nil, i18n.Err("assistant-profile.bad_max_rework_rounds", i18n.Args{"max": maxTotalReworkRounds})
	}
	next := *n
	before := s.maxReworkRounds(ctx)
	if next == before {
		return &ownChange{summary: maxReworkRoundsKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, fmt.Errorf("no database on this manager")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_max_rework_rounds", i18n.Args{"before": before, "after": next, "max": maxTotalReworkRounds})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.MaxReworkRounds = &next; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("%s is %d (hard safety cap %d) for subsequent task reviews", maxReworkRoundsKey, next, maxTotalReworkRounds), nil
		},
	}, nil
}

func todoPriorityRank(priority string) int {
	switch strings.ToLower(strings.TrimSpace(priority)) {
	case "high":
		return 0
	case "low":
		return 2
	default:
		return 1
	}
}

func (s *Service) backlogHintTime() time.Time {
	if s.backlogHintNow != nil {
		return s.backlogHintNow()
	}
	return time.Now()
}

func (s *Service) clearBacklogHintForTask(self, todoID string) {
	if strings.TrimSpace(self) == "" || strings.TrimSpace(todoID) == "" {
		return
	}
	s.backlogHints.mu.Lock()
	delete(s.backlogHints.byTask, self+"|"+todoID)
	s.backlogHints.mu.Unlock()
}

func pruneBacklogHintMap(m map[string]backlogHintStamp, incomingKey string, now time.Time, cooldown time.Duration) {
	if _, exists := m[incomingKey]; exists || len(m) < backlogHintMaxEntries {
		return
	}
	for k, v := range m {
		if now.Sub(v.at) >= cooldown {
			delete(m, k)
		}
	}
	for len(m) >= backlogHintMaxEntries {
		oldestKey := ""
		var oldestAt time.Time
		for k, v := range m {
			if oldestKey == "" || v.at.Before(oldestAt) || (v.at.Equal(oldestAt) && k < oldestKey) {
				oldestKey, oldestAt = k, v.at
			}
		}
		if oldestKey == "" {
			break
		}
		delete(m, oldestKey)
	}
}

func (s *Service) allowWaitBacklogHint(self, todoID, verdict, digest string, active int) bool {
	now := s.backlogHintTime()
	taskKey := self + "|" + todoID
	s.backlogHints.mu.Lock()
	defer s.backlogHints.mu.Unlock()
	if prev, ok := s.backlogHints.byTask[taskKey]; ok {
		if prev.verdict == verdict && now.Sub(prev.at) < backlogHintTaskCooldown {
			return false
		}
		if prev.digest == digest && now.Sub(prev.at) < backlogHintDirCooldown {
			return false
		}
	}
	if prev, ok := s.backlogHints.byDir[self]; ok {
		if prev.digest == digest && prev.active == active && now.Sub(prev.at) < backlogHintDirCooldown {
			return false
		}
	}
	if s.backlogHints.byTask == nil {
		s.backlogHints.byTask = map[string]backlogHintStamp{}
	}
	if s.backlogHints.byDir == nil {
		s.backlogHints.byDir = map[string]backlogHintStamp{}
	}
	pruneBacklogHintMap(s.backlogHints.byTask, taskKey, now, backlogHintTaskCooldown)
	pruneBacklogHintMap(s.backlogHints.byDir, self, now, backlogHintDirCooldown)
	stamp := backlogHintStamp{verdict: verdict, digest: digest, active: active, at: now}
	s.backlogHints.byTask[taskKey] = stamp
	s.backlogHints.byDir[self] = stamp
	return true
}

func (s *Service) collectSupervisorBacklog(ctx context.Context, self, excludeTodoID string) ([]Todo, int, int) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, 0, 0
	}
	now := time.Now()
	var taskDir, taskProject string
	if cur, ok := s.todoNow(excludeTodoID); ok {
		taskDir = strings.TrimSpace(cur.DirectionID)
		taskProject = strings.TrimSpace(cur.Project)
	}
	if taskProject == "" && s.isLeader(ctx, self) {
		s.directions.mu.Lock()
		if s.directionsLocked(ctx) {
			if d := s.directions.m[self]; d != nil {
				taskProject = strings.TrimSpace(d.Project)
			}
		}
		s.directions.mu.Unlock()
	}

	s.todos.mu.RLock()
	var candidates []Todo
	for _, todo := range s.todos.todos {
		if todo == nil || todo.ID == excludeTodoID || todo.DoneAt != nil || todo.Cancelled() {
			continue
		}
		if todo.isConcern() || todo.StartError != "" {
			continue
		}
		if todo.SomedayUntil != nil && todo.SomedayUntil.After(now) {
			continue
		}
		if todoHasActiveAgent(*todo) {
			continue
		}
		if todo.Supervision != nil {
			if todo.Supervision.parking() != nil || todo.Supervision.State == reviewNeedsUser || todo.Supervision.Waits != nil {
				continue
			}
		}
		if !todoMatchesSupervisorDirection(*todo, self, taskDir) {
			continue
		}
		candidates = append(candidates, copyTodoLocked(todo))
	}
	s.todos.mu.RUnlock()

	if len(candidates) == 0 {
		return nil, 0, 0
	}

	var ready []Todo
	for _, todo := range candidates {
		readiness, err := s.readTodoReadiness(ctx, todo, PlanTask{}, false)
		if err != nil || !readiness.ready() {
			continue
		}
		ready = append(ready, todo)
	}
	if len(ready) == 0 {
		return nil, 0, 0
	}

	slices.SortFunc(ready, func(a, b Todo) int {
		if pa, pb := todoPriorityRank(a.Priority), todoPriorityRank(b.Priority); pa != pb {
			return pa - pb
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.Before(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})

	active := s.directionInFlight(ctx, self)
	capLimit := s.directionCap(ctx, self, taskProject, s.admissionSettings(ctx))
	return ready, active, capLimit
}

func formatSupervisorBacklogHint(ready []Todo, active, capLimit int, waitVerdict string) string {
	shown := ready
	extra := 0
	if len(shown) > supervisorBacklogLimit {
		extra = len(shown) - supervisorBacklogLimit
		shown = shown[:supervisorBacklogLimit]
	}

	var b strings.Builder
	if capLimit <= 0 {
		fmt.Fprintf(&b, "\nOpen unstarted backlog in this direction (%d ready, active agents %d (unlimited)):", len(ready), active)
	} else {
		fmt.Fprintf(&b, "\nOpen unstarted backlog in this direction (%d ready, active agents %d/%d):", len(ready), active, capLimit)
	}
	for _, todo := range shown {
		title := clip(oneLine(todo.Title), 80)
		if strings.ToLower(strings.TrimSpace(todo.Priority)) == "high" {
			fmt.Fprintf(&b, "\n- [%s] [high] %q", todo.ID, title)
		} else {
			fmt.Fprintf(&b, "\n- [%s] %q", todo.ID, title)
		}
	}
	if extra > 0 {
		fmt.Fprintf(&b, "\n(+%d more ready)", extra)
	}
	if waitVerdict != "" {
		fmt.Fprintf(&b, "\nThis task is now waiting (%s) while direction capacity is open; you may dispatch the next independent ready item now or wait silently.", waitVerdict)
	} else {
		b.WriteString("\nYou may dispatch the next item now or finish silently.")
	}
	return b.String()
}

func backlogHintDigest(ready []Todo) string {
	shown := ready
	if len(shown) > supervisorBacklogLimit {
		shown = shown[:supervisorBacklogLimit]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d:", len(ready))
	for i, todo := range shown {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(todo.ID)
	}
	return b.String()
}

// supervisorBacklogHint returns a compact, read-only summary of ready unstarted
// backlog items and current direction capacity after a task closes in model_led mode.
// It never dispatches work or mutates state.
func (s *Service) supervisorBacklogHint(ctx context.Context, self, closedTodoID string) string {
	if !s.modelLedOrchestration(ctx) || strings.TrimSpace(self) == "" {
		return ""
	}
	s.clearBacklogHintForTask(self, closedTodoID)
	ready, active, capLimit := s.collectSupervisorBacklog(ctx, self, closedTodoID)
	if len(ready) == 0 {
		return ""
	}
	return formatSupervisorBacklogHint(ready, active, capLimit, "")
}

// supervisorBacklogHintOnWait surfaces ready independent backlog items under model_led
// when a task transitions to parked or needs_user and direction concurrency still has headroom.
// A non-positive cap means unlimited concurrency and always has headroom. Deduplicates repeated
// per-task and per-direction transitions to avoid spam.
func (s *Service) supervisorBacklogHintOnWait(ctx context.Context, self, todoID, verdict string) string {
	if !s.modelLedOrchestration(ctx) || strings.TrimSpace(self) == "" {
		return ""
	}
	if verdict != reviewParked && verdict != reviewNeedsUser {
		return ""
	}
	ready, active, capLimit := s.collectSupervisorBacklog(ctx, self, todoID)
	if len(ready) == 0 || capLimit > 0 && active >= capLimit {
		return ""
	}
	if !s.allowWaitBacklogHint(self, todoID, verdict, backlogHintDigest(ready), active) {
		return ""
	}
	return formatSupervisorBacklogHint(ready, active, capLimit, verdict)
}

func todoMatchesSupervisorDirection(t Todo, self, closedDir string) bool {
	if t.Supervision != nil && t.Supervision.Supervisor != "" {
		return t.Supervision.Supervisor == self
	}
	if t.Origin == self {
		return true
	}
	if t.DirectionID != "" && (t.DirectionID == self || (closedDir != "" && t.DirectionID == closedDir)) {
		return true
	}
	return false
}

// scheduledWorkQueueBlock builds a read-only <persona-work-queue> summary bounded
// to at most scheduledWorkQueueMaxRunes runes for scheduled rounds in model_led mode.
func (s *Service) scheduledWorkQueueBlock(ctx context.Context, sessionID string) string {
	if !s.modelLedOrchestration(ctx) {
		return ""
	}
	_ = s.ensureTodosLoaded(ctx)

	type activeItem struct {
		id        string
		title     string
		createdAt time.Time
	}
	var active []activeItem
	s.todos.mu.RLock()
	for _, todo := range s.todos.todos {
		if todo == nil || todo.DoneAt != nil || todo.Cancelled() || directionIdle(todo) {
			continue
		}
		if !todoHasActiveAgent(*todo) {
			continue
		}
		active = append(active, activeItem{
			id:        todo.ID,
			title:     clip(oneLine(todo.Title), 48),
			createdAt: todo.CreatedAt,
		})
	}
	s.todos.mu.RUnlock()
	slices.SortFunc(active, func(a, b activeItem) int {
		if !a.createdAt.Equal(b.createdAt) {
			if a.createdAt.Before(b.createdAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.id, b.id)
	})

	type queuedItem struct {
		id       string
		title    string
		machine  string
		path     string
		queuedAt time.Time
	}
	var queued []queuedItem
	for _, p := range s.queueCandidatePlans(ctx) {
		if p.State != planStarted {
			continue
		}
		for _, pt := range p.Tasks {
			if pt.Queue == nil || pt.Queue.Key != workspaceQueueKey {
				continue
			}
			machine := pt.Machine
			path := pt.Cwd
			if pt.Queue.Workspace != nil {
				if pt.Queue.Workspace.Machine != "" {
					machine = pt.Queue.Workspace.Machine
				}
				if pt.Queue.Workspace.Path != "" {
					path = pt.Queue.Workspace.Path
				}
			}
			queued = append(queued, queuedItem{
				id:       pt.TodoID,
				title:    clip(oneLine(pt.Title), 44),
				machine:  machine,
				path:     path,
				queuedAt: pt.Queue.QueuedAt,
			})
		}
	}
	slices.SortFunc(queued, func(a, b queuedItem) int {
		if !a.queuedAt.Equal(b.queuedAt) {
			if a.queuedAt.Before(b.queuedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.id, b.id)
	})

	var resLines []string
	if defs, err := s.resourceDefinitions(ctx); err == nil && len(defs) > 0 {
		for _, d := range defs {
			snap := s.resourceMirror(ctx, d.ID)
			switch {
			case snap.Queue != nil:
				slots := snap.Queue.Slots
				if slots <= 0 {
					slots = d.Capacity
				}
				resLines = append(resLines, fmt.Sprintf("%s %d/%d running, %d waiting", d.ID, len(snap.Queue.Running), slots, len(snap.Queue.Waiting)))
			case snap.Unknown:
				resLines = append(resLines, fmt.Sprintf("%s unknown (cap %d)", d.ID, d.Capacity))
			default:
				resLines = append(resLines, fmt.Sprintf("%s idle (cap %d)", d.ID, d.Capacity))
			}
		}
	}

	var lines []string
	if len(active) == 0 {
		lines = append(lines, "Active tasks: 0")
	} else {
		var parts []string
		limit := min(len(active), 5)
		for _, it := range active[:limit] {
			parts = append(parts, fmt.Sprintf("[%s] %q", it.id, it.title))
		}
		line := fmt.Sprintf("Active tasks (%d): %s", len(active), strings.Join(parts, "; "))
		if len(active) > limit {
			line += fmt.Sprintf(" (+%d more)", len(active)-limit)
		}
		lines = append(lines, line)
	}
	if len(queued) == 0 {
		lines = append(lines, "Workspace queue: 0")
	} else {
		var parts []string
		limit := min(len(queued), 4)
		for _, it := range queued[:limit] {
			loc := strings.Trim(strings.Join([]string{it.machine, it.path}, ":"), ":")
			if loc != "" {
				parts = append(parts, fmt.Sprintf("[%s] %q (%s)", it.id, it.title, loc))
			} else {
				parts = append(parts, fmt.Sprintf("[%s] %q", it.id, it.title))
			}
		}
		line := fmt.Sprintf("Workspace queue (%d): %s", len(queued), strings.Join(parts, "; "))
		if len(queued) > limit {
			line += fmt.Sprintf(" (+%d more)", len(queued)-limit)
		}
		lines = append(lines, line)
	}
	if len(resLines) > 0 {
		lines = append(lines, "Shared resources: "+strings.Join(resLines, "; "))
	}

	const openTag = "<persona-work-queue>\n"
	const closeTag = "\n</persona-work-queue>"
	body := strings.Join(lines, "\n")
	maxBody := scheduledWorkQueueMaxRunes - utf8.RuneCountInString(openTag) - utf8.RuneCountInString(closeTag)
	if utf8.RuneCountInString(body) > maxBody {
		runes := []rune(body)
		if maxBody > 3 {
			body = string(runes[:maxBody-3]) + "..."
		} else if maxBody > 0 {
			body = string(runes[:maxBody])
		} else {
			body = ""
		}
	}
	return openTag + body + closeTag
}
