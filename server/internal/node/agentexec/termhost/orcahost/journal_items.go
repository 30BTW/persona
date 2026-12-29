package orcahost

import (
	"cmp"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A chat's journal rows as Persona's items (docs/integrations/runtimes.md "Content"): the words of the user and the
// agent, its thinking, its tool calls with what they gave (journal_tools.go), its file changes (journal_edits.go), its
// background work and Orca's notes people care about (journal_notes.go). Turns, prompts (cards) and Orca's own
// bookkeeping make no item, and neither do the rows a subagent wrote: they are not the chat's own conversation.
//
// Most items use "<seq>#<n>". A call is n and its result n+1, however often the row is revised. A submitted
// message can move even after the first handover. Its row id survives those moves (#48621).

// itemsVersion is raised when rows an app may hold become other items, so that it reads its pages again: .items2 read
// Orca's envelopes and NO_REPLY quiet ends, .items3 added user pictures and .items4 identifies submitted messages by row.
const itemsVersion = ".items4"

const sentItemPrefix = "orca-msg-"

// Orca names a submitted row "orca:<escaped clientMessageId>". Keep that identity separate from its current
// position and encode the opaque part for use in item URLs. The suffix counts items within this row alone.
func journalItemID(row *orcart.JournalItem, block int) string {
	if row.Body.Kind == journalwire.KindMessage && row.Body.Role == journalwire.RoleUser {
		if key, ok := strings.CutPrefix(row.ItemID, "orca:"); ok && key != "" {
			return fmt.Sprintf("%s%s#%d", sentItemPrefix, base64.RawURLEncoding.EncodeToString([]byte(key)), block)
		}
	}
	return positionID(row, block)
}

func positionID(row *orcart.JournalItem, block int) string {
	return fmt.Sprintf("%d#%d", row.Sequence, int(row.SequenceIndex)*rowItemsMost+block)
}

// rowItemsMost keeps the numbers of rows written together (one sequence) apart: more than any row gives.
const rowItemsMost = 10_000

// itemOptions say which items chatItems makes of the rows it is given.
type itemOptions struct {
	// shown: the rows asked for (nil: all). The others are only there for a change to find its call, and a call its
	// change; a call goes out again with a change that is shown, since the change is on it.
	shown func(orcart.JournalItem) bool
	// from: the first place asked for. A row before it makes no item in any case, and neither does its change after it.
	from int64
	// whole: long texts are not cut as a page cuts them.
	whole bool
	// again: for a reader who may have the rows as they were before: an item a row does not have any more is taken back.
	again bool
	// images: when non-nil, records each emitted user KindImage item's source block by item ID (for session.image).
	images map[string]orcart.JournalBlock
}

// chatItems are the items of a stretch of a chat's journal, oldest first.
func chatItems(rows []orcart.JournalItem, opts itemOptions) []proto.Item {
	rows = ownRows(rows)
	of, taken := callChanges(rows)
	w := itemWriter{items: []proto.Item{}, whole: opts.whole, again: opts.again, images: opts.images}
	shown := func(i int) bool { return opts.shown == nil || opts.shown(rows[i]) }
	for i, row := range rows {
		w.row, w.n = row, 0
		w.muted = row.Sequence < opts.from || !shown(i) && !slices.ContainsFunc(of[i], shown)
		switch row.Body.Kind {
		case journalwire.KindMessage:
			w.message(row.Body)
		case journalwire.KindToolCall:
			changes := make([]fileChange, 0, len(of[i]))
			for _, j := range of[i] {
				changes = append(changes, changeOf(rows[j].Body.Path, rows[j].Body.Patch))
			}
			w.call(row.Body, changes)
		case journalwire.KindDiff:
			if !taken[i] {
				w.edits(changesOf(row.Body), journalwire.CallCompleted, nil)
			}
		default:
			w.note(row.Body)
		}
	}
	return w.items
}

// ownRows are the rows the chat's own agent (and its user, and Orca) wrote, oldest first, whichever order they came in.
func ownRows(rows []orcart.JournalItem) []orcart.JournalItem {
	own := slices.DeleteFunc(slices.Clone(rows), func(row orcart.JournalItem) bool { return row.AgentID != "" })
	slices.SortStableFunc(own, func(a, b orcart.JournalItem) int {
		return cmp.Or(cmp.Compare(a.Sequence, b.Sequence), cmp.Compare(a.SequenceIndex, b.SequenceIndex))
	})
	return own
}

// itemWriter numbers the items of a row and gives them its place and time.
type itemWriter struct {
	items  []proto.Item
	row    orcart.JournalItem
	n      int  // the row's items so far
	muted  bool // the row is only there to pair others
	whole  bool
	again  bool
	open   []string // calls in their block form not answered yet, oldest first
	images map[string]orcart.JournalBlock
}

func (w *itemWriter) add(it proto.Item) {
	n := w.n
	w.n++
	if w.muted {
		return
	}
	it.ID, it.Seq = journalItemID(&w.row, n), int(w.row.Sequence)
	if strings.HasPrefix(it.ID, sentItemPrefix) {
		it.PreviousID = proto.UserInputItemID(positionID(&w.row, n))
	}
	if it.TS.IsZero() {
		it.TS = w.observed()
	}
	switch {
	case w.whole:
		it = transcript.FullItem(it)
	case it.FullSize == 0: // else its text is cut as a page's already (result)
		it = transcript.LightItem(it)
	}
	w.items = append(w.items, it)
}

func (w *itemWriter) observed() time.Time { return time.UnixMilli(w.row.ObservedAt).UTC() }

func (w *itemWriter) notice(text string) {
	w.add(proto.Item{Role: "system", Kind: proto.KindNotice, Text: text})
}

// message writes a message's words, and the tool calls and results older rows hold as its blocks. A reply that only says
// there is nothing to say is the quiet end it is in a transcript (docs/integrations/orca.md "A quiet end").
func (w *itemWriter) message(body orcart.JournalBody) {
	if body.Role == journalwire.RoleAssistant {
		if _, quiet := replyWords(body); quiet {
			w.add(transcript.OrcaQuietReply(proto.Item{Role: "assistant", Kind: proto.KindText}))
			return
		}
	}
	for i, block := range body.Blocks {
		switch block.Type {
		case journalwire.BlockText:
			w.words(body, block)
		case journalwire.BlockImage:
			if body.Role == journalwire.RoleUser {
				w.userImage(body, block)
			}
		case journalwire.BlockToolCall:
			if block.Name == codexAsyncQuestion {
				continue
			}
			id := firstOf(string(block.CallID), fmt.Sprintf("%s#%d", w.row.ItemID, i))
			tool, in := chatCall(block.Name, block.Input, nil)
			w.add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: tool, ToolUseID: id, ToolInput: in.wire()})
			w.open = append(w.open, id)
		case journalwire.BlockToolResult:
			w.add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: w.answered(string(block.CallID)), Text: block.Output, IsError: block.IsError})
		case journalwire.BlockTask, journalwire.BlockSubagent:
			w.task(block)
		}
	}
}

// codexAsyncQuestion is a question Codex asks without waiting. The journal keeps the accompanying words.
// async_questions.go presents the live question separately. No tool result follows this block.
const codexAsyncQuestion = "request_user_input_async"

// words is one text block of a message.
func (w *itemWriter) words(body orcart.JournalBody, block orcart.JournalBlock) {
	if strings.TrimSpace(block.Text) == "" {
		return
	}
	switch body.Role {
	case journalwire.RoleUser:
		w.userWords(body, block.Text)
	case journalwire.RoleAssistant:
		w.reply(block.Text)
	case journalwire.RoleReasoning:
		w.add(proto.Item{Role: "assistant", Kind: proto.KindThinking, Text: block.Text})
	case journalwire.RoleSystem:
		w.said(block.Text, block.Tone)
	}
}

// reply is what the agent said, without Orca's quiet marker, and after its words the pages it shows in them (visual.go). A
// page has the number after the one before it and the words the first, also while a reply that begins with a page has none
// yet. While it was written, the line that asks for its first page was words as far as it went, and so was the marker:
// whoever has those has them taken back.
func (w *itemWriter) reply(text string) {
	words, pages := transcript.OrcaVisuals(text)
	words, _ = transcript.ReadOrcaReply(words)
	switch {
	case words != "":
		w.add(proto.Item{Role: "assistant", Kind: proto.KindText, Text: words})
	case w.again && w.row.Revision > 1:
		w.add(proto.Item{Role: "assistant", Kind: proto.KindText, Withdrawn: true})
	default:
		w.n++
	}
	for _, page := range pages {
		w.add(proto.Item{Role: "assistant", Kind: proto.KindVisualization, Visualization: &proto.Visualization{Path: page.Path, Title: page.Title}})
	}
}

// answered is the call a result in block form answers: the one it names, else the oldest not answered yet.
func (w *itemWriter) answered(id string) string {
	if id == "" && len(w.open) > 0 {
		id = w.open[0]
	}
	if i := slices.Index(w.open, id); i >= 0 {
		w.open = slices.Delete(w.open, i, i+1)
	}
	return id
}

// call writes a tool call, and what it gave once it ended. changes are the file changes it made.
func (w *itemWriter) call(body orcart.JournalBody, changes []fileChange) {
	if codex, ok := codexChanges(body); ok {
		w.edits(codex, body.State, body.Output)
		return
	}
	id := firstOf(string(body.CallID), w.row.ItemID)
	tool, in := chatCall(body.Name, body.Input, body.MCP)
	if len(changes) > 0 && !showsChange(tool, in) {
		tool, in = toolEdit, changes[0].editInput()
	}
	w.add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: tool, ToolUseID: id, ToolInput: in.wire()})
	if body.State == journalwire.CallRunning {
		return
	}
	o := &proto.ToolOutcome{Status: proto.OutcomeOK, ExitCode: body.ExitCode}
	failed := body.State == journalwire.CallFailed || body.ExitCode != nil && *body.ExitCode != 0
	switch {
	case body.EndedAs == journalwire.CallInterrupted:
		o.Status = proto.OutcomeInterrupted
	case failed:
		o.Status = proto.OutcomeFailed
	}
	res := proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: id, IsError: failed, Outcome: o, TS: w.observed()}
	if d := body.DurationMS; d != nil && *d >= 0 {
		ms := int64(*d)
		o.DurationMS, res.TS = &ms, res.TS.Add(time.Duration(ms)*time.Millisecond)
	}
	if len(changes) > 0 {
		changes[0].addTo(o)
	}
	if tool == toolTodo && !failed {
		res.PlanSnapshot = todoPlan(in)
	}
	w.result(res, body)
}

// result writes what a call gave: its output, a search's pages, or nothing for one that only says it went well.
func (w *itemWriter) result(res proto.Item, body orcart.JournalBody) {
	text, size := "", 0
	if body.Output != nil {
		text, size = body.Output.Head, body.Output.ByteLength
	}
	cut := body.Output != nil && body.Output.Truncated
	if len(body.WebResults) > 0 { // one page a line, as a Codex search's result (transcript/codex.go)
		var lines []string
		for _, page := range body.WebResults {
			lines = append(lines, strings.TrimSpace(strings.TrimSpace(page.Title)+"  "+page.URL))
		}
		text, cut = strings.Join(lines, "\n"), false
	}
	text = transcript.StripToolResultTimestampHeaders(text) // Antigravity's own, before a command's output
	if strings.TrimSpace(text) == "{}" {                    // its answer to an edit that worked
		text = ""
	}
	if code := body.ExitCode; code != nil && *code != 0 && !cut { // older apps read the exit code from the text
		text = strings.TrimSpace(text + fmt.Sprintf("\n(exit code %d)", *code))
	}
	res.Text = text
	switch {
	case cut && w.whole:
		res.Text += transcript.ClipNote(max(size, len(text)))
	case w.whole:
	case cut:
		res = transcript.LightOutput(res, max(size, len(text)+1))
	default:
		res.Outcome.Tail = transcript.OutputTail(text)
	}
	w.add(res)
}

// edits writes file changes no other call shows: each file's an edit and its result. output is what a failed one said.
func (w *itemWriter) edits(changes []fileChange, state journalwire.CallState, output *journalwire.JournalText) {
	for n, c := range changes {
		id := firstOf(string(w.row.Body.CallID), w.row.ItemID)
		if len(changes) > 1 {
			id = fmt.Sprintf("%s-%d", id, n)
		}
		w.add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: toolEdit, ToolUseID: id, ToolInput: c.editInput().wire()})
		if state == journalwire.CallRunning {
			w.n++ // the result's number, whenever it comes
			continue
		}
		res := proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: c.change + " " + c.path,
			Outcome: &proto.ToolOutcome{Status: proto.OutcomeOK}}
		if state == journalwire.CallFailed {
			res.IsError, res.Outcome.Status = true, proto.OutcomeFailed
			if output != nil && strings.TrimSpace(output.Head) != "" {
				res.Text = output.Head
			}
		} else {
			c.addTo(res.Outcome)
		}
		w.add(res)
	}
}
