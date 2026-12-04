package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autopull"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Opt-in idle/night-shift direction autopull and low-watermark repository replenishment
// for model_led orchestration. Core state, persistence, turn-mark tracking, policy checks,
// prompt builders, and self-check projection live in server/internal/assistant/autopull.

const (
	autopullIdleDirectionsKey          = autopull.IdleDirectionsKey
	autopullReplenishIdleDirectionsKey = autopull.ReplenishIdleDirectionsKey
	autopullReplenishStateKey          = autopull.ReplenishStateKey
	autopullQuietHeldReason            = autopull.QuietHeldReason
	autopullReplenishMarker            = autopull.ReplenishMarker
	autopullDefaultDirectionCap        = autopull.DefaultDirectionCap
	autopullMaxBookEntries             = autopull.MaxBookEntries
	autopullMaxAncestorDepth           = autopull.MaxAncestorDepth
)

type autopullDirectionTodos struct {
	ready               []Todo
	openCount           int
	restOrExternalCount int
	hasPendingDecision  bool
}

type autopullDirection struct {
	id           string
	name         string
	project      string
	machine      string
	boundMachine string
}

type autopullPendingSnapshot struct {
	sessions map[string]bool
	todos    map[string]bool
	cards    []proto.Interaction
}

func autopullIdleDirectionsOf(v Settings) bool {
	return v.AutopullIdleDirections != nil && *v.AutopullIdleDirections
}

func autopullReplenishIdleDirectionsOf(v Settings) bool {
	return v.AutopullReplenishIdleDirections != nil && *v.AutopullReplenishIdleDirections
}

func (v Settings) autopullIdleDirectionsActive() bool {
	return v.modelLedOn() && autopullIdleDirectionsOf(v)
}

func (v Settings) autopullReplenishIdleDirectionsActive() bool {
	return v.autopullIdleDirectionsActive() && autopullReplenishIdleDirectionsOf(v)
}

func (s *Service) autopullIdleDirectionsEnabled(ctx context.Context) bool {
	return s.settings(ctx).autopullIdleDirectionsActive()
}

func (s *Service) setAutopullReplenishIdleDirections(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var val *bool
	if err := json.Unmarshal(raw, &val); err != nil || val == nil {
		return nil, i18n.Err("assistant-profile.bad_autopull_replenish_idle_directions")
	}
	next := *val
	before := autopullReplenishIdleDirectionsOf(s.settings(ctx))
	if next == before {
		return &ownChange{summary: autopullReplenishIdleDirectionsKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, fmt.Errorf("no database on this manager")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_autopull_replenish_idle_directions", i18n.Args{
				"before": fmt.Sprint(before),
				"after":  fmt.Sprint(next),
			})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error {
				b := next
				v.AutopullReplenishIdleDirections = &b
				return nil
			}); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("%s is %v (active only when %s is %s, auto_supervision_mode is %s, and %s is true)",
				autopullReplenishIdleDirectionsKey, next, orchestrationPolicyKey, orchestrationModelLed, supervisionModeAll, autopullIdleDirectionsKey), nil
		},
	}, nil
}

func (s *Service) setAutopullIdleDirections(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var val *bool
	if err := json.Unmarshal(raw, &val); err != nil || val == nil {
		return nil, i18n.Err("assistant-profile.bad_autopull_idle_directions")
	}
	next := *val
	before := autopullIdleDirectionsOf(s.settings(ctx))
	if next == before {
		return &ownChange{summary: autopullIdleDirectionsKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, fmt.Errorf("no database on this manager")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_autopull_idle_directions", i18n.Args{
				"before": fmt.Sprint(before),
				"after":  fmt.Sprint(next),
			})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error {
				b := next
				v.AutopullIdleDirections = &b
				return nil
			}); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("%s is %v (active only when %s is %s)", autopullIdleDirectionsKey, next, orchestrationPolicyKey, orchestrationModelLed), nil
		},
	}, nil
}

func (s *Service) autopullCanonMachine(machine string) string {
	machine = strings.TrimSpace(machine)
	if machine == "" {
		return ""
	}
	return s.canonical(machine)
}

func (s *Service) autopullNow() time.Time { return s.autopull.Now() }

func (s *Service) recordAutopullReplenishTodoCreated(ctx context.Context, dirID, todoID string) {
	s.autopull.RecordReplenishTodoCreated(ctx, s.store(), s.logf, dirID, todoID)
}

func (s *Service) recordAutopullReplenishTodoDeleted(ctx context.Context, t Todo, now time.Time) {
	var supervisor string
	var supUpdated time.Time
	if t.Supervision != nil {
		supervisor = t.Supervision.Supervisor
		supUpdated = t.Supervision.UpdatedAt
	}
	ev := autopull.NewDeletedTodoEvent(
		t.ID, t.Notes, t.DirectionID, supervisor, t.Origin,
		t.DoneAt != nil && !t.Cancelled() && t.DoneBy != db.DoneByCancelled && t.StartError == "",
		t.Cancelled() || t.CancelledAt != nil || t.DoneBy == db.DoneByCancelled || (t.Supervision != nil && t.Supervision.State == reviewCancelled),
		t.CancelledAt, t.DoneAt, supUpdated, t.UpdatedAt, t.CreatedAt,
	)
	s.autopull.RecordReplenishTodoDeleted(ctx, s.store(), s.logf, ev, now)
}

func appendAutopullReplenishMarker(notes string) string { return autopull.AppendReplenishMarker(notes) }

func (s *Service) onAutopullTurnWorking(machine, sessionID string, wokeByTask bool) {
	s.autopull.OnTurnWorking(s.autopullCanonMachine(machine), sessionID, wokeByTask)
}

func (s *Service) onAutopullTurnEndSeen(machine, sessionID string, background bool) {
	s.autopull.OnTurnEndSeen(s.autopullCanonMachine(machine), sessionID, background)
}

func (s *Service) holdAutopullQuietTurn(machine, sessionID string) {
	s.autopull.HoldQuietTurn(s.autopullCanonMachine(machine), sessionID)
}

func (s *Service) clearAutopullStaleTurns(machine, sessionID string) {
	s.autopull.ClearStaleTurns(s.autopullCanonMachine(machine), sessionID)
}

func (s *Service) pruneAutopullGoneTurns(machine string, list []proto.Session) {
	s.autopull.PruneGoneTurns(s.autopullCanonMachine(machine), list)
}

func (s *Service) markAutopullReplenishTurn(machine, sessionID string, now time.Time) {
	s.autopull.MarkReplenishTurn(s.autopullCanonMachine(machine), sessionID, now)
}

func (s *Service) clearAutopullReplenishTurn(machine, sessionID string) {
	s.autopull.ClearReplenishTurn(s.autopullCanonMachine(machine), sessionID)
}

func (s *Service) autopullReplenishTurnActive(machine, sessionID string) bool {
	return s.autopull.ReplenishTurnActive(s.autopullCanonMachine(machine), sessionID)
}

func (s *Service) markAutopullQuietTurn(machine, sessionID string, now time.Time) {
	s.autopull.MarkQuietTurn(s.autopullCanonMachine(machine), sessionID, now)
}

func (s *Service) clearAutopullQuietTurn(machine, sessionID string) {
	s.autopull.ClearQuietTurn(s.autopullCanonMachine(machine), sessionID)
}

func (s *Service) autopullQuietTurnActive(machine, sessionID string) bool {
	return s.autopull.QuietTurnActive(s.autopullCanonMachine(machine), sessionID)
}

func (s *Service) consumeAutopullQuietTurn(machine, sessionID string) bool {
	return s.autopull.ConsumeQuietTurn(s.autopullCanonMachine(machine), sessionID)
}

// autopullIdleDirectionsLoop runs the bounded periodic sweep until ctx ends.
func (s *Service) autopullIdleDirectionsLoop(ctx context.Context) {
	t := time.NewTicker(s.autopull.Interval())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.runAutopullTick(ctx)
		}
	}
}

// runAutopullTick runs one tick within autopull.TickTimeout. A panic in it is a defect and is not recovered here, as in the
// other loops the schedule starts (archguard's recover-site rule); EndTick still clears the running flag.
func (s *Service) runAutopullTick(ctx context.Context) {
	tickCtx, cancel := context.WithTimeout(ctx, autopull.TickTimeout)
	defer cancel()
	s.autopullIdleDirectionsTick(tickCtx)
}

func autopullDirIDs(dirs []autopullDirection) []string {
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		out = append(out, d.id)
	}
	return out
}

func autopullTodoPreviews(ready []Todo) []autopull.TodoPreview {
	out := make([]autopull.TodoPreview, 0, len(ready))
	for _, td := range ready {
		out = append(out, autopull.NewTodoPreview(td.ID, td.Title, td.Priority))
	}
	return out
}

// autopullIdleDirectionsTick performs one bounded, fail-closed sweep of active
// directions and quietly wakes at most maxPerTick idle leaders with open capacity
// and unattended-eligible ready to-dos (or opt-in low-watermark repo replenishment).
func (s *Service) autopullIdleDirectionsTick(ctx context.Context) int {
	if ctx.Err() != nil {
		return 0
	}
	cfg := s.settings(ctx)
	if !cfg.autopullIdleDirectionsActive() {
		return 0
	}
	if s.supervisionMode(ctx) != supervisionModeAll || s.hello(ctx).Assistant.Standby {
		return 0
	}

	now, cooldown, maxPerTick, startCursor, ok := s.autopull.BeginTick()
	if !ok {
		return 0
	}
	nextCursor := startCursor
	defer func() { s.autopull.EndTick(nextCursor) }()

	replenishEnabled := autopullReplenishIdleDirectionsOf(cfg)
	replenishStateReady := true
	if replenishEnabled {
		replenishStateReady = s.autopull.EnsureReplenishLoaded(ctx, s.store(), s.logf)
	}

	dirs, loaded := s.autopullActiveDirections(ctx, cfg)
	if !loaded {
		return 0
	}
	activeSet := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		activeSet[d.id] = true
	}
	s.autopull.PruneCooldowns(ctx, s.store(), s.logf, activeSet, now)
	if len(dirs) == 0 {
		nextCursor = 0
		s.autopull.RecordSweep(now, assistantwire.SelfCheckAutopullNoReadyTodos, nil)
		return 0
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return 0
	}

	devices := s.devices(ctx)
	reachable := make(map[string]Device, len(devices))
	for _, d := range devices {
		if d.Reachable && d.ID != "" {
			reachable[s.canonical(d.ID)] = d
		}
	}
	if len(reachable) == 0 {
		s.autopull.RecordGlobalSweep(now, autopullDirIDs(dirs), assistantwire.SelfCheckAutopullLeaderOffline)
		return 0
	}

	sessionsByMachine, sessionReadOK := s.autopullMachineSessions(ctx, devices)
	if s.autopullUsageLimitActive(ctx, now, sessionsByMachine) {
		s.autopull.RecordGlobalSweep(now, autopullDirIDs(dirs), assistantwire.SelfCheckAutopullQuotaLimit)
		return 0
	}

	admCfg := s.admissionSettings(ctx)
	headroomByMachine := s.autopullMachineHeadroomMap(ctx, admCfg, devices, sessionsByMachine, sessionReadOK)
	if len(headroomByMachine) == 0 {
		s.autopull.RecordGlobalSweep(now, autopullDirIDs(dirs), assistantwire.SelfCheckAutopullNoHeadroom)
		return 0
	}

	pending := s.autopullPendingCards()
	present := s.ownersPresent(now)
	quietWindow, inQuietHours := autopullInQuietHours(cfg, now)
	replenishMaxPerTick := s.autopull.ReplenishMaxPerTickLimit()

	start := startCursor % len(dirs)
	if start < 0 {
		start = 0
	}
	woken := 0
	replenishWoken := 0
	dirOutcomes := make(map[string]assistantwire.SelfCheckAutopullOutcome, len(dirs))
	var firstSkip assistantwire.SelfCheckAutopullOutcome
	recordSkip := func(dirID string, outcome assistantwire.SelfCheckAutopullOutcome) {
		dirOutcomes[dirID] = outcome
		if firstSkip == "" {
			firstSkip = outcome
		}
	}

	for offset := 0; offset < len(dirs); offset++ {
		if ctx.Err() != nil {
			break
		}
		idx := (start + offset) % len(dirs)
		dir := dirs[idx]
		if woken >= maxPerTick {
			recordSkip(dir.id, assistantwire.SelfCheckAutopullTickCap)
			continue
		}
		if s.autopull.InCooldown(dir.id, now, cooldown) {
			recordSkip(dir.id, assistantwire.SelfCheckAutopullCooldown)
			continue
		}
		canonDirMachine := s.canonical(dir.machine)
		if _, online := reachable[canonDirMachine]; !online || !sessionReadOK[canonDirMachine] {
			recordSkip(dir.id, assistantwire.SelfCheckAutopullLeaderOffline)
			continue
		}
		if s.autopullLeaderPolicyBlocked(ctx, dir.machine, dir.id) {
			recordSkip(dir.id, assistantwire.SelfCheckAutopullPolicyBlocked)
			continue
		}
		active := s.autopullDirectionActive(ctx, dir.id, sessionsByMachine, sessionReadOK)
		capLimit := s.directionCap(ctx, dir.id, dir.project, admCfg)
		effectiveCap := capLimit
		if effectiveCap <= 0 {
			effectiveCap = autopullDefaultDirectionCap
		}
		if active >= effectiveCap {
			recordSkip(dir.id, assistantwire.SelfCheckAutopullAtCap)
			continue
		}
		if leaderReason := s.autopullLeaderStatus(ctx, dir.machine, dir.id, sessionsByMachine, sessionReadOK, pending, present); leaderReason != "" {
			recordSkip(dir.id, leaderReason)
			continue
		}
		dirPick, _, pickErr := s.readModelPick(ctx, dir.machine, dir.id)
		if pickErr != nil {
			recordSkip(dir.id, assistantwire.SelfCheckAutopullLeaderBusy)
			continue
		}
		classified := s.classifyAutopullDirectionTodos(ctx, cfg, admCfg, dir, active, dirPick, sessionsByMachine, sessionReadOK, headroomByMachine, pending, now)
		if len(classified.ready) > 0 {
			previews := autopullTodoPreviews(classified.ready)
			msg := relayMsg{
				From:      superviseTool,
				FromTitle: superviseTool,
				Tool:      superviseTool,
				Text:      autopull.FormatWakeText(dir.name, previews, active, capLimit, quietWindow, inQuietHours),
				Internal:  true,
				At:        now.UTC(),
				OnceID:    autopull.OnceID(dir.id, now, previews),
			}
			c, listed := s.session(ctx, dir.machine, dir.id)
			if !listed || !autopull.SessionIdle(c) || !assistantwire.ReportsTurnErrors(c.Agent) || s.directRelayBlocked(ctx, dir.machine, c, listed, dir.id, msg) {
				recordSkip(dir.id, assistantwire.SelfCheckAutopullLeaderBusy)
				continue
			}
			if inQuietHours {
				s.markAutopullQuietTurn(dir.machine, dir.id, now)
			}
			err := s.tryDirectRelay(ctx, dir.machine, dir.id, &msg)
			if relaySuppressed(err) {
				if inQuietHours {
					s.clearAutopullQuietTurn(dir.machine, dir.id)
				}
				break
			}
			s.autopull.RecordWake(dir.id, now)
			if err != nil && !errors.Is(err, errSupervisionRelayUnconfirmed) {
				if inQuietHours && !relayInDoubt(err) {
					s.clearAutopullQuietTurn(dir.machine, dir.id)
				}
				s.logf("autopull: wake %s on %s failed: %v", short(dir.id), dir.machine, err)
				recordSkip(dir.id, assistantwire.SelfCheckAutopullLeaderBusy)
				continue
			}
			woken++
			nextCursor = (idx + 1) % len(dirs)
			dirOutcomes[dir.id] = assistantwire.SelfCheckAutopullWoken
			s.logf("autopull: quietly woke idle direction %s (%d ready, active %d/%d, quiet_hours=%v)",
				short(dir.id), len(classified.ready), active, effectiveCap, inQuietHours)
			continue
		}

		// Zero unattended-eligible ready to-dos: evaluate opt-in low-watermark repo replenishment.
		baseReason := assistantwire.SelfCheckAutopullNoReadyTodos
		if classified.openCount > 0 && classified.restOrExternalCount > 0 {
			baseReason = assistantwire.SelfCheckAutopullAllRestOrExternal
		}
		if !replenishEnabled || !replenishStateReady || active > 0 {
			recordSkip(dir.id, baseReason)
			continue
		}
		if classified.hasPendingDecision {
			recordSkip(dir.id, assistantwire.SelfCheckAutopullPendingDecision)
			continue
		}
		boundRepos := s.autopullDirectionBoundRepos(ctx, dir)
		if !boundRepos.HasBoundRepo() {
			recordSkip(dir.id, assistantwire.SelfCheckAutopullNoBoundRepo)
			continue
		}
		quality := s.autopullReplenishQuality(ctx, dir.id, now)
		if quality.BackoffActive() {
			recordSkip(dir.id, assistantwire.SelfCheckAutopullQualityBackoff)
			continue
		}
		if quality.InCooldown() {
			recordSkip(dir.id, assistantwire.SelfCheckAutopullCooldown)
			continue
		}
		if capOutcome := s.autopullReplenishCapacityCheck(ctx, cfg, admCfg, dir, dirPick, boundRepos, sessionsByMachine, sessionReadOK, headroomByMachine); capOutcome != "" {
			recordSkip(dir.id, capOutcome)
			continue
		}
		if replenishWoken >= replenishMaxPerTick {
			recordSkip(dir.id, assistantwire.SelfCheckAutopullTickCap)
			continue
		}
		lessons := s.autopullDirectionLessons(ctx, dir)
		msg := relayMsg{
			From:      superviseTool,
			FromTitle: superviseTool,
			Tool:      superviseTool,
			Text:      autopull.FormatReplenishWakeText(dir.name, boundRepos, lessons, quietWindow, inQuietHours),
			Internal:  true,
			At:        now.UTC(),
			OnceID:    autopull.ReplenishOnceID(dir.id, now),
		}
		c, listed := s.session(ctx, dir.machine, dir.id)
		if !listed || !autopull.SessionIdle(c) || !assistantwire.ReportsTurnErrors(c.Agent) || s.directRelayBlocked(ctx, dir.machine, c, listed, dir.id, msg) {
			recordSkip(dir.id, assistantwire.SelfCheckAutopullLeaderBusy)
			continue
		}
		if inQuietHours {
			s.markAutopullQuietTurn(dir.machine, dir.id, now)
		}
		s.markAutopullReplenishTurn(dir.machine, dir.id, now)
		err := s.tryDirectRelay(ctx, dir.machine, dir.id, &msg)
		if relaySuppressed(err) {
			if inQuietHours {
				s.clearAutopullQuietTurn(dir.machine, dir.id)
			}
			s.clearAutopullReplenishTurn(dir.machine, dir.id)
			break
		}
		s.autopull.RecordWake(dir.id, now)
		if err == nil || errors.Is(err, errSupervisionRelayUnconfirmed) || relayInDoubt(err) {
			s.autopull.RecordReplenishWake(ctx, s.store(), s.logf, dir.id, now)
		}
		if err != nil && !errors.Is(err, errSupervisionRelayUnconfirmed) {
			if !relayInDoubt(err) {
				if inQuietHours {
					s.clearAutopullQuietTurn(dir.machine, dir.id)
				}
				s.clearAutopullReplenishTurn(dir.machine, dir.id)
			}
			s.logf("autopull: replenish wake %s on %s failed: %v", short(dir.id), dir.machine, err)
			recordSkip(dir.id, assistantwire.SelfCheckAutopullLeaderBusy)
			continue
		}
		woken++
		replenishWoken++
		nextCursor = (idx + 1) % len(dirs)
		dirOutcomes[dir.id] = assistantwire.SelfCheckAutopullReplenishWoken
		s.logf("autopull: quietly woke starved repo direction %s for read-only replenishment (%d bound repos, quiet_hours=%v)",
			short(dir.id), boundRepos.Count(), inQuietHours)
	}

	overall := firstSkip
	switch {
	case woken > 0 && replenishWoken == woken:
		overall = assistantwire.SelfCheckAutopullReplenishWoken
	case woken > 0:
		overall = assistantwire.SelfCheckAutopullWoken
	case overall == "":
		overall = assistantwire.SelfCheckAutopullNoReadyTodos
	}
	s.autopull.RecordSweep(now, overall, dirOutcomes)
	return woken
}

func (s *Service) autopullActiveDirections(ctx context.Context, cfg Settings) ([]autopullDirection, bool) {
	ids, names := s.currentLeaders(ctx, cfg)
	if len(ids) == 0 {
		return nil, true
	}
	inactive, err := s.inactiveDirectionLeaders(ctx, ids)
	if err != nil {
		return nil, false
	}
	inactiveSet := make(map[string]bool, len(inactive))
	for _, id := range inactive {
		inactiveSet[id] = true
	}
	out := make([]autopullDirection, 0, len(ids))
	for _, id := range ids {
		if id == "" || id == cfg.Main || id == cfg.BackgroundSupervisor || inactiveSet[id] {
			continue
		}
		d, _, loaded := s.directionSnapshot(ctx, id)
		if !loaded {
			return nil, false
		}
		if d.Outside != nil || d.EndedAt != nil {
			continue
		}
		machine := s.directionMachine(ctx, cfg, id)
		if machine == "" {
			continue
		}
		out = append(out, autopullDirection{
			id:           id,
			name:         cmp.Or(strings.TrimSpace(names[id]), strings.TrimSpace(d.Name), short(id)),
			project:      strings.TrimSpace(d.Project),
			machine:      machine,
			boundMachine: strings.TrimSpace(d.MachineID),
		})
	}
	return out, true
}

func (s *Service) autopullMachineSessions(ctx context.Context, devices []Device) (map[string]map[string]proto.Session, map[string]bool) {
	byMachine := map[string]map[string]proto.Session{}
	readOK := map[string]bool{}
	for _, d := range devices {
		if !d.Reachable || d.ID == "" {
			continue
		}
		canon := s.canonical(d.ID)
		list, err := s.sessions(ctx, d.ID)
		if err != nil {
			continue
		}
		readOK[canon] = true
		m := make(map[string]proto.Session, len(list))
		for _, sess := range list {
			if sess.SessionID != "" {
				m[sess.SessionID] = sess
			}
		}
		byMachine[canon] = m
	}
	return byMachine, readOK
}

func (s *Service) autopullUsageLimitActive(ctx context.Context, now time.Time, sessionsByMachine map[string]map[string]proto.Session) bool {
	for _, sessions := range sessionsByMachine {
		for _, sess := range sessions {
			if autopull.SessionUsageLimited(sess, now) {
				return true
			}
		}
	}

	b := &s.health
	b.mu.Lock()
	s.healthLoadLocked(ctx)
	recs := make([]LauncherHealth, 0, len(b.recs))
	for _, r := range b.recs {
		if r != nil {
			recs = append(recs, *r)
		}
	}
	limits := make([]accountQuotaLimit, 0, len(b.quotaLimits))
	for _, limit := range b.quotaLimits {
		limits = append(limits, limit)
	}
	b.mu.Unlock()

	for _, r := range recs {
		if r.Kind != errKindUsageLimit || r.State == "" || r.State == healthOK || r.State == healthNotLoggedIn || r.agyQuota() {
			continue
		}
		if autopull.HealthUsageLimited(r.ResetsAt, r.LimitResets, r.CheckedAt, now) {
			return true
		}
	}
	for _, limit := range limits {
		if limit.Launcher == "agy" || s.autopullQuotaLimitRecovered(limit, recs) {
			continue
		}
		if autopull.AccountQuotaActive(limit.Reset, limit.At, now) {
			return true
		}
	}
	return false
}

func (s *Service) autopullQuotaLimitRecovered(limit accountQuotaLimit, recs []LauncherHealth) bool {
	limitCanon := s.canonical(limit.Machine)
	for _, r := range recs {
		if r.Machine != limit.Machine && s.canonical(r.Machine) != limitCanon {
			continue
		}
		if quotaCheckedSince(r, limit.Launcher, limit.Scope, limit.At) {
			return true
		}
	}
	return false
}

func (s *Service) autopullMachineHeadroomMap(ctx context.Context, admCfg AdmissionSettings, devices []Device, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, d := range devices {
		if !d.Reachable || d.ID == "" {
			continue
		}
		if s.autopullMachineHasHeadroom(ctx, admCfg, d, sessionsByMachine, sessionReadOK) {
			out[s.canonical(d.ID)] = true
		}
	}
	return out
}

func (s *Service) autopullMachineHasHeadroom(ctx context.Context, admCfg AdmissionSettings, d Device, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool) bool {
	if !d.Reachable || d.ID == "" {
		return false
	}
	admEnabled := admCfg.Enabled == nil || *admCfg.Enabled
	canon := s.canonical(d.ID)
	lim := s.limitsFor(ctx, d.ID, "", "", admCfg)
	if s.devs != nil {
		_, managed, why := s.machineFacts(d.ID)
		if managed {
			if why != nil || (admEnabled && s.machineViolation(ctx, d.ID, lim) != nil) {
				return false
			}
			return sessionReadOK[canon]
		}
	}
	if !sessionReadOK[canon] {
		return false
	}
	if admEnabled && lim.maxProcs > 0 {
		working := 0
		for _, sess := range sessionsByMachine[canon] {
			if autopull.SessionInFlight(sess) {
				working++
			}
		}
		s.admission.mu.Lock()
		claims := s.admission.machineClaims[d.ID]
		if canon != d.ID {
			claims += s.admission.machineClaims[canon]
		}
		s.admission.mu.Unlock()
		if working+claims >= lim.maxProcs {
			return false
		}
	}
	return true
}

func (s *Service) autopullGroupActive(g LauncherGroup, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool) int {
	members := make(map[string]bool, len(g.Launchers))
	for _, name := range g.Launchers {
		if name = strings.TrimSpace(name); name != "" {
			members[name] = true
		}
	}
	if len(members) == 0 {
		return 0
	}
	type linkedAgent struct{ machine, session string }
	var tasks [][]linkedAgent
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil || t.DoneAt != nil || t.Cancelled() || directionIdle(t) {
			continue
		}
		var agents []linkedAgent
		for _, a := range t.Agents {
			if a.active() {
				agents = append(agents, linkedAgent{a.MachineID, a.SessionID})
			}
		}
		if len(agents) > 0 {
			tasks = append(tasks, agents)
		}
	}
	s.todos.mu.RUnlock()

	n := 0
	for _, agents := range tasks {
		for _, a := range agents {
			canon := s.canonical(a.machine)
			if sessionReadOK[canon] {
				if sess, ok := sessionsByMachine[canon][a.session]; ok && autopull.SessionInFlight(sess) && members[sess.Launcher] {
					n++
					break
				}
				continue
			}
			if row := s.fleetPrevious(canon)[a.session]; row.Status == proto.StatusWorking && members[row.Launcher] {
				n++
				break
			}
		}
	}
	return n
}

func (s *Service) autopullDirectionActive(ctx context.Context, dirID string, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool) int {
	type linkedAgent struct{ machine, session string }
	type todoEntry struct {
		id          string
		planPending bool
		agents      []linkedAgent
	}
	var entries []todoEntry
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil || t.DoneAt != nil || t.Cancelled() || !todoMatchesSupervisorDirection(*t, dirID, dirID) {
			continue
		}
		if t.planPending {
			entries = append(entries, todoEntry{id: t.ID, planPending: true})
			continue
		}
		if directionIdle(t) {
			continue
		}
		var agents []linkedAgent
		for _, a := range t.Agents {
			if a.active() {
				agents = append(agents, linkedAgent{a.MachineID, a.SessionID})
			}
		}
		if len(agents) > 0 {
			entries = append(entries, todoEntry{id: t.ID, agents: agents})
		}
	}
	s.todos.mu.RUnlock()

	countedTodos := map[string]bool{}
	live := 0
	for _, item := range entries {
		if item.planPending {
			if item.id != "" {
				countedTodos[item.id] = true
			}
			live++
			continue
		}
		for _, a := range item.agents {
			canon := s.canonical(a.machine)
			inFlight := false
			if sessionReadOK[canon] {
				if sess, ok := sessionsByMachine[canon][a.session]; ok && autopull.SessionInFlight(sess) {
					inFlight = true
				}
			} else if s.seenWorking(a.machine, a.session) {
				inFlight = true
			}
			if inFlight {
				if item.id != "" {
					countedTodos[item.id] = true
				}
				live++
				break
			}
		}
	}

	seenPlans := map[string]bool{}
	var startedPlans []*TaskPlan
	if st := s.store(); st != nil {
		if rows, err := st.TaskPlans(ctx, dirID); err == nil {
			for _, row := range rows {
				if row.State == planStarted && !seenPlans[row.ID] {
					seenPlans[row.ID] = true
					startedPlans = append(startedPlans, planFromRow(row))
				}
			}
		}
	}
	for _, p := range s.queueCandidatePlans(ctx) {
		if p != nil && p.State == planStarted && !seenPlans[p.ID] {
			seenPlans[p.ID] = true
			startedPlans = append(startedPlans, p)
		}
	}
	for _, p := range startedPlans {
		for _, pt := range p.Tasks {
			if pt.Queue == nil {
				continue
			}
			belongs := p.Conversation == dirID || strings.TrimSpace(pt.Supervisor) == dirID
			if !belongs && pt.TodoID != "" {
				if t, ok := s.todoNow(pt.TodoID); ok && todoMatchesSupervisorDirection(t, dirID, dirID) {
					belongs = true
				}
			}
			if !belongs {
				continue
			}
			if pt.TodoID != "" {
				if countedTodos[pt.TodoID] {
					continue
				}
				countedTodos[pt.TodoID] = true
			}
			live++
		}
	}

	s.admission.mu.Lock()
	claims := s.admission.directionClaims[dirID]
	s.admission.mu.Unlock()
	return live + claims
}

func (s *Service) autopullPendingCards() autopullPendingSnapshot {
	snap := autopullPendingSnapshot{sessions: map[string]bool{}, todos: map[string]bool{}}
	addCard := func(ix proto.Interaction) {
		snap.cards = append(snap.cards, ix)
		if ix.SessionID != "" {
			snap.sessions[ix.SessionID] = true
		}
	}
	for _, ix := range s.pendingQuestions() {
		addCard(ix)
	}
	s.fleet.mu.Lock()
	for _, p := range s.fleet.interactions {
		if p != nil && (!p.claimed || p.prepared != nil) {
			addCard(p.ix)
		}
	}
	s.fleet.mu.Unlock()
	for _, ix := range s.workCards() {
		addCard(ix)
	}
	s.ownerWaits.mu.Lock()
	for _, w := range s.ownerWaits.cards {
		if w.SessionID != "" {
			snap.sessions[w.SessionID] = true
		}
		if w.Supervisor != "" {
			snap.sessions[w.Supervisor] = true
		}
		if w.TodoID != "" {
			snap.todos[w.TodoID] = true
		}
	}
	s.ownerWaits.mu.Unlock()
	return snap
}

func (p autopullPendingSnapshot) hasTodoCard(t Todo) bool {
	if p.todos[t.ID] {
		return true
	}
	for _, a := range t.Agents {
		if a.active() && p.sessions[a.SessionID] {
			return true
		}
	}
	for _, ix := range p.cards {
		if len(ix.ToolInput) == 0 {
			continue
		}
		raw := string(ix.ToolInput)
		if (t.ID != "" && strings.Contains(raw, t.ID)) || (t.PlanID != "" && strings.Contains(raw, t.PlanID)) {
			return true
		}
	}
	return false
}

func (s *Service) autopullLeaderStatus(ctx context.Context, machine, dirID string, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool, pending autopullPendingSnapshot, present map[string]time.Time) assistantwire.SelfCheckAutopullOutcome {
	if pending.sessions[dirID] {
		return assistantwire.SelfCheckAutopullPendingDecision
	}
	if _, ownerHere := present[dirID]; ownerHere {
		return assistantwire.SelfCheckAutopullLeaderBusy
	}
	canon := s.canonical(machine)
	if !sessionReadOK[canon] {
		return assistantwire.SelfCheckAutopullLeaderOffline
	}
	c, ok := sessionsByMachine[canon][dirID]
	if !ok {
		c, ok = s.session(ctx, machine, dirID)
	}
	if !ok || c.Status == proto.StatusOffline {
		return assistantwire.SelfCheckAutopullLeaderOffline
	}
	if c.PendingInteractions > 0 || c.State == proto.StateNeedsYou {
		return assistantwire.SelfCheckAutopullPendingDecision
	}
	if !autopull.SessionIdle(c) || !assistantwire.ReportsTurnErrors(c.Agent) || s.runtimeWithoutSupervisionPolicy(ctx, machine, dirID) {
		return assistantwire.SelfCheckAutopullLeaderBusy
	}
	if waiting, ok := s.relayWaitingFor(dirID); !ok || waiting {
		return assistantwire.SelfCheckAutopullLeaderBusy
	}
	if s.relayReplacing(dirID) || s.relayHasUnresolvedSupervision(dirID) || s.directionClearInProgress(ctx, machine, dirID) {
		return assistantwire.SelfCheckAutopullLeaderBusy
	}
	if st := s.store(); st != nil {
		if rows, err := st.TaskPlans(ctx, dirID); err != nil {
			return assistantwire.SelfCheckAutopullLeaderBusy
		} else {
			for _, row := range rows {
				if row.State == planOpen {
					return assistantwire.SelfCheckAutopullPendingDecision
				}
			}
		}
	}
	return ""
}

func (s *Service) autopullLeaderPolicyBlocked(ctx context.Context, machine, dirID string) bool {
	if s.driftSessionPolicyBlocked(ctx, machine, dirID) {
		return true
	}
	noted, err := s.readNotedSpaces(ctx, []string{dirID})
	if err != nil {
		return true
	}
	return noted[dirID] != "" && driftTrackPolicyBlocked(s.trackPolicy(ctx, noted[dirID]))
}

func (s *Service) classifyAutopullDirectionTodos(ctx context.Context, cfg Settings, admCfg AdmissionSettings, dir autopullDirection, dirActive int, dirPick modelPick, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool, headroomByMachine map[string]bool, pending autopullPendingSnapshot, now time.Time) autopullDirectionTodos {
	var out autopullDirectionTodos
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return out
	}

	s.todos.mu.RLock()
	var candidates, nonReadyIDs []Todo
	for _, todo := range s.todos.todos {
		if todo == nil || !todoMatchesSupervisorDirection(*todo, dir.id, dir.id) {
			continue
		}
		if todo.DoneAt != nil || todo.Cancelled() || todo.isConcern() || isAskTodo(todo.ID) || strings.TrimSpace(todo.MergedInto) != "" {
			continue
		}
		out.openCount++
		if (todo.Supervision != nil && (todo.Supervision.State == reviewNeedsUser || todo.Supervision.Waits != nil)) ||
			(todo.WaitState != nil && todo.WaitState.WaitingOn == assistantwire.WaitUser) {
			out.hasPendingDecision = true
		}
		// Evaluate structural readiness before copyTodoLocked so unaligned Supervision.Criteria
		// are checked verbatim before Supervision.clone() runs db.AlignTodoCriteria.
		if autopullTodoStructurallyReady(*todo, now) {
			candidates = append(candidates, copyTodoLocked(todo))
			continue
		}
		nonReadyIDs = append(nonReadyIDs, Todo{ID: todo.ID, PlanID: todo.PlanID, Agents: slices.Clone(todo.Agents)})
		phase := strings.TrimSpace(string(todo.Phase))
		if !todoHasActiveAgent(*todo) && !todo.planPending && (phase == "" || todo.Phase == assistantwire.TaskPhaseWaiting) {
			out.restOrExternalCount++
		}
	}
	s.todos.mu.RUnlock()

	if out.openCount == 0 {
		return out
	}
	for _, todo := range nonReadyIDs {
		if pending.hasTodoCard(todo) {
			out.hasPendingDecision = true
			break
		}
	}
	for _, todo := range candidates {
		if pending.hasTodoCard(todo) {
			out.hasPendingDecision = true
		}
		if s.autopullTodoEligible(ctx, cfg, admCfg, dir, dirActive, dirPick, todo, sessionsByMachine, sessionReadOK, headroomByMachine, pending, now) {
			out.ready = append(out.ready, todo)
		} else {
			out.restOrExternalCount++
		}
	}
	if len(out.ready) > 1 {
		slices.SortFunc(out.ready, func(a, b Todo) int {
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
	}
	return out
}

func autopullTodoStructurallyReady(t Todo, now time.Time) bool {
	if t.DoneAt != nil || t.Cancelled() || t.StartError != "" ||
		t.isConcern() || isAskTodo(t.ID) || strings.TrimSpace(t.MergedInto) != "" ||
		strings.TrimSpace(string(t.Phase)) != "" || todoHasActiveAgent(t) || t.planPending ||
		(t.SomedayUntil != nil && t.SomedayUntil.After(now)) || t.ItemType == db.ItemTypePersonal ||
		strings.TrimSpace(t.WaitingKind) != "" || strings.TrimSpace(t.WaitingOn) != "" ||
		(t.WaitState != nil && (t.WaitState.WaitingOn != "" || strings.TrimSpace(t.WaitState.Reason) != "" || (!t.WaitState.Until.IsZero() && t.WaitState.Until.After(now)))) ||
		(t.Supervision != nil && (t.Supervision.parking() != nil || t.Supervision.Waits != nil || strings.TrimSpace(t.Supervision.State) != "")) ||
		(t.Delivery != nil && t.Delivery.held()) || t.ExternalRun != nil ||
		t.Responsible != nil || t.Audience == db.AudienceHuman || t.Thread != nil || t.Source != nil || strings.TrimSpace(t.InboxItem) != "" {
		return false
	}
	return !autopullTodoCategoryOrTextBlocked(t)
}

func autopullTodoCategoryOrTextBlocked(t Todo) bool {
	if autopull.CategoryBlocked(string(t.CategoryID)) ||
		autopull.ExternalOrRiskPhrase.MatchString(t.Title) ||
		autopull.ExternalOrRiskPhrase.MatchString(t.Notes) {
		return true
	}
	if t.Brief != nil {
		if autopull.ExternalOrRiskPhrase.MatchString(t.Brief.Goal) || autopull.ExternalOrRiskPhrase.MatchString(t.Brief.Reason) {
			return true
		}
		for _, c := range t.Brief.Criteria {
			if autopull.ExternalOrRiskPhrase.MatchString(c) {
				return true
			}
		}
	}
	if t.Supervision != nil {
		for _, d := range t.Supervision.DoneWhen {
			if autopull.ExternalOrRiskPhrase.MatchString(d) {
				return true
			}
		}
		for _, c := range t.Supervision.Criteria {
			if autopull.ExternalOrRiskPhrase.MatchString(c.Criterion) {
				return true
			}
		}
	}
	return false
}

func (s *Service) autopullTodoPolicyOrSpacesBlocked(ctx context.Context, machine string, todo Todo) bool {
	if s.todoPolicyBlocked(ctx, machine, todo) || driftTrackPolicyBlocked(s.todoPolicy(ctx, todo)) {
		return true
	}
	for _, sp := range todo.Spaces {
		if driftTrackPolicyBlocked(s.trackPolicy(ctx, sp.Space)) {
			return true
		}
		if mapped := identity.SpaceAt(sp.Space); mapped != "" && driftTrackPolicyBlocked(s.trackPolicy(ctx, mapped)) {
			return true
		}
	}
	if convID := strings.TrimSpace(todo.ConversationID); convID != "" {
		convMachine := cmp.Or(s.conversationMachine(ctx, convID, ""), machine)
		if s.autopullLeaderPolicyBlocked(ctx, convMachine, convID) {
			return true
		}
	}
	return false
}

func (s *Service) autopullAncestorsBlocked(ctx context.Context, machine string, todo Todo, pending autopullPendingSnapshot, now time.Time) bool {
	parentID := strings.TrimSpace(todo.PartOf)
	if parentID == "" {
		return false
	}
	visited := map[string]bool{}
	if todo.ID != "" {
		visited[todo.ID] = true
	}
	for depth := 0; parentID != ""; depth++ {
		if depth >= autopullMaxAncestorDepth || visited[parentID] {
			return true
		}
		visited[parentID] = true
		anc, ok := s.todoNow(parentID)
		if !ok || anc.DoneAt != nil || anc.Cancelled() || strings.TrimSpace(anc.MergedInto) != "" ||
			(anc.SomedayUntil != nil && anc.SomedayUntil.After(now)) ||
			(anc.Phase != "" && anc.Phase != assistantwire.TaskPhaseWorking) ||
			anc.ItemType == db.ItemTypePersonal || anc.Audience == db.AudienceHuman || anc.ExternalRun != nil ||
			strings.TrimSpace(anc.WaitingKind) != "" || strings.TrimSpace(anc.WaitingOn) != "" ||
			(anc.WaitState != nil && (anc.WaitState.WaitingOn != "" || strings.TrimSpace(anc.WaitState.Reason) != "" || (!anc.WaitState.Until.IsZero() && anc.WaitState.Until.After(now)))) ||
			(anc.Supervision != nil && (anc.Supervision.parking() != nil || anc.Supervision.Waits != nil || strings.TrimSpace(anc.Supervision.State) != "")) ||
			(anc.Delivery != nil && anc.Delivery.held()) ||
			pending.hasTodoCard(anc) || autopullTodoCategoryOrTextBlocked(anc) || s.autopullTodoPolicyOrSpacesBlocked(ctx, machine, anc) {
			return true
		}
		parentID = strings.TrimSpace(anc.PartOf)
	}
	return false
}

func (s *Service) autopullTodoEligible(ctx context.Context, cfg Settings, admCfg AdmissionSettings, dir autopullDirection, dirActive int, dirPick modelPick, todo Todo, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool, headroomByMachine map[string]bool, pending autopullPendingSnapshot, now time.Time) bool {
	if pending.hasTodoCard(todo) || s.autopullAncestorsBlocked(ctx, dir.machine, todo, pending, now) || s.autopullTodoPolicyOrSpacesBlocked(ctx, dir.machine, todo) {
		return false
	}
	if proj := strings.TrimSpace(todo.Project); proj != "" {
		if projCap, ok := admCfg.DirectionCapByProject[proj]; ok && projCap > 0 && dirActive >= projCap {
			return false
		}
	}
	if todo.PlanID != "" {
		p, err := s.loadPlan(ctx, todo.PlanID)
		if err != nil || p.State == planOpen {
			return false
		}
	}
	task, err := s.readinessPlan(ctx, todo)
	if err != nil || task.Queue != nil {
		return false
	}
	poolTask := task
	if poolTask.Pool != "" && s.execPools != nil {
		if err := s.applyTaskPool(ctx, &poolTask); err != nil {
			return false
		}
		lim := s.withPoolLimit(ctx, admissionLimits{}, poolTask.Pool, cmp.Or(poolTask.Launcher, dirPick.Launcher, s.launcherNow(ctx), cfg.Launcher))
		if lim.grouped && lim.group.Cap > 0 && s.autopullGroupActive(lim.group, sessionsByMachine, sessionReadOK)+s.groupClaims(lim.group.Name) >= lim.group.Cap {
			return false
		}
	}
	admEnabled := admCfg.Enabled == nil || *admCfg.Enabled
	targetLauncher := strings.TrimSpace(cmp.Or(poolTask.Launcher, dirPick.Launcher, s.launcherNow(ctx), cfg.Launcher))
	if admEnabled && len(admCfg.LauncherGroups) > 0 && targetLauncher != "" {
		if g, ok := admCfg.launcherGroup(targetLauncher); ok && g.Cap > 0 && s.autopullGroupActive(g, sessionsByMachine, sessionReadOK)+s.groupClaims(g.Name) >= g.Cap {
			return false
		}
	}
	boundMachine := strings.TrimSpace(poolTask.Machine)
	if strings.EqualFold(boundMachine, "auto") {
		boundMachine = ""
	}
	boundMachine = cmp.Or(boundMachine, strings.TrimSpace(dirPick.MachineID), dir.boundMachine)
	if boundMachine != "" && !headroomByMachine[s.canonical(boundMachine)] {
		return false
	}
	if targetLauncher == "agy" {
		if targetModel := strings.TrimSpace(cmp.Or(poolTask.Model, dirPick.Model)); targetModel != "" {
			if _, blocked := s.modelQuotaUnavailable(ctx, cmp.Or(boundMachine, dir.machine), targetLauncher, targetModel); blocked {
				return false
			}
		}
	}
	readiness, err := s.readTodoReadiness(ctx, todo, task, false)
	if err != nil || !readiness.ready() {
		return false
	}
	if st, ok := s.store().(interface {
		TodoDispatchBlockers(context.Context, string, db.TodoDispatchGate) ([]db.TodoBlockerRow, error)
	}); ok && todo.ID != "" {
		blockers, err := st.TodoDispatchBlockers(ctx, todo.ID, s.todoDispatchGate(ctx, task))
		if err != nil || len(blockers) > 0 {
			return false
		}
	}
	return true
}

func autopullInQuietHours(cfg Settings, now time.Time) (string, bool) {
	qh := cfg.todosV2QuietHours()
	if qh == "" {
		return "", false
	}
	win, ok := parseTodosV2QuietHours(qh)
	if !ok {
		return "", false
	}
	return qh, win.contains(now.In(zoneOf(cfg.Timezone)))
}

func (s *Service) autopullDirectionBoundRepos(ctx context.Context, dir autopullDirection) autopull.BoundRepos {
	var eng *kb.Engine
	if dir.project != "" && s.knowledge != nil {
		if e, err := s.knowledge.Get(ctx); err == nil {
			eng = e
		}
	}

	s.todos.mu.RLock()
	var todoIDs []string
	for _, t := range s.todos.todos {
		if t == nil || t.Cancelled() || t.isConcern() || t.ItemType == db.ItemTypePersonal || !todoMatchesSupervisorDirection(*t, dir.id, dir.id) {
			continue
		}
		if t.ID != "" {
			todoIDs = append(todoIDs, t.ID)
		}
	}
	s.todos.mu.RUnlock()

	var rows []repository.TaskRepository
	if len(todoIDs) > 0 {
		slices.Sort(todoIDs)
		if batchStore, ok := s.store().(todoRepositoryBatchStore); ok {
			if byTodo, err := batchStore.ListTodoRepositories(ctx, todoIDs); err == nil {
				for _, id := range todoIDs {
					rows = append(rows, byTodo[id]...)
				}
			}
		} else if repoStore, ok := s.store().(todoRepositoryStore); ok {
			limit := min(len(todoIDs), 50)
			for _, id := range todoIDs[:limit] {
				if set, err := repoStore.TodoRepositories(ctx, id); err == nil {
					rows = append(rows, set.Repositories...)
				}
			}
		}
	}
	var catalog repository.Catalog
	catalogOK := false
	if len(rows) > 0 {
		if doc, err := s.repositoryDocument(ctx); err == nil {
			catalog = doc.taskCatalog()
			catalogOK = true
		}
	}
	return autopull.CollectBoundRepos(eng, dir.project, rows, catalogOK, catalog)
}

func (s *Service) autopullDirectionLessons(ctx context.Context, dir autopullDirection) []string {
	if dir.project == "" || s.knowledge == nil {
		return nil
	}
	e, err := s.knowledge.Get(ctx)
	if err != nil || e == nil {
		return nil
	}
	return autopull.DirectionLessons(e, dir.project)
}

func (s *Service) autopullReplenishCapacityCheck(ctx context.Context, cfg Settings, admCfg AdmissionSettings, dir autopullDirection, dirPick modelPick, boundRepos autopull.BoundRepos, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool, headroomByMachine map[string]bool) assistantwire.SelfCheckAutopullOutcome {
	boundMachine := strings.TrimSpace(cmp.Or(dirPick.MachineID, dir.boundMachine))
	if strings.EqualFold(boundMachine, "auto") {
		boundMachine = ""
	}
	if (boundMachine != "" && !headroomByMachine[s.canonical(boundMachine)]) || !boundRepos.HasReachableHeadroom(s.canonical, headroomByMachine) {
		return assistantwire.SelfCheckAutopullNoHeadroom
	}
	admEnabled := admCfg.Enabled == nil || *admCfg.Enabled
	targetLauncher := strings.TrimSpace(cmp.Or(dirPick.Launcher, s.launcherNow(ctx), cfg.Launcher))
	if admEnabled && len(admCfg.LauncherGroups) > 0 && targetLauncher != "" {
		if g, ok := admCfg.launcherGroup(targetLauncher); ok && g.Cap > 0 && s.autopullGroupActive(g, sessionsByMachine, sessionReadOK)+s.groupClaims(g.Name) >= g.Cap {
			return assistantwire.SelfCheckAutopullNoHeadroom
		}
	}
	if targetLauncher == "agy" {
		if targetModel := strings.TrimSpace(dirPick.Model); targetModel != "" {
			if _, blocked := s.modelQuotaUnavailable(ctx, cmp.Or(boundMachine, dir.machine), targetLauncher, targetModel); blocked {
				return assistantwire.SelfCheckAutopullQuotaLimit
			}
		}
	}
	return ""
}

func (s *Service) autopullReplenishQuality(ctx context.Context, dirID string, now time.Time) autopull.QualityState {
	if dirID == "" {
		return s.autopull.ComputeQuality("", nil, now)
	}
	s.autopull.EnsureReplenishLoaded(ctx, s.store(), s.logf)
	s.todos.mu.RLock()
	var records []autopull.QualityRecord
	for _, t := range s.todos.todos {
		if t == nil || t.isConcern() || !todoMatchesSupervisorDirection(*t, dirID, dirID) {
			continue
		}
		var supUpdated time.Time
		if t.Supervision != nil {
			supUpdated = t.Supervision.UpdatedAt
		}
		records = append(records, autopull.NewQualityRecord(
			t.ID,
			t.DoneAt != nil && !t.Cancelled() && t.DoneBy != db.DoneByCancelled && t.StartError == "",
			autopull.HasReplenishMarker(t.Notes),
			t.Cancelled() || t.CancelledAt != nil || t.DoneBy == db.DoneByCancelled || t.StartError != "" || (t.Supervision != nil && (t.Supervision.State == reviewCancelled || t.Supervision.State == reviewParked)) || (t.SomedayUntil != nil && t.SomedayUntil.After(now)),
			t.CancelledAt, t.DoneAt, supUpdated, t.UpdatedAt, t.CreatedAt,
		))
	}
	s.todos.mu.RUnlock()
	return s.autopull.ComputeQuality(dirID, records, now)
}

func (s *Service) collectSelfCheckAutopullStatus(ctx context.Context, until time.Time) *assistantwire.SelfCheckAutopullStatus {
	if ctx.Err() != nil {
		return nil
	}
	sctx, cancel := context.WithTimeout(ctx, autopull.SelfCheckTimeout)
	defer cancel()

	cfg := s.settings(sctx)
	supMode := s.supervisionMode(sctx)
	standby := s.hello(sctx).Assistant.Standby
	enabled := autopullIdleDirectionsOf(cfg)
	replenishEnabled := autopullReplenishIdleDirectionsOf(cfg)
	activeMode := cfg.autopullIdleDirectionsActive() && supMode == supervisionModeAll && !standby
	replenishActive := cfg.autopullReplenishIdleDirectionsActive() && supMode == supervisionModeAll && !standby
	replenishStateLoaded := s.autopull.EnsureReplenishLoaded(sctx, s.store(), s.logf)

	snap := s.autopull.StatusSnapshot()
	out := &assistantwire.SelfCheckAutopullStatus{
		Enabled:             enabled,
		ReplenishEnabled:    replenishEnabled,
		OrchestrationPolicy: orchestrationPolicyOf(cfg),
		SupervisionMode:     supMode,
		Active:              activeMode,
		ReplenishActive:     replenishActive,
		Unknown:             !replenishStateLoaded,
		LastSweepAt:         snap.LastSweepAt(),
		Directions:          []assistantwire.SelfCheckAutopullDirection{},
	}
	switch {
	case !activeMode:
		out.LastSweepOutcome = assistantwire.SelfCheckAutopullDisabled
	case snap.LastSweepOutcome() != "":
		out.LastSweepOutcome = snap.LastSweepOutcome()
	default:
		out.LastSweepOutcome = assistantwire.SelfCheckAutopullNotYetSwept
	}

	dirs, loaded := s.autopullActiveDirections(sctx, cfg)
	if !loaded {
		out.Unknown = true
		return out
	}
	if len(dirs) == 0 {
		return out
	}

	todosOK := true
	if err := s.ensureTodosLoaded(sctx); err != nil {
		s.logf("self_check: autopull load todos: %v", err)
		out.Unknown = true
		todosOK = false
	}

	admCfg := s.admissionSettings(sctx)
	devices := s.devices(sctx)
	reachable := make(map[string]Device, len(devices))
	for _, d := range devices {
		if d.Reachable && d.ID != "" {
			reachable[s.canonical(d.ID)] = d
		}
	}
	sessionsByMachine, sessionReadOK := s.autopullMachineSessions(sctx, devices)
	headroomByMachine := s.autopullMachineHeadroomMap(sctx, admCfg, devices, sessionsByMachine, sessionReadOK)
	pending := s.autopullPendingCards()
	present := s.ownersPresent(until)
	quotaBlocked := s.autopullUsageLimitActive(sctx, until, sessionsByMachine)

	rows := make([]assistantwire.SelfCheckAutopullDirection, 0, len(dirs))
	for _, dir := range dirs {
		if sctx.Err() != nil {
			out.Unknown = true
			break
		}
		capLimit := s.directionCap(sctx, dir.id, dir.project, admCfg)
		effectiveCap := capLimit
		if effectiveCap <= 0 {
			effectiveCap = autopullDefaultDirectionCap
		}
		_, recAt, hasRec := snap.LastDirOutcome(dir.id)
		if s.autopullLeaderPolicyBlocked(sctx, dir.machine, dir.id) {
			row := assistantwire.SelfCheckAutopullDirection{
				DirectionID: wireids.ConversationID(dir.id),
				Name:        dir.name,
				Cap:         effectiveCap,
				LastWakeAt:  snap.LastWake(dir.id),
				LastOutcome: assistantwire.SelfCheckAutopullPolicyBlocked,
			}
			if !activeMode {
				row.LastOutcome = assistantwire.SelfCheckAutopullDisabled
			}
			if hasRec {
				row.LastSweepAt = recAt
			}
			rows = append(rows, row)
			continue
		}

		active := s.autopullDirectionActive(sctx, dir.id, sessionsByMachine, sessionReadOK)
		dirPick, _, pickErr := s.readModelPick(sctx, dir.machine, dir.id)
		var classified autopullDirectionTodos
		if todosOK && pickErr == nil {
			classified = s.classifyAutopullDirectionTodos(sctx, cfg, admCfg, dir, active, dirPick, sessionsByMachine, sessionReadOK, headroomByMachine, pending, until)
		}
		boundRepos := s.autopullDirectionBoundRepos(sctx, dir)
		quality := s.autopullReplenishQuality(sctx, dir.id, until)
		canonDirMachine := s.canonical(dir.machine)
		_, online := reachable[canonDirMachine]
		leaderStatus := s.autopullLeaderStatus(sctx, dir.machine, dir.id, sessionsByMachine, sessionReadOK, pending, present)
		rows = append(rows, autopull.BuildDirectionRow(
			autopull.NewDirectionStatusInput(dir.id, dir.name, until).
				WithInventory(active, effectiveCap, len(classified.ready), classified.openCount, classified.restOrExternalCount, classified.hasPendingDecision).
				WithRepoAndQuality(boundRepos.Count(), quality).
				WithMode(activeMode, replenishEnabled, replenishActive, replenishStateLoaded).
				WithSnapshot(snap).
				WithHealth(len(reachable) > 0, quotaBlocked, len(headroomByMachine) > 0, online, sessionReadOK[canonDirMachine], leaderStatus, pickErr != nil, func() assistantwire.SelfCheckAutopullOutcome {
					return s.autopullReplenishCapacityCheck(sctx, cfg, admCfg, dir, dirPick, boundRepos, sessionsByMachine, sessionReadOK, headroomByMachine)
				}),
		))
	}
	autopull.SortDirections(rows)
	out.Directions = rows
	return out
}
