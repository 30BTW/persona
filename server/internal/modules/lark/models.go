package lark

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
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
			text := i18n.T(l, cmp.Or(result.ReasonKey, "assistant-feishu_cards.model_refused"))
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

type modelDelivery struct {
	target botTarget
	rt     resolvedTarget
	body   string
	start  *proto.ExecutionSpec
}

func (s core) handleModel(ctx context.Context, ev botcard.MessageEvent, content botcard.Content, t botTarget, topic *feishuTopic, f FeishuFeatures) bool {
	d, matched := s.prepareModel(ctx, ev, content, t, topic, f)
	if d == nil {
		return matched
	}
	content.Text = d.body
	l := s.botLang(ctx)
	if err := s.sendResolved(i18n.With(ctx, l), &ev, content, d.target, topic, d.rt, d.start); err != nil {
		s.logf("bots: model send: %v", err)
		s.botNoteTo(ctx, topic.target(), ev.Message.MessageID, modelSendFailure(l, err, len(content.Media) > 0))
	}
	return true
}

// modelWords is a message's text to look for a model command in.
func modelWords(msgType string, content botcard.Content) string {
	if msgType != "post" || len(content.Media) == 0 {
		return content.Text
	}
	// Inline media can touch the preceding command without a space.
	return strings.NewReplacer("[图片]", " [图片]", "[视频]", " [视频]").Replace(content.Text) // i18n-ignore: botcard media marker
}

// A matched command with no delivery has already been answered. Otherwise
// callers can wrap the body for a to-do without resolving the target again.
func (s core) prepareModel(ctx context.Context, ev botcard.MessageEvent, content botcard.Content, t botTarget, topic *feishuTopic, f FeishuFeatures) (*modelDelivery, bool) {
	if topic != nil {
		content.Text = openingCommandWords(ev, content)
	}
	words := modelWords(ev.Message.MessageType, content)
	word, _, ok := parseBotCommand(words)
	verb := modelWord(word)
	if !ok || reservedModelWord(verb) {
		return nil, false
	}
	l := s.botLang(ctx)
	id := ev.Message.MessageID
	note := func(text string) {
		if t.Kind == targetMain && topic != nil {
			text = i18n.T(l, "assistant-feishu.main_chat") + "\n" + text
		}
		s.botNoteTo(ctx, topic.target(), id, text)
	}
	explicit := modelVerb(verb)
	if t.Agent() {
		if word == "/rt" && topic == nil {
			note(i18n.T(l, "assistant-feishu_cards.model_unavailable"))
			return nil, true
		}
		return nil, false
	}
	if err := s.botAllowed(l, f, t); err != nil {
		if explicit {
			note(err.Error())
		}
		return nil, explicit
	}
	ctx = i18n.With(ctx, l)
	rt, err := s.resolveBotTarget(ctx, t)
	var cat assistantwire.ChatModelCatalog
	if err == nil {
		// The catalog needs the resolved machine. A new start still needs
		// the original binding to distinguish an automatic backup from a pin.
		query := t
		query.MachineID, query.SessionID = rt.Machine, rt.Session.SessionID
		if !rt.IsNew {
			t = query
		}
		cat, err = s.h.SessionModelCatalog(ctx, assistantwire.ChatModelQuery{Target: query, Lang: string(l), IncludeListed: false})
	}
	if err != nil {
		if explicit {
			note(i18n.T(l, "assistant-feishu_cards.model_unavailable"))
		}
		return nil, explicit
	}
	c, matched := modelCommandFor(words, cat)
	if !matched {
		return nil, false
	}
	payload := c.body != "" || len(content.Media) > 0
	switch {
	case c.problem != "":
		note(i18n.T(l, c.problem))
		return nil, true
	case c.query:
		if payload {
			note(i18n.T(l, "assistant-feishu_cards.model_invalid"))
		} else {
			note(renderModelCatalog(l, cat))
		}
		return nil, true
	}
	var start *proto.ExecutionSpec
	if !c.literal {
		if rt.IsNew {
			if !payload {
				note(i18n.T(l, "assistant-feishu_cards.model_first"))
				return nil, true
			}
			if !c.reset {
				start = &c.patch
			}
		} else {
			res, err := s.h.SwitchSessionModel(ctx, assistantwire.ChatModelSwitchReq{Target: t, MessageID: assistantwire.ChatMessageID(id), Reset: c.reset, Patch: assistantwire.ChatModelPatch(c.patch)})
			reply := botcard.ModelReceipt(l, res, err)
			allowed := err == nil && res.Outcome == assistantwire.ChatSwitched || res.Outcome == assistantwire.ChatSwitching
			if payload && !allowed {
				reply += "\n" + i18n.T(l, "assistant-feishu_cards.model_unsent")
			}
			note(reply)
			if !allowed || !payload {
				return nil, true
			}
		}
	}
	return &modelDelivery{target: t, rt: rt, body: c.body, start: start}, true
}

// Transport errors can contain private paths or provider responses.
func modelSendFailure(l i18n.Lang, err error, media bool) string {
	var m *i18n.Message
	text := i18n.T(l, "assistant-feishu_cards.model_unsent")
	if errors.As(err, &m) {
		if strings.HasPrefix(m.Key, "assistant-feishu_cards.model_") {
			return i18n.T(l, m.Key) + "\n" + text
		}
		if len(m.Args) == 0 {
			return clip(oneLine(m.Text(l)), 200) + "\n" + text
		}
	}
	if media {
		return i18n.T(l, "assistant-feishu_cards.model_media_failed") + "\n" + text
	}
	return text
}

func renderModelCatalog(l i18n.Lang, cat assistantwire.ChatModelCatalog) string {
	state := i18n.T(l, "assistant-feishu_cards.model_fixed")
	if cat.Default {
		state = i18n.T(l, "assistant-feishu_cards.model_default")
	}
	if cat.Running {
		state += " · " + i18n.T(l, "assistant-feishu_cards.model_running")
	}
	if cat.Switching {
		state += " · " + i18n.T(l, "assistant-feishu_cards.model_transferring")
	}
	var names []string
	for _, a := range cat.Aliases {
		word := "/" + a.Name
		if !reservedModelWord(word) && !modelVerb(word) && !slices.Contains(names, word) {
			names = append(names, word)
		}
	}
	var b strings.Builder
	b.WriteString(i18n.T(l, "assistant-feishu_cards.model_summary", i18n.Args{"state": state, "current": botcard.ModelSpecText(cat.Current), "efforts": strings.Join(cat.Efforts, " / "), "aliases": cmp.Or(strings.Join(names, " "), "–")}))
	for _, row := range modelRows(cat.Choices) {
		spec := row.spec
		spec.Effort = strings.Join(row.efforts, "/")
		line := "\n• " + botcard.ModelSpecText(spec)
		if row.blocked {
			reason := cmp.Or(row.reason, i18n.T(l, "assistant-feishu_cards.model_blocked"))
			line += " · " + reason + botcard.ModelAlternatives(row.alts)
		}
		if b.Len()+len(line) > 16000 {
			return b.String() + "\n" + i18n.T(l, "assistant-feishu_cards.model_list_truncated")
		}
		b.WriteString(line)
	}
	return b.String()
}

type modelRow struct {
	spec    proto.ExecutionSpec
	blocked bool
	efforts []string
	reason  string
	alts    []proto.ExecutionSpec
}

// Keep catalog order within each group and list usable choices first.
func modelRows(choices []proto.CombinationVerdict) []modelRow {
	var rows []modelRow
	for _, blocked := range []bool{false, true} {
		index := map[proto.ExecutionSpec]int{}
		for _, v := range choices {
			if (v.Level == proto.CombinationBlocked) != blocked {
				continue
			}
			spec := v.Spec
			spec.Effort = ""
			i, ok := index[spec]
			if !ok {
				i = len(rows)
				index[spec] = i
				rows = append(rows, modelRow{spec: spec, blocked: blocked})
			}
			row := &rows[i]
			if e := v.Spec.Effort; e != "" && !slices.Contains(row.efforts, e) {
				row.efforts = append(row.efforts, e)
			}
			if !blocked {
				continue
			}
			if len(v.Reasons) > 0 && row.reason == "" {
				row.reason = strings.TrimSpace(v.Reasons[0].Text)
				if spec.Channel != "" {
					row.reason = strings.ReplaceAll(row.reason, spec.Channel, botcard.ChannelSelector(spec.Channel))
				}
			}
			for _, alt := range v.Alternatives {
				if len(row.alts) == 3 {
					break
				}
				if !slices.Contains(row.alts, alt) {
					row.alts = append(row.alts, alt)
				}
			}
		}
	}
	return rows
}

// addRefusalChoices offers other models on a refused turn's card (botcard/refusal.go), only in the owner's private chat
// with a Persona conversation: a group's topic has other readers, and /model works there.
func (s core) addRefusalChoices(ctx context.Context, l i18n.Lang, r *channel.Run, end channel.End, cards ...*botcard.Card) {
	t, original := botTargetOf(r), r.ReplyTo
	if end != channel.EndError || r.SessionID == "" || r.Ext["chat"] != "" || readRun(r.Ext) || t.Kind != targetPersona {
		return
	}
	if f, ready := s.feishuFeatures(ctx); !ready || !f.Cards || s.botAllowed(l, f, t) != nil {
		return
	}
	if len(r.Folded) > 0 || botcard.PVactRunID(r.ID) {
		original = "" // several messages, or a card button's reply (it answers the card): no one message to send again
	}
	botcard.AddRefusalChoices(ctx, s.h, l, t, original, cards...)
}

func (s core) refusalAction(ctx context.Context, a *botcard.CardAction) *botcard.CardResponse {
	l, mid := s.botLang(ctx), a.Context.MessageID
	if f, _ := s.feishuFeatures(ctx); s.botAllowed(l, f, botTarget{Kind: targetPersona}) != nil {
		return toast("info", i18n.T(l, "assistant-feishu_cards.card_expired"))
	}
	return s.runCardToastAction(ctx, "refusal:"+mid, a.Context.ChatID, mid, 2*time.Minute, false, func(ctx context.Context) (string, string) {
		return botcard.PressRefusal(i18n.With(ctx, l), refusalChat{s.h, s, l}, l, a)
	})
}

// refusalChat is the chat's side of a press (botcard.RefusalChat).
type refusalChat struct {
	botcard.RefusalHost
	s core
	l i18n.Lang
}

func (c refusalChat) Claim(id string) (bool, error) { return c.s.claimBotMessage(id, nil) }

func (c refusalChat) Seen(id string) bool {
	b := c.s.fbot()
	b.mu.Lock()
	defer b.mu.Unlock()
	c.s.loadBotLocked(context.Background())
	return slices.Contains(b.st.Seen, id)
}

func (c refusalChat) Read(ctx context.Context, t botTarget, id string) (it botcard.Item, content botcard.Content, ok bool) {
	items, err := c.s.botMessages(ctx, id)
	if err != nil || len(items) == 0 || items[0].Deleted || items[0].Sender.SenderType != "user" || c.s.botRecalled(id) {
		return it, content, false
	}
	it = items[0]
	content = botcard.ParseContent(it.MsgType, it.Body.Content, it.MentionList())
	if _, _, slash := parseBotCommand(content.Text); !slash || content.Forward {
		return it, content, true
	}
	cat, err := c.SessionModelCatalog(ctx, assistantwire.ChatModelQuery{Target: t, Lang: string(c.l)})
	if err != nil {
		return it, content, false // what the command was can't be told: better not sent than sent with it
	}
	return it, content, sentWords(&it, &content, cat)
}

// sentWords leaves in content what went to the conversation when the owner sent the message: the words after "/model …"
// or "/new", as feishuMessage takes them. The command is not run again. ok is false when nothing of it can be sent.
func sentWords(it *botcard.Item, content *botcard.Content, cat assistantwire.ChatModelCatalog) (ok bool) {
	if c, matched := modelCommandFor(modelWords(it.MsgType, *content), cat); matched {
		content.Text = c.body
		return c.problem == "" && !c.query && (c.body != "" || len(content.Media) > 0)
	}
	if len(content.Media) > 0 {
		return true // the bot's other commands are words alone
	}
	switch cmd, rest, _ := parseBotCommand(content.Text); cmd {
	case "/new", "/新对话": // i18n-ignore: command alias typed by the user
		words, task := newTaskWords(rest)
		if content.Text = words; task {
			it.ParentID = "" // an independent task quotes nothing
		}
		return words != ""
	default:
		if word, doubled := strings.CutPrefix(cmd, "/"); doubled && (botcard.IsCommandName(word) || botCommandTypo(word) != "") {
			content.Text = strings.TrimPrefix(strings.TrimSpace(content.Text), "/") // "//stop": the text itself, one slash off (botCommand)
		}
	}
	return true
}

func (c refusalChat) Resend(ctx context.Context, as string, rt resolvedTarget, t botTarget, it botcard.Item, content botcard.Content) string {
	var ev botcard.MessageEvent
	ev.Message.MessageID, ev.Message.ParentID, ev.Message.ChatType, ev.Message.MessageType = it.MessageID, it.ParentID, "p2p", it.MsgType
	if err := c.s.sendResolvedAs(ctx, as, &ev, content, t, nil, rt, nil); err != nil {
		c.s.logf("bots: send a refused message again: %v", err)
		return modelSendFailure(c.l, err, len(content.Media) > 0)
	}
	return ""
}
