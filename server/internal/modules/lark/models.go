package lark

import (
	"context"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (s core) botModels(ctx context.Context, f FeishuFeatures, messageID, cmd, model, root, parent string) {
	l := s.botLang(ctx)
	note := func(key string, args ...i18n.Args) {
		s.botNote(ctx, messageID, i18n.T(l, "assistant-feishu_cards."+key, args...))
	}
	if !f.Main {
		note("main_off")
		return
	}
	t := s.botTargetFor(root, parent)
	if t.Kind != targetMain && t.Kind != targetPersona {
		note("model_unavailable")
		return
	}
	rt, err := s.h.ResolveTarget(ctx, t)
	if err != nil {
		note("model_unavailable")
		return
	}
	if rt.IsNew {
		note("model_new")
		return
	}
	t.MachineID, t.SessionID = rt.Machine, rt.Session.SessionID
	if cmd == "/modelchange" && model == "" {
		note("model_change_usage")
		return
	}
	ctx = i18n.With(ctx, l)
	cat, err := s.h.SessionModelCatalog(ctx, assistantwire.ChatModelQuery{IncludeListed: true, Target: t, Lang: string(l), Candidate: model})
	if err != nil {
		note("model_error", i18n.Args{"error": i18n.Localize(err, l)})
		return
	}
	if cmd == "/modelchange" {
		if !cat.CandidateListed {
			note("model_change_unknown", i18n.Args{"model": model})
			return
		}
		result, err := s.h.SwitchSessionModel(ctx, assistantwire.ChatModelSwitchReq{Target: t, MessageID: assistantwire.ChatMessageID(messageID), ListedLauncher: cat.Launcher, Patch: assistantwire.ChatModelPatch{Model: model}})
		if err != nil {
			note("model_error", i18n.Args{"error": i18n.Localize(err, l)})
			return
		}
		switch result.Outcome {
		case assistantwire.ChatSwitched:
			note("model_change_done", i18n.Args{"model": model})
		case assistantwire.ChatQueued:
			note("model_queued")
		case assistantwire.ChatSwitching:
			note("model_switching")
		default:
			key := result.ReasonKey
			if key == "" {
				key = "assistant-feishu_cards.model_refused"
			}
			text := i18n.T(l, key)
			for _, alt := range result.Alternatives {
				text += "\n• " + strings.TrimSpace(alt.Runtime+" "+alt.Model+" "+alt.Effort)
			}
			s.botNote(ctx, messageID, text)
		}
		return
	}
	launcher, current, res := cat.Launcher, cat.Current.Model, cat.Listed
	var b strings.Builder
	b.WriteString(i18n.T(l, "assistant-feishu_cards.model_list_title"))
	fmt.Fprintf(&b, "\n%s", i18n.T(l, "assistant-feishu_cards.model_list_launcher", i18n.Args{"launcher": launcher}))
	if current != "" {
		fmt.Fprintf(&b, "\n%s", i18n.T(l, "assistant-feishu_cards.model_list_current", i18n.Args{"model": current}))
	}
	if len(res.Models) == 0 {
		fmt.Fprintf(&b, "\n%s", i18n.T(l, "assistant-feishu_cards.model_list_empty"))
	} else {
		for _, m := range res.Models {
			if m.ID == "" {
				continue
			}
			line := "\n• " + m.ID
			if b.Len()+len(line) > 16000 {
				fmt.Fprintf(&b, "\n%s", i18n.T(l, "assistant-feishu_cards.model_list_truncated"))
				break
			}
			b.WriteString(line)
		}
	}
	fmt.Fprintf(&b, "\n%s", i18n.T(l, "assistant-feishu_cards.model_list_hint"))
	s.botNote(ctx, messageID, b.String())
}
