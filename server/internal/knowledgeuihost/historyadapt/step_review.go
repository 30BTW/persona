package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

// The switch uses the existing owner plan and resume tools. A disclosure
// is a one-use prompt, never authority. Only the approved plan survives a
// restart. STOP remains in force until a separate explicit resume.
type stepReview struct {
	mu    sync.Mutex
	shown map[string]disclosure
}

type listingFence struct{}

type planListing struct {
	fence    func(func() error) error
	revision *uint64 // nil until the tool actually lists the plan
}

type disclosure struct {
	owner     string
	generated time.Time
	approved  time.Time
	revision  uint64
	media     bool
	turn      knowledgeuihost.ReviewTurn
}

func (s *stepReview) review(ctx context.Context, h knowledgeuihost.Host, tool func(context.Context, string, json.RawMessage) (string, error), name string, args json.RawMessage, bind func(context.Context, string) (string, func(func() error) error, error)) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var req struct {
		resumeInput
		Set  []historySetArg `json:"set"`
		Back json.RawMessage `json:"back_days"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &req); err != nil {
			return "", err
		}
	}
	cfg := h.History(ctx)
	resume := name == "kb_history_resume"
	if !cfg.On() {
		return i18n.T(h.Lang(ctx), "assistant-kb_history.off"), nil
	}
	if resume {
		if _, ok := cfg.Source(req.Source); !ok || req.Source == "" {
			return tool(ctx, name, args)
		}
	}
	edit := !resume && (len(req.Set) > 0 || len(req.Back) > 0)
	if edit {
		sources, msg := historySources(h.Lang(ctx), cfg, req.Source)
		if msg != "" || len(sources) != 1 {
			return tool(ctx, name, args)
		}
		req.Source = sources[0].Name
	}
	a, err := h.HistoryAssets(ctx)
	if err != nil {
		return "", err
	}
	if a.Selection().Stopgap() {
		return i18n.T(h.Lang(ctx), "assistant-kb_history.selection_unavailable"), nil
	}
	var text string
	turn, _ := ctx.Value(knowledgeuihost.ReviewTurn{}).(knowledgeuihost.ReviewTurn)
	lang := h.Lang(ctx)
	blocked := i18n.T(lang, "assistant-kb_history.step_access")
	review := i18n.T(lang, "assistant-kb_history.step_review")
	list, err := h.Archives(ctx)
	if err != nil {
		return blocked, nil
	}
	var warnings string
	if s.shown == nil {
		s.shown = map[string]disclosure{}
	}
	for _, src := range list {
		if !src.History || req.Source != "" && src.ID != req.Source {
			continue
		}
		settings, ok := cfg.Source(src.ID)
		if !ok {
			continue
		}
		p, found, err := a.LoadPlan(src.ID)
		media := settings.Media.Allows() && src.Media
		var owner string
		var fence func(func() error) error
		var identified bool
		if err == nil {
			owner, fence, err = bind(ctx, src.ID)
		}
		if err == nil && found && !resume {
			// Handoff checks the stored account before checking the grant.
			// A wider selection still needs to go through plan review.
			identified, err = a.Handoff(ctx, src.ID, owner, media, nil, 0)
			if !identified {
				// A previous confirmation can survive withdrawal of the import grant.
				w, recorded, e := p.Check()
				identified = recorded
				if errors.Is(err, history.ErrHistoryNotApproved) && e == nil && w.Changed {
					err = nil
				}
			}
		}
		if err != nil || owner == "" || fence(nil) != nil {
			delete(s.shown, src.ID)
			if resume {
				return blocked, nil
			}
			warnings += "\n" + i18n.T(lang, "assistant-kb_history.step_source_unavailable", i18n.Args{"source": src.ID})
			continue
		}
		key := disclosure{turn: turn, owner: owner, media: media}
		if resume {
			key.revision = a.HistoryRevision()
		} else {
			delete(s.shown, src.ID)
			if edit {
				if found && !identified && p.ApprovedAt() != nil {
					return review, nil
				}
				return tool(ctx, name, args)
			}
			listing := &planListing{fence: fence}
			if found && !identified {
				// Show the saved listing before the account handoff without refreshing it.
				listing.fence = nil
			}
			raw, _ := json.Marshal(map[string]string{"source": src.ID})
			part, e := tool(context.WithValue(ctx, listingFence{}, listing), name, raw)
			if e != nil {
				return "", e
			}
			if text != "" {
				text += "\n"
			}
			text += part
			if listing.revision == nil {
				continue
			}
			key.revision = *listing.revision
			p, found, err = a.LoadPlan(src.ID)
		}
		if err != nil || !found {
			if resume {
				return blocked, nil
			}
			continue
		}
		key.generated = p.GeneratedAt()
		allowed, err := a.Handoff(ctx, src.ID, owner, key.media, nil, 0)
		if err != nil || fence(nil) != nil || key.revision != a.HistoryRevision() {
			if resume {
				return blocked, nil
			}
			warnings += "\n" + i18n.T(lang, "assistant-kb_history.step_source_unavailable", i18n.Args{"source": src.ID})
			continue
		}
		if allowed {
			if resume {
				text, err := tool(ctx, name, args)
				if err != nil {
					return text, err
				}
				defer h.Wake()
				return text, nil
			}
			continue
		}
		if approval := p.ApprovedAt(); approval != nil {
			key.approved = *approval
		}
		if !resume {
			s.shown[src.ID] = key
			text += "\n" + review
			continue
		}
		shown := s.shown[src.ID]
		from := shown.turn
		key.turn = from
		if !knowledgeuihost.FollowsReview(turn, from) || key != shown {
			return review, nil
		}
		delete(s.shown, src.ID)
		if !key.approved.IsZero() {
			if ok, err := a.Handoff(ctx, src.ID, owner, key.media, &key.approved, shown.revision); err != nil || !ok {
				return blocked, nil
			}
			h.Wake()
			return i18n.T(lang, "assistant-kb_history.step_confirmed"), nil
		}
		// A new listing still needs the ordinary explicit approval.
		text, err = tool(ctx, name, args)
		if err != nil {
			return "", err
		}
		revision := a.HistoryRevision()
		p, found, err = a.LoadPlan(src.ID)
		if err != nil || !found || p.ApprovedAt() == nil || !p.GeneratedAt().Equal(key.generated) || fence(nil) != nil {
			return blocked, nil
		}
		if ok, err := a.Handoff(ctx, src.ID, owner, key.media, p.ApprovedAt(), revision); err != nil || !ok {
			return blocked, nil
		}
		h.Wake()
		return text, nil
	}
	if resume || text == "" && warnings == "" {
		return blocked, nil
	}
	return text + warnings, nil
}
