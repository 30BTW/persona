package assistant

import (
	"context"
	"html"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/conversation/titles"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/titleguard"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

var (
	titleTopic               = titleguard.Topic
	cleanTitleNoise          = titleguard.CleanNoise
	contextBlock             = titleguard.ContextBlock
	cutRunes                 = titleguard.CutRunes
	stripTitleThinking       = titleguard.StripThinking
	firstTitleLine           = titleguard.FirstLine
	titleReplyIsThinkingLeak = titleguard.ReplyIsThinkingLeak
)

// Assistant conversations are titled "MMDD | kind | topic" (docs/assistant/assistant.md "Chat titles", the user's ask on 2026-11-01):
// MMDD is the day the conversation started in the user's time zone, kind one of titleKinds, topic within
// titleguard.TopicLimit. A conversation the hub starts is noted (titleNew); when its first turn ends (titleAfterTurn) the
// small-task model reads that exchange and names it, off the conversation's path: nothing waits for it and the
// assistant isn't asked to do anything. A scheduled task's conversation is "MMDD | scheduled | task name" from the start,
// with no model call; it stays the same however many runs go into it.
//
// The titles live in the assistant's store (settings assistant.titles) and go to the hub in the snapshot, which puts
// them on the session lists the apps get, so Claude and Codex conversations are named the same way and nothing is
// written into transcripts. A generic title or a thin first request leaves one refinement available through the
// third turn. A rename in the app (POST …/rename with a title) is recorded as the user's and always wins. The main
// conversation has no title of its own (the hub shows it as "Persona", #1313). A naming that ended without an answer
// leaves "explore | the first message" standing in, and a later turn names it again (#1532). An extension's rename is
// a hint, not a name (#3758): the model reads it with the first exchange, and a conversation the hub started is named
// all the same.

var titleKinds = titleguard.Kinds

const (
	maxTitleHint = 80 // characters of an extension's title (titleHinted) the model reads
	titleTask    = "定时"
	// titleReview is a weekly review meeting's conversation (#19127): "review | the meeting's name".
	titleReview = "评审" // i18n-ignore: one of titleKinds, the words a title's kind is written in
	// titleInbox is the inbox's AI twin's kind (#3264): the hub's own, not one the model picks (titleKinds).
	titleInbox    = "收件箱"
	titleFallback = "探索"
)

// What one naming may spend: each model call and the whole naming (reading the first exchange too); tests shorten
// them. The title model is often a thinking one behind a gateway: a title-sized call measured p50 6 s and p90 21.6 s
// there (#1532). Nothing waits for a title.
var (
	titleCallTimeout = 45 * time.Second
	titleBudget      = 2 * time.Minute
)

// titleMaxTokens is a title reply's room: a thinking model's thinking comes out of it (188-192 tokens of a 200 room
// left half a topic, #1532).
const titleMaxTokens = 1024

// The first three exchanges are enough to clarify the opening topic.
const maxTitleRefinementTurn = 3

// Who named a conversation.
const (
	titlePending = conversationhistory.TitlePending // started by the hub, named when its first turn ends
	titleAuto    = conversationhistory.TitleAuto
	titleByTask  = conversationhistory.TitleByTask
	titleByInbox = conversationhistory.TitleByInbox // the inbox's AI twin: "inbox | the item's title"
	titleByUser  = "user"
	// The assistant renamed it (conversation_rename): not replaced by the automatic title, the user's rename wins.
	titleByAssistant = conversationhistory.TitleByAssistant
)

// isMain: id is the main conversation (the assistant's machine is not checked: session ids are unique).
func (s *Service) isMain(ctx context.Context, id string) bool {
	return id != "" && s.settings(ctx).Main == id
}

// titleNew notes a conversation the hub just started, to name it after its first turn. A pending title is not
// published; naming publishes when it finishes.
func (s *Service) titleNew(machine, id string, started time.Time) {
	s.titles.InsertPending(machine, id, started, nil)
}

// titleFixed names a conversation the hub just started for something that has a name already: "MMDD | kind |
// topic" now, with no model call (a scheduled task's "scheduled | task name", the inbox's "inbox | the item's title").
func (s *Service) titleFixed(machine, id string, started time.Time, kind, topic string) {
	if s.titles.Fixed(machine, id, started, kind, topic, s.location(context.Background()), kind == titleInbox) {
		s.publish(context.Background())
	}
}

// titleSet records a title someone gave (user or assistant); a pending automatic one is not made any more.
func (s *Service) titleSet(machine, id, title, by string) {
	if s.titles.Set(machine, id, title, by) {
		s.publish(context.Background())
	}
}

// titleHinted records the title an extension gave conversation id (its rename, #3758) as a hint. A conversation the
// hub started is still named after its first turn, with the hint to go by, and one already named keeps its name (the
// node shows the hint until then: it renamed the session). One the hub never noted shows the hint, by: extension,
// until the user, the assistant or the extension again renames it.
func (s *Service) titleHinted(machine, id, hint string) {
	if s.titles.Hinted(machine, id, hint) {
		s.publish(context.Background())
	}
}

// renameConversation names an assistant conversation for the assistant's conversation_rename: like the app's "Rename",
// Claude's transcript gets the title too. A new Codex conversation uses the guarded native update
// from titleSet, since the ordinary writer would append a Claude custom-title line to its rollout.
func (s *Service) renameConversation(ctx context.Context, c proto.Session, title, by string) error {
	if c.Agent != "codex" {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := s.call(cctx, c.MachineID, DeviceSessionRename, map[string]any{"session_id": c.SessionID, "title": title}, nil); err != nil {
			return err
		}
	}
	s.titleSet(c.MachineID, c.SessionID, title, by)
	s.invalidateSpaceCatalog()
	return nil
}

// titleMachine adapts the owner query to the sidebar offline-metadata port, which takes a context.
func (s *Service) titleMachine(_ context.Context, id string) string {
	return s.titles.Machine(id)
}

// titleOf adapts the owner query to the sidebar offline-metadata port, which takes no context and returns the source
// and start time. It is the boundary conversion the sidebar package declares; direct callers use the owner.
func (s *Service) titleOf(id string) (string, time.Time) {
	return s.titles.Of(id)
}

// titleAfterTurn runs in the background. Recheck once if an early turn ended while naming was in flight.
func (s *Service) titleAfterTurn(ctx context.Context, machine, id string) {
	if s.titleForEndedTurn(ctx, machine, id) {
		s.titleForEndedTurn(ctx, machine, id)
	}
}

func (s *Service) titleForEndedTurn(ctx context.Context, machine, id string) (again bool) {
	turn, began := s.titles.Begin(id, func() bool { return s.isMain(context.Background(), id) })
	if !began {
		return false
	}
	refining := turn.Refining()
	hint := turn.Hint()
	started := turn.Started()
	defer func() {
		again = s.titles.Finish(turn)
	}()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), titleBudget)
	defer cancel()
	limit := 2 // stop at the second prompt when naming from the first exchange
	if refining {
		limit = maxTitleRefinementTurn + 1
	}
	exchanges, read := s.titleExchanges(ctx, machine, id, limit)
	if refining {
		if !read || len(exchanges) < 2 {
			return false
		}
		if len(exchanges) > maxTitleRefinementTurn {
			s.titles.ConsumeRefinement(turn)
			return false
		}
		last := exchanges[len(exchanges)-1]
		if !last.closed {
			// Old transcripts may have no explicit end. Wait for a reply and the turn-ended signal,
			// and skip a turn already reported working again when the signal reached us late.
			if last.reply == "" {
				return false
			}
			if c, ok := s.session(ctx, machine, id); ok && c.Status == proto.StatusWorking {
				return false
			}
		}
	} else {
		if len(exchanges) == 0 {
			// The session list can still have the first message when its transcript is not ready.
			c, _ := s.session(ctx, machine, id)
			exchanges = []titleExchange{{user: c.Title}}
		}
		exchanges = exchanges[:1]
	}
	input := prepareTitleInput(exchanges, hint)
	if refining {
		if !slices.ContainsFunc(input.Exchanges[1:], titleExchangeHasDetail) {
			if len(exchanges) == maxTitleRefinementTurn {
				s.titles.ConsumeRefinement(turn)
			}
			return false
		}
		if !s.titles.ConsumeRefinement(turn) {
			return false
		}
	}
	title, final, provisional := s.makeTitle(ctx, started, input)

	if !s.titles.CommitAuto(turn, title, final, provisional, refining) {
		return false
	}
	if final {
		s.logf("assistant conversation %s: titled %q", short(id), title)
	} else {
		s.logf("assistant conversation %s: titled %q for now, the model was out of reach (named again after a later turn)", short(id), title)
	}
	s.publish(context.Background())
	return false
}

type titleExchange struct {
	user, reply string
	closed      bool
}

// titleExchanges reads from the opening prompt even if several turns have already ended.
// Cap paging for tool-heavy histories and only refine when the early window can be established.
func (s *Service) titleExchanges(ctx context.Context, machine, id string, limit int) ([]titleExchange, bool) {
	var exchanges []titleExchange
	after := 0
	for range 3 {
		var page historyPage
		if err := s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": id, "after_seq": after, "lazy_images": true}, &page); err != nil {
			s.logf("title %s: %v", short(id), err)
			break
		}
		for _, it := range page.Items {
			switch {
			case it.Kind == proto.KindText && it.Role == "user" && !it.Queued && strings.TrimSpace(it.Text) != "":
				exchanges = append(exchanges, titleExchange{user: transcript.DisplayUserPrompt(it)})
				if len(exchanges) == limit {
					return exchanges, !page.Fallback
				}
			case len(exchanges) == 0:
			case it.Kind == "turn_duration":
				exchanges[len(exchanges)-1].closed = true
			case it.Kind == proto.KindText && it.Role == "assistant" && !it.Narration && strings.TrimSpace(it.Text) != "":
				exchanges[len(exchanges)-1].reply = it.Text
			}
		}
		if !page.MoreAfter || page.Fallback {
			return exchanges, !page.Fallback
		}
		if len(page.Items) == 0 || page.Items[len(page.Items)-1].Seq <= after {
			break
		}
		after = page.Items[len(page.Items)-1].Seq
	}
	return exchanges, false
}

const (
	titleDialogueRunes = 2400 // split evenly across the user and assistant lines of each exchange
	titleContextRunes  = 1050 // split across exchanges so a long opening cannot crowd out later context
	titleContextBlocks = 3    // per exchange
	titleExcerptRunes  = 350
)

func prepareTitleInput(exchanges []titleExchange, hint string) prompts.SessionTitleInput {
	textLimit := titleDialogueRunes / (2 * len(exchanges))
	contextLimit := titleContextRunes / len(exchanges)
	input := prompts.SessionTitleInput{Source: cutRunes(oneLine(hint), maxTitleHint)}
	for _, turn := range exchanges {
		user, contexts := titleMessageExcerpts(turn.user, contextLimit)
		exchange := prompts.SessionTitleExchange{
			User:     strings.TrimSpace(textfmt.Cut(user, textLimit)),
			Reply:    strings.TrimSpace(textfmt.Cut(wire.AssistantCardText(compat.StripContextBlocks(turn.reply, " ", false)), textLimit)),
			Contexts: contexts,
		}
		input.Exchanges = append(input.Exchanges, exchange)
	}
	return input
}

// The Inbox clients append parenthesized connector instructions after the sender and message preview.
// i18n-ignore: the full-width brackets and colon are matched as the clients write them.
var titleContextSourceNote = lazyre.New(`(?m)^[ \t]*[（(][^\n]*(?:\bfeedId\b|\baccount_id\b[^\n]*\bmailbox\b|[:：][ \t]*https?://)[^\n]*[）)][ \t]*$`)

func titleMessageExcerpts(raw string, budget int) (string, []prompts.SessionTitleContext) {
	raw = transcript.StripAutomaticPromptContext(transcript.StripInterject(raw))
	blocks := compat.FindContextBlocks(raw)
	if len(blocks) == 0 {
		return raw, nil
	}
	var text strings.Builder
	var excerpts []prompts.SessionTitleContext
	pos := 0
	for _, block := range blocks {
		text.WriteString(raw[pos:block.Start()])
		text.WriteByte(' ')
		pos = block.End()
		if len(excerpts) == titleContextBlocks || budget == 0 || strings.TrimSpace(block.Attrs()) == "" {
			continue
		}
		attrs := contextAttrs(block.Attrs())
		title := strings.TrimSpace(attrs["title"])
		switch attrs["kind"] {
		case "snapshot", "message-source", "instructions", "skill-instructions", "file-instructions", "workspace", "side-conversation", "engine-switch":
			continue
		case "forward", "context":
		default:
			if title == "" {
				continue
			}
		}
		// i18n-ignore: the title prompts/assistant/relay.md writes, matched as it is written.
		if strings.HasPrefix(title, "来自对话「") && prompts.ParseRelaySource(raw[block.Start():block.End()]) != nil {
			continue // conversation_new's source header describes its transport
		}
		body := raw[block.OpenEnd():block.CloseAt()]
		// The server's Inbox handoff wrapper carries its subject in the title. Its body is tool guidance.
		if strings.Contains(firstTitleLine(body), "inbox_suggest") &&
			(strings.HasPrefix(title, "Inbox matter · ") || strings.HasPrefix(title, "收件箱事件 · ") || strings.HasPrefix(title, "受信箱の案件 · ")) { // i18n-ignore: prompts/inbox/handoff.md's titles
			body = ""
		}
		body = compat.StripContextBlocks(html.UnescapeString(body), " ", false)
		body = titleContextSourceNote.ReplaceAllString(body, "")
		excerpt := prompts.SessionTitleContext{
			Title:   takeTitleContextRunes(firstNonEmpty(title, attrs["chat"], attrs["project"]), maxTitleHint, &budget),
			Source:  takeTitleContextRunes(firstNonEmpty(attrs["author"], attrs["source"]), maxTitleHint, &budget),
			Excerpt: takeTitleContextRunes(cleanTitleNoise(body), titleExcerptRunes, &budget),
		}
		if excerpt != (prompts.SessionTitleContext{}) {
			excerpts = append(excerpts, excerpt)
		}
	}
	text.WriteString(raw[pos:])
	return text.String(), excerpts
}

func takeTitleContextRunes(value string, limit int, budget *int) string {
	value = strings.TrimSpace(textfmt.Cut(oneLine(value), min(limit, *budget)))
	// Count the characters the template can emit after escaping attributes or excerpts.
	for i, r := range value {
		cost := 1
		switch r {
		case '&':
			cost = len("&amp;")
		case '<', '>':
			cost = len("&lt;")
		case '"', '\'':
			cost = len("&quot;")
		}
		if cost > *budget {
			return strings.TrimSpace(value[:i])
		}
		*budget -= cost
	}
	return value
}

// Match whole phrases made only of generic actions, acknowledgments and placeholders. Even a short identifier
// such as SSH or #42 makes a difference, so length alone cannot decide whether a request is thin.
var genericTitleText = lazyre.New(`(?i)^(?:[\s\p{Zs}\p{P}]+|\b(?:` +
	`please|help|me|can|could|you|i|will|am|just|do|it|this|that|the|a|an|any|to|for|at|into|with|before|` +
	`still|ahead|go|take|look|looking|check|checking|see|review|reviewing|investigate|research|analyze|analysis|` +
	`summarize|handle|fix|debug|continue|follow|up|new|chat|task|issue|problem|update|status|finding|findings|` +
	`details|log|logs|mr|pr|cr|read-only|pre-release|release|thanks|ok|done)\b|` +
	`请|帮我|麻烦|一下|看一看|看一下|看看|看下|查看|看|检查|查一下|核对|排查|分析|代码评审|评审|审查|修复|调研|研究|` + // i18n-ignore: words people write, matched in their messages
	`处理|探索|总结|跟进|继续|这个|那个|问题|日志|上线前|发布前|只读|新对话|好的|收到|` + // i18n-ignore: as above
	`お願い|お願いします|確認|調査|調べて|見て|見てください|して|ください|レビュー|修正|続けて|この|それ|問題|対応|了解)*$`) // i18n-ignore: as above

func titleExchangeHasDetail(exchange prompts.SessionTitleExchange) bool {
	return !genericTitleText.MatchString(exchange.User) || !genericTitleText.MatchString(exchange.Reply) || len(exchange.Contexts) > 0
}

// makeTitle asks the model for "kind | topic" and falls back to "explore | the start of the first message".
// Each way an answer can go wrong gets one more call, within the naming's time: no answer (the call ran out of time,
// a gateway error: ai.Transient), a reply stopped at max_tokens (half a title even when it has the format: the
// thinking used the room, so twice the room) and an answer that breaks the format or is too long (told which). final is
// false when the naming ended for want of an answer rather than because of one (also when there was no first message
// to read): the title is a stand-in then, and a later turn names the conversation again. A refinement gets one model
// call and returns an empty title on failure or a generic answer, keeping the existing title.
func (s *Service) makeTitle(ctx context.Context, started time.Time, input prompts.SessionTitleInput) (title string, final, provisional bool) {
	first := input.Exchanges[0]
	refining := len(input.Exchanges) > 1
	thin := !refining && len(first.Contexts) == 0 && genericTitleText.MatchString(first.User) && genericTitleText.MatchString(input.Source)
	day := titles.Day(started, s.location(ctx))
	fallback := func(final, answered bool) (string, bool, bool) {
		if refining {
			return "", true, false
		}
		topic := titleTopic(first.User)
		if genericTitleText.MatchString(first.User) && len(first.Contexts) > 0 {
			excerpt := first.Contexts[0]
			topic = titleTopic(firstNonEmpty(excerpt.Title, excerpt.Excerpt, excerpt.Source))
		}
		if topic == "" {
			topic = titleTopic(input.Source)
		}
		if topic == "" {
			topic = "新对话"
		}
		return titleguard.Compose(day, titleFallback, topic, titleguard.LeadingTag(first.User)), final, answered && (thin || genericTitleText.MatchString(topic))
	}
	if first.User == "" && len(first.Contexts) == 0 && !refining {
		return fallback(false, false)
	}
	locale := s.hello(ctx).Locale
	limit, room := titleguard.TopicLimit(locale), titleMaxTokens
	input.SessionTitle = prompts.SessionTitle{Language: answerLanguage(locale), TopicMax: limit.Max()}
	system := prompts.RenderSessionTitle(input.SessionTitle)
	model := s.models().PurposeModel("assistant.title")
	var failed, cut, misformed bool // each once
	for {
		cctx, cancel := context.WithTimeout(ctx, titleCallTimeout)
		r, err := model.Chat(cctx, ai.Request{
			System:          system,
			Messages:        []ai.Message{{Role: ai.RoleUser, Content: prompts.RenderSessionTitleInput(input)}},
			MaxTokens:       room,
			DisableThinking: true,
		})
		cancel()
		switch {
		case refining && (err != nil || r.Truncated):
			return "", true, false
		case err != nil && ai.Transient(err) && !failed && ctx.Err() == nil:
			s.logf("title: %v (asking once more)", err)
			failed = true
			continue
		case err != nil: // a model that isn't set up or turned it down answers the same next time: that's final
			if !ai.IsPaused(err) {
				s.logf("title: %v", err)
			}
			return fallback(!ai.Transient(err) && !ai.IsPaused(err), false)
		case r.Truncated && !cut:
			cut, room = true, room*2
			continue
		case r.Truncated:
			return fallback(false, false)
		}
		// A relay that surfaces the model's reasoning as text can answer with a cut-off monologue line (title_guard.go).
		// It is never accepted as the topic, not even with a known kind prefix; it spends the same one format retry.
		cleaned := stripTitleThinking(r.Text)
		leaked := titleReplyIsThinkingLeak(cleaned)
		kind, topic, ok := titleguard.Parse(cleaned, limit)
		tooLong := !ok && !leaked && kind != "" && topic != ""
		generic := genericTitleText.MatchString(topic)
		if refining && (!ok || leaked || generic) {
			return "", true, false
		}
		if ok && !leaked {
			return titleguard.Compose(day, kind, topic, titleguard.LeadingTag(first.User)), true, thin || generic
		}
		if misformed {
			if tooLong { // still: cut it
				topic = limit.Cut(topic)
				return titleguard.Compose(day, kind, topic, titleguard.LeadingTag(first.User)), true, thin || genericTitleText.MatchString(topic)
			}
			return fallback(true, true)
		}
		if leaked {
			s.logf("title: dropped thinking leakage %q (asking once more)", cutRunes(oneLine(r.Text), 80))
		}
		misformed, input.Retry = true, cutRunes(oneLine(r.Text), 60)
		if tooLong {
			input.TooLong = limit.Count(topic)
		}
	}
}

// titlesHost adapts the Service to the owner's narrow store/log port; the store is fetched per operation so a
// swapped store is followed.
type titlesHost struct{ s *Service }

func (h titlesHost) Store() titles.Store { return h.s.store() }
func (h titlesHost) Logf(format string, args ...any) {
	h.s.logf(format, args...)
}
