package botcard

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// A turn that ended on a provider's safeguards refusal (#38992) leaves the conversation idle, and nothing replays it.
// Its card offers the other models the conversation's launcher lists. Only the owner's press switches, and sends the
// refused message again: the node cuts a refused turn before the next one, so "continue" alone would lose the message.
// No model is named here: whichever model refused, or Claude Code fell back to, is read from the session.

// RefusalChoicesMost bounds the model buttons on one card; /modellist has the rest.
const RefusalChoicesMost = 3

// refusedTurn reports whether sess is stopped on a safeguards refusal. A fallback model that answered, or is still
// answering, leaves no turn error, so nothing is offered then.
func refusedTurn(sess proto.Session) bool {
	return sess.Status != proto.StatusWorking && sess.State != proto.StateWorking && safetyrefusal.Text(sess.TurnError)
}

// refusalChoices are the listed models worth offering, in the launcher's order: not the current one, and not one that
// took part in the refusal, under any alias or context-window spelling.
func refusalChoices(sess proto.Session, cat assistantwire.ChatModelCatalog) []proto.AgentModel {
	seen := map[string]bool{"": true}
	model := func(id string) string { return strings.ToLower(proto.TrimModelWindow(id)) }
	for _, id := range []string{cat.Current.Model, sess.Model} {
		seen[model(id)] = true
	}
	if sess.RequestedModel != nil {
		seen[model(*sess.RequestedModel)] = true
	}
	if f := sess.ModelFallback; f != nil {
		seen[model(f.OriginalModel)], seen[model(f.FallbackModel)] = true, true
	}
	// The current model may be named by an alias: what it stands for refused too.
	for _, m := range cat.Listed.Models {
		if m.ID != "" && m.Resolved != "" && seen[model(m.ID)] {
			seen[model(m.Resolved)] = true
		}
	}
	var out []proto.AgentModel
	for _, m := range cat.Listed.Models {
		id, resolved := model(m.ID), model(m.Resolved)
		if seen[id] || resolved != "" && seen[resolved] {
			continue
		}
		seen[id] = true
		if resolved != "" {
			seen[resolved] = true
		}
		if out = append(out, m); len(out) == RefusalChoicesMost {
			break
		}
	}
	return out
}

// RefusalHost is what the buttons and their press ask of the core.
type RefusalHost interface {
	ResolveTarget(ctx context.Context, t assistantwire.ChatTarget) (assistantwire.ChatResolved, error)
	SessionModelCatalog(context.Context, assistantwire.ChatModelQuery) (assistantwire.ChatModelCatalog, error)
	SwitchSessionModel(context.Context, assistantwire.ChatModelSwitchReq) (assistantwire.ChatModelSwitchResult, error)
}

// AddRefusalChoices puts the model buttons on the cards of t's refused turn, which answered message original (""
// when it answered no single one: the buttons then only switch).
func AddRefusalChoices(ctx context.Context, host RefusalHost, l i18n.Lang, t assistantwire.ChatTarget, original string, cards ...*Card) {
	rt, err := host.ResolveTarget(ctx, t)
	if err != nil || rt.IsNew || !refusedTurn(rt.Session) {
		return
	}
	cat, err := host.SessionModelCatalog(ctx, assistantwire.ChatModelQuery{IncludeListed: true, Target: t, Lang: string(l)})
	if err != nil {
		return // the card still says why the turn stopped, and /modellist is there
	}
	choices := refusalChoices(rt.Session, cat)
	if len(choices) == 0 {
		return
	}
	hint, label := "refusal_resend_hint", "refusal_resend"
	if rt.Session.TurnErrorAfterWork || original == "" { // work already done is not to be done twice
		original, hint, label = "", "refusal_switch_hint", "refusal_switch"
	}
	var buttons []Button
	for _, m := range choices {
		name := strings.TrimSpace(m.Name)
		if name == "" {
			name = m.ID
		}
		value := map[string]any{"a": "refusal", "m": t.MachineID, "s": t.SessionID, "v": m.ID}
		if original != "" {
			value["r"] = original
		}
		buttons = append(buttons, Btn(i18n.T(l, "assistant-feishu_cards."+label, i18n.Args{"model": textfmt.Clip(textfmt.OneLine(name), 40)}), Default, value))
	}
	for _, c := range cards {
		if c != nil {
			c.Note(i18n.T(l, "assistant-feishu_cards."+hint)).Buttons(buttons...)
		}
	}
}

// RefusalChat is what the chat does for a press.
type RefusalChat interface {
	RefusalHost
	// Seen and Claim are the durable record of the messages taken in: one card sends the message once.
	Seen(id string) bool
	Claim(id string) (first bool, err error)
	// Read is the owner's message as it is now, and what of it went to t (no "/model …" before the words); ok is false
	// when it was recalled, can't be read, or is not the owner's own message (a card).
	Read(ctx context.Context, t assistantwire.ChatTarget, id string) (it Item, content Content, ok bool)
	// Resend sends that content of the owner's message it again under the ID as, and says what went wrong ("": nothing).
	Resend(ctx context.Context, as string, rt assistantwire.ChatResolved, t assistantwire.ChatTarget, it Item, content Content) (failure string)
}

// PressRefusal is a press of one of those buttons: it switches the refused conversation to the model and sends the
// message again. It returns the toast.
func PressRefusal(ctx context.Context, chat RefusalChat, l i18n.Lang, a *CardAction) (kind, text string) {
	card, model, original := a.Context.MessageID, a.Str("v"), a.Str("r")
	t := assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: a.Str("m"), SessionID: a.Str("s")}
	say := func(key string) string { return i18n.T(l, "assistant-feishu_cards."+key) }
	if card == "" || t.MachineID == "" || t.SessionID == "" || model == "" {
		return "info", say("card_expired")
	}
	rt, err := chat.ResolveTarget(ctx, t)
	if err != nil {
		return "error", say("model_unavailable")
	}
	if rt.IsNew || !refusedTurn(rt.Session) {
		return "info", say("card_expired") // answered, or going on, since
	}
	// Read before the switch: a message that can't be sent again must not leave half of what the button says done.
	var it Item // the owner's message
	var content Content
	if original != "" {
		if chat.Seen(card) {
			return "info", say("already_handled")
		}
		var ok bool
		if it, content, ok = chat.Read(ctx, t, original); !ok {
			return "error", say("refusal_message_gone")
		}
	}
	cat, err := chat.SessionModelCatalog(ctx, assistantwire.ChatModelQuery{IncludeListed: true, Target: t, Lang: string(l), Candidate: model})
	if err != nil {
		return "error", say("model_unavailable")
	}
	if !cat.CandidateListed {
		return "error", i18n.T(l, "assistant-feishu_cards.model_change_unknown", i18n.Args{"model": model})
	}
	receipt := i18n.T(l, "assistant-feishu_cards.model_change_done", i18n.Args{"model": model})
	if from := cat.Current.Model; from != model { // the same: an earlier press switched and got no further
		res, err := chat.SwitchSessionModel(ctx, assistantwire.ChatModelSwitchReq{Target: t,
			MessageID:      assistantwire.ChatMessageID("refusal:" + card + ":" + from + ":" + model),
			ListedLauncher: cat.Launcher, Patch: assistantwire.ChatModelPatch{Model: model}})
		receipt = ModelReceipt(l, res, err)
		if err != nil || res.Outcome != assistantwire.ChatSwitched && res.Outcome != assistantwire.ChatSwitching {
			return "error", receipt
		}
	}
	if original == "" {
		return "success", receipt
	}
	// Taken for good just before it is sent: an old card pressed again must not send the message twice, even when it
	// is unknown whether the first one arrived.
	if first, err := chat.Claim(card); err != nil {
		return "error", say("model_unavailable")
	} else if !first {
		return "info", say("already_handled")
	}
	if failure := chat.Resend(ctx, card, rt, t, it, content); failure != "" {
		return "error", failure
	}
	return "success", say("refusal_resent")
}
