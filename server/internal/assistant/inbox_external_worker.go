package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

type externalTarget = w.ExternalInboxTarget
type externalDelivery = w.ExternalInboxDelivery
type externalSelection = taskapp.ExternalSelection
type externalCandidateBrief = w.ExternalCandidateBrief
type externalTriageInput = w.ExternalTriageInput
type externalVerdict = w.ExternalVerdict

type externalInboxTriager func(context.Context, externalTriageInput) ([]externalVerdict, error)

func (s *Service) externalInboxLoop(ctx context.Context) {
	taskapp.RunExternalInbox(ctx, s.inbox.externalWake, s.sweepExternalInbox, s.pruneSystemEventPayloads, s.logf)
}

func (s *Service) sweepExternalInbox(ctx context.Context, now time.Time) error {
	ctx = db.Background(ctx)
	store := s.externalInboxDB()
	if store == nil {
		return nil
	}
	if err := s.inboxReady(ctx); err != nil {
		return err
	}
	if err := s.expireExternalReviews(ctx, now); err != nil {
		return err
	}
	return taskapp.SweepExternalInbox(ctx, externalDispatch{s, store}, store, &s.inbox.pace, "external-inbox:"+randomHex(8), now)
}

type externalDispatch struct {
	*Service
	store externalInboxStore
}

func (h externalDispatch) Visibility(ctx context.Context) (*w.InboxVisibilityConfig, error) {
	cfg, err := h.inboxConfigFresh(ctx)
	return cfg.Visibility, err
}
func (h externalDispatch) LoadTodos(ctx context.Context) error { return h.ensureTodosLoaded(ctx) }

func (h externalDispatch) Watches(ctx context.Context, now time.Time, work w.ExternalInboxWork, watches []w.ExternalWatch) error {
	return h.deliverExternalWatches(ctx, h.store, now, work, watches)
}
func (h externalDispatch) Triage(ctx context.Context, input externalTriageInput) ([]externalVerdict, error) {
	if triage := h.inbox.externalTriage; triage != nil {
		return triage(ctx, input)
	}
	return h.askExternalInboxTriage(ctx, input)
}
func (h externalDispatch) TodoExists(id w.ExternalTargetID) bool {
	_, ok := h.todoNow(string(id))
	return ok
}
func (h externalDispatch) RecordFYI(ctx context.Context, work w.ExternalInboxWork, dest externalDelivery) error {
	return h.recordExternalDelivery(ctx, work, dest, false, false)
}

func (h externalDispatch) Select(ctx context.Context, work w.ExternalInboxWork) (externalSelection, error) {
	return taskapp.LoadExternalSelection(ctx, work, h.store, h.Service.store(), h.externalTargetBriefs)
}

func (s *Service) externalTargetBriefs(ctx context.Context, config w.ExternalRoutingConfiguration) (map[externalTarget]externalCandidateBrief, error) {
	out := map[externalTarget]externalCandidateBrief{}
	needDirections := slices.ContainsFunc(config.Lookup.Matches, func(m w.ExternalBindingMatch) bool {
		return m.TargetKind == w.ExternalTargetDirection
	})
	for _, m := range config.Lookup.Matches {
		if m.TargetKind != w.ExternalTargetTodo {
			continue
		}
		key := externalTarget{ID: m.TargetID, Kind: m.TargetKind}
		if t, ok := s.todoNow(string(m.TargetID)); ok && taskOpen(t) && !isAskTodo(t.ID) {
			out[key] = externalCandidateBrief{ExternalInboxTarget: key, Title: source.CleanText(t.Title, 120),
				Scope: source.CleanText(t.Notes, 180), Status: w.ExternalCandidateOpen}
		}
	}
	if !needDirections {
		return out, nil
	}
	records, loaded := s.directions().All(ctx)
	if !loaded {
		return nil, errors.New("could not read external routing directions")
	}
	for _, m := range config.Lookup.Matches {
		if m.TargetKind != w.ExternalTargetDirection {
			continue
		}
		key := externalTarget{ID: m.TargetID, Kind: m.TargetKind}
		if d, known := records[string(m.TargetID)]; known && d.EndedAt == nil {
			title := convpins.DirectionName(d.Name, "", d.Project)
			if title == "" && d.Told != nil {
				title = d.Told.Title
			}
			out[key] = externalCandidateBrief{ExternalInboxTarget: key, Title: source.CleanText(title, 120),
				Scope: source.CleanText(d.Notes, 180), Status: w.ExternalCandidateActive}
		}
	}
	return out, nil
}

func (h externalDispatch) Gate(ctx context.Context, work w.ExternalInboxWork, cfg *w.InboxVisibilityConfig) (string, error) {
	s := h.Service
	s.inbox.SyncRuleVisibility(inboxcontext.WithBulkVisibility(ctx, cfg, s.inboxVisibilityProviders(cfg))) // cfg is fresh: no second read
	readable := func(source string) bool { return s.inboxVisibilityProviderAllowed(cfg, source) }
	tier, current, there := s.inbox.sources.Gate(work, cfg, readable)
	if !there {
		raw, err := h.store.LoadExternalInboxItem(ctx, work.InboxID)
		if err != nil || len(raw) == 0 {
			return TierNoise, err
		}
		var row record.InboxItem
		if err := json.Unmarshal(raw, &row); err != nil {
			return TierNoise, err
		}
		s.inbox.Restored(&row)
		if tier, current, there = s.inbox.sources.Gate(work, cfg, readable); !there {
			return TierNoise, nil
		}
	}
	if current != nil && s.stalePRWake(ctx, current) {
		return TierNoise, s.inbox.RememberSuppression(ctx, work, current)
	}
	return tier, nil
}

func (s *Service) askExternalInboxTriage(ctx context.Context, input externalTriageInput) ([]externalVerdict, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Results []externalVerdict `json:"results"`
	}
	system := prompts.RenderExternalInboxTriage(answerLanguage(s.hello(ctx).Locale))
	err = s.inboxModelJSON(ctx, w.PurposeInboxTriageRoute, system, string(raw), 400+len(input.Summaries)*250, &answer)
	return answer.Results, err
}
