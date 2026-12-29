package orcahost

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textlang"
)

// Codex can ask a question and keep working. Orca marks the main agent waiting,
// even after the turn ends, until a reply or "Not now". Only blocking prompts
// appear in currentRequests. Never infer an open question from prose or history alone.
func (c orcaChat) awaitingReply() bool {
	return c.agent == "codex" && c.row != nil && c.row.OwnState() == "waiting" && c.row.PaneState() == "waiting"
}

type waitingChat struct {
	persona string
	async   bool
	head    *orcart.Head
}

// A blocking request takes a response through Orca's prompt API. A question
// from a journal message takes a quoted reply instead. Only the bridge chooses
// the latter, never a field of a request on the wire.
type chatPrompt struct {
	key       string
	request   orcart.Prompt
	questions []proto.Question
}

type asyncScan struct {
	cursor orcart.HistoryCursor
	prompt chatPrompt
}

func (b *Bridge) chatPrompts(ctx context.Context, orca string, chat waitingChat) ([]chatPrompt, error) {
	ps, err := b.c.Prompts(ctx, orca)
	if err != nil {
		return nil, err
	}
	if len(ps) > 0 || !chat.async {
		out := make([]chatPrompt, 0, len(ps))
		for _, p := range ps {
			out = append(out, chatPrompt{key: orcaPromptKey(orca, p), request: p})
		}
		return out, nil
	}
	hd := chat.head
	if hd == nil {
		return nil, errors.New("could not check the waiting chat's history")
	}
	if len(hd.Prompts) > 0 {
		return nil, nil
	}
	// The queue can change without a journal write. Check it even on a cache hit.
	cursor := orcart.HistoryCursor{Epoch: hd.Epoch, Sequence: hd.Live}
	scan, ok := b.async[orca]
	if !ok || cursor != scan.cursor || hd.Live == 0 {
		p, err := (&chatJournal{c: b.c, orca: orca}).asyncQuestion(ctx)
		if err != nil {
			return nil, err
		}
		scan = asyncScan{cursor: cursor, prompt: p}
		if b.async == nil {
			b.async = make(map[string]asyncScan)
		}
		b.async[orca] = scan
	}
	if scan.prompt.questions == nil || scan.prompt.queued(hd) {
		return nil, nil
	}
	return []chatPrompt{scan.prompt}, nil
}

// Read backwards past intervening tools and narration. Stop at the latest
// owner message or question, even if that question cannot be displayed.
func (j *chatJournal) asyncQuestion(ctx context.Context) (chatPrompt, error) {
	direction, place, size := "tail", int64(0), journalNear
	for n := 0; n < backRows; {
		page, err := j.read(ctx, direction, place, size)
		if err != nil {
			return chatPrompt{}, err
		}
		for _, row := range slices.Backward(ownRows(page.Items)) {
			b := row.Body
			if b.Kind != journalwire.KindMessage {
				continue
			}
			if b.Role == journalwire.RoleSystem && slices.ContainsFunc(b.Blocks, func(block orcart.JournalBlock) bool {
				return block.Type == journalwire.BlockText && strings.TrimSpace(block.Text) == orcaInterrupted
			}) {
				return chatPrompt{}, nil
			}
			if b.Role == journalwire.RoleUser && b.Command == nil && !onlyResults(b) {
				if from, source := rowProvenance(b); from == "" && source == nil {
					return chatPrompt{}, nil
				}
			}
			if b.Role != journalwire.RoleAssistant {
				continue
			}
			for _, block := range slices.Backward(b.Blocks) {
				if block.Type == journalwire.BlockToolCall && block.Name == codexAsyncQuestion {
					return asyncPrompt(j.orca, j.epoch, row, block), nil
				}
			}
		}
		first := firstPlace(page)
		if !page.HasOlder || first == 0 || place > 0 && first >= place {
			break
		}
		n += max(1, len(page.Items))
		direction, place, size = "before", first, min(2*size, journalRows)
	}
	return chatPrompt{}, nil
}

func asyncPrompt(orca, epoch string, row orcart.JournalItem, block orcart.JournalBlock) chatPrompt {
	var input struct {
		Questions []struct {
			Title   string   `json:"title"`
			Options []string `json:"options"`
		} `json:"questions"`
	}
	if epoch == "" || row.ItemID == "" || row.Revision <= 0 || row.Shortened || block.CallID == "" ||
		json.Unmarshal(block.Input, &input) != nil || len(input.Questions) == 0 {
		return chatPrompt{}
	}
	var questions []proto.Question
	for _, q := range input.Questions {
		if strings.TrimSpace(q.Title) == "" {
			return chatPrompt{}
		}
		pq := proto.Question{Question: q.Title, Options: []proto.QuestionOption{}}
		for _, label := range q.Options {
			if strings.TrimSpace(label) == "" {
				return chatPrompt{}
			}
			pq.Options = append(pq.Options, proto.QuestionOption{Label: label})
		}
		questions = append(questions, pq)
	}
	if proto.HasDuplicateQuestionText(questions) {
		return chatPrompt{}
	}
	// Orca revises the same row as narration arrives. Change cards only when
	// the question itself, its call, or the journal incarnation changes.
	content, _ := json.Marshal(questions)
	key := fmt.Sprintf("async/%q/%q/%q/%q/%x", orca, epoch, row.ItemID, block.CallID, sha256.Sum256(content))
	return chatPrompt{key: key, questions: questions}
}

func (p chatPrompt) replyCard(persona, failed string) *proto.Interaction {
	ix := &proto.Interaction{SessionID: persona, Kind: proto.IxQuestion, ToolName: codexAsyncQuestion, Questions: slices.Clone(p.questions)}
	if failed != "" {
		ix.Questions[0].Question = joinParagraphs(failed, ix.Questions[0].Question)
	}
	return ix
}

// Orca's reply-as-message format quotes each title on one line. Keep the
// original titles for the reply even when the card carries a delivery warning.
var asyncBreaks = lazyre.New(`[\r\n]+`)

func asyncQuote(title string) string {
	return "> " + asyncBreaks.ReplaceAllString(title, " ") + "\n\n"
}

func (p chatPrompt) queued(hd *orcart.Head) bool {
	for _, m := range hd.Queue {
		text, _ := promptText(m, true)
		for _, q := range p.questions {
			quote := asyncQuote(q.Question)
			if strings.HasPrefix(text, quote) || strings.Contains(text, "\n\n"+quote) {
				return true
			}
		}
	}
	return false
}

func (p chatPrompt) reply(ix *proto.Interaction, res proto.Resolution) string {
	var parts []string
	for i, q := range p.questions {
		answer := strings.TrimSpace(res.Answers[ix.Questions[i].Question])
		if answer == "" {
			return ""
		}
		parts = append(parts, asyncQuote(q.Question)+answer)
	}
	return strings.Join(parts, "\n\n")
}

// Messages have no expectedRevision. Recheck the live row, blocking requests
// and journal independently of the polling cache before sending to this chat.
func (b *Bridge) stillAsking(ctx context.Context, orca string, p chatPrompt) (bool, error) {
	ps, err := b.c.Prompts(ctx, orca)
	if err != nil || len(ps) > 0 {
		return false, err
	}
	j := chatJournal{c: b.c, orca: orca}
	current, err := j.asyncQuestion(ctx)
	if err != nil || current.key != p.key {
		return false, err
	}
	hd, err := b.c.Head(ctx, orca)
	if err != nil {
		return false, err
	}
	if len(hd.Prompts) > 0 || hd.Epoch != j.epoch || p.queued(hd) {
		return false, nil
	}
	if hd.Live != j.live || len(hd.Held) > 0 {
		return false, errors.New("chat changed while checking the reply")
	}
	trees, _, _, err := b.c.Worktrees(ctx, "")
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(orcaOpenChats(trees, nil), func(c orcaChat) bool { return c.orca == orca && c.awaitingReply() }), nil
}

func (b *Bridge) replyToQuestion(ctx context.Context, mine *orcaAsk, p chatPrompt, ix *proto.Interaction, res proto.Resolution) string {
	if res.Dismiss || res.Cancel || res.AnsweredBy != "" {
		return ""
	}
	text := p.reply(ix, res)
	lang := i18n.Resolve(textlang.Of(p.questions[0].Question)).Or(i18n.En)
	ok, err := b.stillAsking(ctx, mine.orca, p)
	if err != nil || text == "" {
		return i18n.T(lang, "node-orca.reply_failed")
	}
	b.mu.Lock()
	live := b.asks[p.key] == mine && b.orcaOf[ix.SessionID] == mine.orca && !b.closed[ix.SessionID]
	b.mu.Unlock()
	if !ok || !live || ctx.Err() != nil {
		return ""
	}
	// Stable across restarts. Let Orca deliver into the running turn when
	// supported. The regular Steer action can stop a turn, so never use it here.
	w := b.write(mine.orca, "")
	w.OperationID = orcart.OperationID(time.UnixMilli(0), ix.ID)
	queued, err := b.c.SendChat(ctx, w, text, nil, true)
	b.wroteTo(mine.orca)
	if queued {
		b.queueChanged(mine.orca)
	}
	if err == nil {
		return ""
	}
	if orcart.Refused(err) && !orcart.IsCode(err, "agent_session_operation_conflict") {
		return i18n.T(lang, "node-orca.reply_failed")
	}
	return i18n.T(lang, "node-orca.reply_unknown")
}
