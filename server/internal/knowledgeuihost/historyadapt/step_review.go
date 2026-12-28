package historyadapt

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extmgr"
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

type disclosure struct {
	owner     string
	generated time.Time
	approved  time.Time
	revision  uint64
	media     bool
}

func (s *stepReview) tool(ctx context.Context, h knowledgeuihost.Host, slot extmgr.Installation, tools knowledgeuihost.Controls, name string, args json.RawMessage) (string, error) {
	if name != "kb_history_plan" && name != "kb_history_resume" {
		return tools.Call(ctx, name, args)
	}
	return s.review(ctx, h, tools, name, args, slot.BindMessaging)
}

func (s *stepReview) review(ctx context.Context, h knowledgeuihost.Host, tools knowledgeuihost.Controls, name string, args json.RawMessage, bind func(context.Context, string) (string, func(func() error) error, error)) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var req struct {
		Source  string
		Requeue bool `json:"requeue_deferred"`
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
	if resume && req.Source == "" {
		return tools.Call(ctx, name, args)
	}
	a, err := h.HistoryAssets(ctx)
	if err != nil {
		return "", err
	}
	var text string
	if !resume {
		text, err = tools.Call(ctx, name, args)
		if err != nil {
			return "", err
		}
	}
	lang := h.Lang(ctx)
	blocked := i18n.T(lang, "assistant-kb_history.step_access")
	review := i18n.T(lang, "assistant-kb_history.step_review")
	list, err := h.Archives(ctx)
	if err != nil {
		return blocked, nil
	}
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
		if err == nil && !found {
			continue
		}
		var owner string
		var fence func(func() error) error
		if err == nil {
			owner, fence, err = bind(ctx, src.ID)
		}
		key := disclosure{owner: owner, media: settings.Media.Allows() && src.Media, revision: a.HistoryRevision()}
		var allowed bool
		if err == nil && owner != "" {
			key.generated = p.GeneratedAt()
			allowed, err = a.Handoff(ctx, src.ID, owner, key.media, nil)
		}
		if err != nil || owner == "" || fence(nil) != nil || key.revision != a.HistoryRevision() {
			if resume {
				return blocked, nil
			}
			text += "\n" + i18n.T(lang, "assistant-kb_history.step_source_unavailable", i18n.Args{"source": src.ID})
			continue
		}
		if allowed {
			if resume {
				text, err := tools.Call(ctx, name, args)
				if err != nil || !req.Requeue {
					return text, err
				}
				// Approval drains any older page. Use its new revision
				// and checkpoint to distinguish a later requeue.
				r := &stepRound{host: h, assets: a, revision: a.HistoryRevision(), chats: map[string]*boundChat{}}
				p, ok, err := a.LoadPlan(src.ID)
				if err != nil || !ok || p.ApprovedAt() == nil {
					return blocked, err
				}
				if err := r.offer(ctx, src, settings, p, owner, fence); err != nil {
					return "", err
				}
				if len(r.sources) > 0 {
					if err := r.requeue(ctx, r.sources[0]); err != nil {
						return "", err
					}
				}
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
		delete(s.shown, src.ID)
		if key != shown {
			return review, nil
		}
		if !key.approved.IsZero() {
			if ok, err := a.Handoff(ctx, src.ID, owner, key.media, &key.approved); err != nil || !ok {
				return blocked, nil
			}
			return i18n.T(lang, "assistant-kb_history.step_confirmed"), nil
		}
		// A new listing still needs the ordinary explicit approval.
		text, err = tools.Call(ctx, name, args)
		if err != nil {
			return "", err
		}
		p, found, err = a.LoadPlan(src.ID)
		if err != nil || !found || p.ApprovedAt() == nil || !p.GeneratedAt().Equal(key.generated) || fence(nil) != nil {
			return blocked, nil
		}
		if ok, err := a.Handoff(ctx, src.ID, owner, key.media, p.ApprovedAt()); err != nil || !ok {
			return blocked, nil
		}
		return text, nil
	}
	if resume {
		return blocked, nil
	}
	return text, nil
}
