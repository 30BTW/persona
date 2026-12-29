package orcahost

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A chat's content when it is not a Claude transcript on this machine (a Codex chat, another provider's, a Claude chat
// before its transcript exists): Orca's own journal (agentSession.history), as session.items pages
// (docs/integrations/runtimes.md "Content"). What the rows become is journal_items.go's; here is which rows a page has.
//
// Two numbers count in one sequence. A row's place (an item's seq) is the event that placed it, which can change
// during message delivery. A page back from a place, or a stretch between two, goes by it. The journal's end (to_seq)
// is its last event. A catch-up (after_seq) holds every row an event touched since, each once in its current place,
// including a call that ended or a reply that grew. Apps replace items by id. A rewind changes the history.

// orcaHistory starts the history of a chat whose content is Orca's journal; the journal's epoch follows.
const orcaHistory = "orca:"

const (
	journalRows = 200   // the most rows Orca gives in one read (its subagents' come on top)
	journalNear = 20    // rows read first before a catch-up's own: what was written again, or a change's call, is mostly near
	journalOn   = 500   // how far on an edit's change is looked for, in sequence numbers
	backRows    = 2_000 // how far a page of whole exchanges goes back at most, in rows
	backItems   = 2_000 // and in items
	afterItems  = 500   // the most new items of one catch-up
	rangeItems  = 1_000 // the most items of one stretch

	// What every app showing a chat has of it at the least: the exchanges its newest page began with, and of a chat it
	// keeps in the background the newest items. (A browser that follows a chat keeps fewer, and leaves out itself what a
	// catch-up brings from before them, #41364.)
	appTurns = 2
	appItems = 500
)

// orcaItemsParams are the session.items and session.item params the bridge reads.
type orcaItemsParams struct {
	Limit      int    `json:"limit"`
	Turns      int    `json:"turns"`
	BeforeSeq  *int   `json:"before_seq"`
	AfterSeq   *int   `json:"after_seq"`
	FromSeq    int    `json:"from_seq"`
	ThroughSeq int    `json:"through_seq"`
	ItemID     string `json:"item_id"`
}

// newest: the page asked for is the chat's newest.
func (p orcaItemsParams) newest() bool {
	return p.ThroughSeq <= 0 && p.AfterSeq == nil && (p.BeforeSeq == nil || *p.BeforeSeq <= 0)
}

// itemsPage is the session.items answer: the items, the journal's epoch and its last event the page knows of. The
// pointers are there only on the pages they are about, false and zero included: has_more on one that goes back,
// from_seq (the place it goes on from) and more_after on a catch-up, from_seq and more on a stretch. committed_to_seq
// says no more than to_seq does, and is what makes the hub ask for a catch-up here instead of answering from its copy
// of the chat's end by the items' places, where a row written again would be missing.
type itemsPage struct {
	Items          []proto.Item `json:"items"`
	History        string       `json:"history"`
	ToSeq          int          `json:"to_seq"`
	FromSeq        *int         `json:"from_seq,omitempty"`
	CommittedToSeq *int         `json:"committed_to_seq,omitempty"`
	HasMore        *bool        `json:"has_more,omitempty"`
	NextBeforeSeq  int          `json:"next_before_seq,omitempty"`
	MoreAfter      bool         `json:"more_after,omitempty"`
	More           *bool        `json:"more,omitempty"`
}

// items answers session.items from the chat's journal: its newest exchanges, older ones, what happened since a page, or
// a stretch of it (a fold opened).
func (b *Bridge) items(ctx context.Context, orca string, p orcaItemsParams) (any, error) {
	page, err := (&chatJournal{c: b.c, orca: orca}).page(ctx, p)
	if errors.Is(err, journalwire.ResetEpochChanged) { // the chat was rewound between two reads of it
		page, err = (&chatJournal{c: b.c, orca: orca}).page(ctx, p)
	}
	if err != nil {
		return nil, orcaWriteErr(err)
	}
	return page, nil
}

// chatJournal reads one chat's journal for one page.
type chatJournal struct {
	c     *orcart.Client
	orca  string
	epoch string
	live  int64 // the last event read about
	// whole: a catch-up has every row of the exchanges it goes on from, as asked, or because Orca forgot which of them
	// were written again.
	whole bool
}

// read is one read of the journal: "tail" (at is not used), or "before" or "after" a place of it.
func (j *chatJournal) read(ctx context.Context, direction string, at int64, limit int) (*orcart.HistoryPage, error) {
	if direction != "tail" && j.epoch == "" { // a place only counts in its epoch
		if _, err := j.read(ctx, "tail", 0, 1); err != nil {
			return nil, err
		}
	}
	ask := direction
	if direction == "before" && at > j.live {
		ask = "tail" // Orca takes no place past the journal's end
	}
	var cursor *orcart.HistoryCursor
	if ask != "tail" {
		cursor = &orcart.HistoryCursor{Epoch: j.epoch, Sequence: at}
	}
	page, err := j.c.Journal(ctx, j.orca, ask, cursor, limit)
	if err != nil {
		return nil, err
	}
	j.epoch, j.live = page.Epoch, max(j.live, page.Live)
	if ask != direction { // what came since is not before it
		page.Items = slices.DeleteFunc(page.Items, func(row orcart.JournalItem) bool { return row.Sequence >= at })
	}
	return page, nil
}

func (j *chatJournal) page(ctx context.Context, p orcaItemsParams) (*itemsPage, error) {
	switch {
	case p.ThroughSeq > 0:
		return j.stretch(ctx, int64(max(p.FromSeq, 1)), int64(p.ThroughSeq))
	case p.AfterSeq != nil:
		return j.since(ctx, int64(max(*p.AfterSeq, 0)))
	case p.BeforeSeq != nil && *p.BeforeSeq > 0:
		return j.back(ctx, int64(*p.BeforeSeq), p.Turns, p.Limit)
	}
	page, err := j.back(ctx, 0, p.Turns, p.Limit)
	if err == nil {
		page.CommittedToSeq = &page.ToSeq
	}
	return page, err
}

func (j *chatJournal) answer(items []proto.Item, to int64) *itemsPage {
	return &itemsPage{Items: items, History: j.history(), ToSeq: int(to)}
}

// journalHistory is a journal epoch as pages name it.
func journalHistory(epoch string) string { return orcaHistory + epoch + itemsVersion }

// history is the journal's epoch as pages name it.
func (j *chatJournal) history() string { return journalHistory(j.epoch) }

// ---- back from a place ----

// back is a page that ends before a place (0: at the journal's end): the last turns exchanges, else the last limit items.
func (j *chatJournal) back(ctx context.Context, before int64, turns, limit int) (*itemsPage, error) {
	size := journalRows
	if turns <= 0 {
		if limit <= 0 {
			limit = 80
		}
		limit = min(limit, 500)
		size = min(max(limit, 20), journalRows)
	}
	past, err := j.before(ctx, before, size, func(p *past) bool {
		return (turns > 0 && p.prompts >= turns || turns <= 0 && p.items >= limit) && !lacksCallOf(p.rows, nil)
	})
	if err != nil {
		return nil, err
	}
	rows, opts := past.rows, itemOptions{}
	if before > 0 {
		opts.shown = func(row orcart.JournalItem) bool { return row.Sequence < before }
		if rows, err = j.withChanges(ctx, rows, before-1); err != nil {
			return nil, err
		}
	}
	items := chatItems(rows, opts)
	start := pageStart(past.rows, items, turns, limit)
	hasMore := past.older || start > 0
	out := j.answer(items[start:], j.live)
	out.HasMore = &hasMore
	if len(out.Items) == 0 && past.older {
		out.NextBeforeSeq = int(past.first)
	}
	return out, nil
}

// past is what a read back from a place has so far: the rows, how many items and questions they hold, the last item that
// is no notice (nil: none yet), the place they begin at, and whether the chat goes on before it.
type past struct {
	rows           []orcart.JournalItem
	items, prompts int
	last           *proto.Item
	first          int64
	older          bool
}

// before reads back from a place (0: the journal's end) until that is enough or 2,000 rows are there: size rows first, and
// more with every read, up to what Orca gives.
func (j *chatJournal) before(ctx context.Context, place int64, size int, enough func(*past) bool) (*past, error) {
	p, direction := &past{}, "tail"
	if place > 0 {
		direction = "before"
	}
	for {
		page, err := j.read(ctx, direction, place, size)
		if err != nil {
			return nil, err
		}
		more := ownRows(page.Items)
		p.rows, p.first, p.older = append(more, p.rows...), firstPlace(page), page.HasOlder
		items := chatItems(more, itemOptions{})
		for _, it := range items {
			if p.items++; transcript.IsPagePrompt(it) {
				p.prompts++
			}
		}
		if i := transcript.LastSaid(items); i >= 0 && p.last == nil {
			p.last = &items[i]
		}
		if !p.older || p.first == 0 || place > 0 && p.first >= place || len(p.rows) >= backRows || enough(p) {
			return p, nil
		}
		direction, place, size = "before", p.first, min(2*size, journalRows)
	}
}

// firstPlace is where a page back begins and the one before it ends; 0 for an empty journal.
func firstPlace(page *orcart.HistoryPage) int64 {
	if page.Next == 0 && len(page.Items) > 0 {
		return slices.MinFunc(page.Items, func(a, b orcart.JournalItem) int { return cmp.Compare(a.Sequence, b.Sequence) }).Sequence
	}
	return page.Next
}

// pageStart is the first of items a page of the last turns exchanges, or else of the last limit items, has. A page does
// not start inside a row, nor between a change and the call that made it.
func pageStart(rows []orcart.JournalItem, items []proto.Item, turns, limit int) int {
	i := max(len(items)-limit, 0)
	if turns > 0 {
		i = exchangesStart(items, turns)
	}
	if i == 0 || i == len(items) {
		return i
	}
	from, of := int64(items[i].Seq), callsWithChanges(rows)
	for moved := true; moved; {
		moved = false
		for call, last := range of {
			if call < from && last >= from {
				from, moved = call, true
			}
		}
	}
	return slices.IndexFunc(items, func(it proto.Item) bool { return int64(it.Seq) >= from })
}

// exchangesStart is the first of items the last turns exchanges have: the question of the first of them.
func exchangesStart(items []proto.Item, turns int) int {
	i := len(items)
	for n := 0; i > 0 && n < turns && len(items)-i < backItems; {
		if i--; transcript.IsPagePrompt(items[i]) {
			n++
		}
	}
	return i
}

// callsWithChanges is, by the place of each call that made changes, the place of the last of them.
func callsWithChanges(rows []orcart.JournalItem) map[int64]int64 {
	of, _ := callChanges(rows)
	last := make(map[int64]int64, len(of))
	for call, changes := range of {
		last[rows[call].Sequence] = rows[changes[len(changes)-1]].Sequence
	}
	return last
}

// lacksCallOf: one of rows is a change whose call is neither among them nor in others, and so further back.
func lacksCallOf(rows, others []orcart.JournalItem) bool {
	calls := map[journalwire.CallID]bool{"": true} // a change that names no call lacks none
	for _, row := range slices.Concat(rows, others) {
		if row.Body.Kind == journalwire.KindToolCall {
			calls[row.Body.CallID] = true
		}
	}
	return slices.ContainsFunc(rows, func(row orcart.JournalItem) bool { return !calls[changeCall(row)] })
}

// ---- on from a place ----

// since is what happened after an event: the rows written after it, and those from before it that were written again.
func (j *chatJournal) since(ctx context.Context, after int64) (*itemsPage, error) {
	if j.epoch == "" { // else its end was read already (bridge_follow.go)
		if _, err := j.read(ctx, "tail", 0, 1); err != nil {
			return nil, err
		}
	}
	items, to := []proto.Item{}, j.live
	if after < j.live {
		rows, through, err := j.touched(ctx, after)
		if lostPlace(err) { // what was written again before the event cannot be told any more: withPast has it all
			j.whole = true
			rows, through, err = j.forward(ctx, after, j.live, afterItems)
		}
		if err != nil {
			return nil, err
		}
		rows, opts, err := j.withPast(ctx, after, rows, j.whole)
		if err != nil {
			return nil, err
		}
		var end int64
		opts.again = true
		if items, end = firstNew(chatItems(rows, opts), after, afterItems); end > 0 {
			through = end
		}
		to = through
	}
	from := int(after)
	out := j.answer(items, to)
	out.FromSeq, out.CommittedToSeq, out.MoreAfter = &from, &out.ToSeq, to < j.live
	return out, nil
}

// touched are the rows written or written again after an event, and the last event they are complete to.
func (j *chatJournal) touched(ctx context.Context, after int64) (rows []orcart.JournalItem, to int64, err error) {
	at := map[string]int{}
	for to = after; ; {
		page, err := j.read(ctx, "after", to, journalRows)
		if err != nil {
			return nil, 0, err
		}
		for _, row := range page.Items {
			if i, ok := at[row.ItemID]; ok {
				rows[i] = row
				continue
			}
			at[row.ItemID] = len(rows)
			rows = append(rows, row)
		}
		if !page.HasNewer {
			return rows, j.live, nil
		}
		if page.Next <= to {
			return nil, 0, errors.New("orca history: a page after a cursor made no progress")
		}
		to = page.Next
	}
}

// lostPlace: Orca no longer knows what happened since an event; the rows it still has.
func lostPlace(err error) bool {
	var reset orcart.JournalReset
	return errors.As(err, &reset) && reset != journalwire.ResetEpochChanged
}

// withPast adds the rows from before an event that the ones since are paired with (a change's call, a call's change), and
// says which of all of them a catch-up shows: those written since, or, when Orca forgot which were written again, every
// row (a fold an app shows of an exchange gives way to all of its steps).
//
// None from before the place every app has the chat from: an app would take it for the start of what it has, ask for
// older pages from there, and never get what lies between. It gets that row with the older page. And no thought that was
// finished by then: Orca writes a turn's thoughts again at its end, word for word, and one alone would take the place of
// a fold it is in.
func (j *chatJournal) withPast(ctx context.Context, after int64, since []orcart.JournalItem, forgot bool) ([]orcart.JournalItem, itemOptions, error) {
	ids := make(map[string]bool, len(since))
	var again []orcart.JournalItem // from before the event, written again since
	for _, row := range since {
		ids[row.ItemID] = true
		if row.Sequence <= after && len(chatItems([]orcart.JournalItem{row}, itemOptions{})) > 0 {
			again = append(again, row)
		}
	}
	if after == 0 || !forgot && len(again) == 0 && !halfPaired(since) {
		return since, itemOptions{}, nil
	}
	// reaches: all that was written again, thoughts finished by the event aside, is in sight.
	reaches := func(p *past) bool {
		return !slices.ContainsFunc(again, func(row orcart.JournalItem) bool {
			return row.Sequence < p.first && (p.last == nil || !finishedThought(row, p.last))
		})
	}
	most := appItems
	if forgot {
		most = backItems // all of it is told, so what an app has goes on from it
	}
	past, err := j.before(ctx, after+1, journalNear, func(p *past) bool {
		return (!forgot && reaches(p) || p.prompts >= appTurns || p.items >= most) && !lacksCallOf(since, p.rows) &&
			!(forgot && lacksCallOf(p.rows, nil))
	})
	if err != nil {
		return nil, itemOptions{}, err
	}
	opts := itemOptions{}
	if past.older {
		opts.from = past.first
	}
	items := chatItems(past.rows, itemOptions{})
	if start := max(exchangesStart(items, appTurns), len(items)-most); start > 0 && start < len(items) {
		opts.from = int64(items[start].Seq)
	}
	if !forgot {
		for _, row := range again {
			if past.last != nil && finishedThought(row, past.last) {
				ids[row.ItemID] = false
			}
		}
		opts.shown = func(row orcart.JournalItem) bool { return ids[row.ItemID] }
	}
	rows := slices.Clone(since)
	for _, row := range past.rows {
		if _, ok := ids[row.ItemID]; !ok {
			rows = append(rows, row)
		}
	}
	return rows, opts, nil
}

// finishedThought: row is a thought something came after by an event; last is the last thing said or done by then.
func finishedThought(row orcart.JournalItem, last *proto.Item) bool {
	return row.Body.Kind == journalwire.KindMessage && row.Body.Role == journalwire.RoleReasoning && row.Sequence < int64(last.Seq)
}

// halfPaired: rows may have a change without its call, or an edit without its change, the other half being older and
// not written again.
func halfPaired(rows []orcart.JournalItem) bool { return lacksChange(rows) || lacksCallOf(rows, nil) }

// lacksChange: one of rows is a call that may have made a change, and none of rows is that.
func lacksChange(rows []orcart.JournalItem) bool {
	rows = ownRows(rows)
	of, _ := callChanges(rows)
	for i, row := range rows {
		if row.Body.Kind == journalwire.KindToolCall && row.Body.State != journalwire.CallRunning && len(of[i]) == 0 {
			if tool, _ := chatCall(row.Body.Name, row.Body.Input, row.Body.MCP); mayChangeFiles(tool) {
				return true
			}
		}
	}
	return false
}

// withChanges adds to rows, which go on through a place, those after it when an edit among them has its change there: it
// is written once the edit ended, mostly right after it.
func (j *chatJournal) withChanges(ctx context.Context, rows []orcart.JournalItem, through int64) ([]orcart.JournalItem, error) {
	if through >= j.live || !lacksChange(rows) {
		return rows, nil
	}
	more, _, err := j.forward(ctx, through, min(through+journalOn, j.live), journalOn)
	return append(rows, more...), err
}

// firstNew is items up to the most new ones (placed after after) a page has, whole rows; end is the place of the last
// one when some were left out, else 0.
func firstNew(items []proto.Item, after int64, most int) (_ []proto.Item, end int64) {
	fresh := 0
	for i, it := range items {
		if int64(it.Seq) <= after {
			continue
		}
		if fresh++; fresh > most && it.Seq != items[i-1].Seq {
			return items[:i], int64(items[i-1].Seq)
		}
	}
	return items, 0
}

// forward are the rows placed after from, up to through or to where there are most of them; to is the place they are
// complete to. Orca reads a journal only backwards, so each read ends a step ahead: there cannot be more rows in a step
// of so many sequence numbers than one read gives. The first step tries the whole way, which mostly fits.
func (j *chatJournal) forward(ctx context.Context, from, through int64, most int) (rows []orcart.JournalItem, to int64, err error) {
	to = from
	for step := through - from; to < through && len(rows) < most; {
		end := min(to+step, through)
		page, err := j.read(ctx, "before", end+1, journalRows)
		if err != nil {
			return nil, 0, err
		}
		if page.HasOlder && step > 1 && firstPlace(page) > to+1 {
			step = min(step/2, journalRows)
			continue
		}
		found := len(rows)
		for _, row := range ownRows(page.Items) {
			if row.Sequence > to {
				rows = append(rows, row)
			}
		}
		if to = end; len(rows)-found < journalRows/2 {
			step *= 2 // few rows here: most events wrote some row again
		}
	}
	return rows, to, nil
}

// stretch is the rows from one place through another: a fold a reader opened, or the rows around a place in the chat.
func (j *chatJournal) stretch(ctx context.Context, from, through int64) (*itemsPage, error) {
	if _, err := j.read(ctx, "tail", 0, 1); err != nil {
		return nil, err
	}
	through = min(through, j.live)
	rows, to, err := j.forward(ctx, from-1, through, rangeItems)
	if err != nil {
		return nil, err
	}
	if rows, err = j.withChanges(ctx, rows, to); err != nil {
		return nil, err
	}
	if lacksCallOf(rows, nil) {
		earlier, err := j.before(ctx, from, journalNear, func(p *past) bool { return !lacksCallOf(rows, p.rows) })
		if err != nil {
			return nil, err
		}
		rows = append(rows, earlier.rows...)
	}
	// A change written after the stretch is on its call here; the call of one in it is the stretch's before.
	items := chatItems(rows, itemOptions{from: from, shown: func(row orcart.JournalItem) bool { return row.Sequence <= to }})
	items, end := firstNew(items, from-1, rangeItems)
	if end > 0 {
		to = end
	}
	before, more := int(from-1), to < through
	out := j.answer(items, to)
	out.FromSeq, out.More = &before, &more
	return out, nil
}

// ---- one item ----

// item answers session.item: one item whole, whose text a page cut.
func (b *Bridge) item(ctx context.Context, orca, id string) (any, error) {
	return b.wholeItem(ctx, orca, id, nil)
}

// wholeItem resolves both text and lazy pictures against the same row and block numbering as a page.
func (b *Bridge) wholeItem(ctx context.Context, orca, id string, images map[string]orcart.JournalBlock) (proto.Item, error) {
	gone := &rpc.Error{Code: "not_found", Message: "no item " + id}
	place, _, _ := strings.Cut(id, "#")
	if key, ok := strings.CutPrefix(place, sentItemPrefix); ok {
		raw, err := base64.RawURLEncoding.DecodeString(key)
		if err != nil || len(raw) == 0 {
			return proto.Item{}, gone
		}
		row, err := b.sentRow(ctx, orca, "orca:"+string(raw))
		if err != nil {
			return proto.Item{}, orcaWriteErr(err)
		}
		if row == nil {
			return proto.Item{}, gone
		}
		return wholeBlock([]orcart.JournalItem{*row}, row.Sequence, id, images)
	}
	seq, err := strconv.ParseInt(place, 10, 64)
	if err != nil || seq <= 0 {
		return proto.Item{}, gone
	}
	j := &chatJournal{c: b.c, orca: orca}
	if _, err := j.read(ctx, "tail", 0, 1); err != nil {
		return proto.Item{}, orcaWriteErr(err)
	}
	rows, _, err := j.forward(ctx, seq-1, min(seq, j.live), rangeItems)
	if err == nil {
		rows, err = j.withChanges(ctx, rows, seq)
	}
	if err != nil {
		return proto.Item{}, orcaWriteErr(err)
	}
	at := slices.IndexFunc(rows, func(row orcart.JournalItem) bool { return row.Sequence == seq })
	if at < 0 {
		return proto.Item{}, gone
	}
	call := rows[at].Body.CallID
	for i, row := range rows {
		if !row.Shortened || row.Sequence != seq && (call == "" || changeCall(row) != call) {
			continue
		}
		// What the page has of the row stands for it only when Orca has no more: one without agentSession.item, or a row
		// that is gone since. The app is told of anything else, as it has no other way to know that a text is cut.
		whole, err := b.c.JournalRow(ctx, orca, row.ItemID)
		switch {
		case orcart.IsCode(err, "method_not_found") || orcart.IsCode(err, "method_not_supported"):
		case err != nil:
			return proto.Item{}, orcaWriteErr(err)
		case whole != nil:
			rows[i] = *whole
		}
	}
	return wholeBlock(rows, seq, id, images)
}

// sentRow reads a submitted message by identity even if it moved since the app read the page. Older runtimes
// without agentSession.item can still serve it from history. Keep only one page at a time.
func (b *Bridge) sentRow(ctx context.Context, orca, id string) (*orcart.JournalItem, error) {
	row, err := b.c.JournalRow(ctx, orca, id)
	if !orcart.IsCode(err, "method_not_found") && !orcart.IsCode(err, "method_not_supported") {
		return row, err
	}
	j := &chatJournal{c: b.c, orca: orca}
	for direction, at := "tail", int64(0); ; {
		page, err := j.read(ctx, direction, at, journalRows)
		if err != nil {
			return nil, err
		}
		for i := range page.Items {
			if page.Items[i].ItemID == id {
				return &page.Items[i], nil
			}
		}
		next := firstPlace(page)
		if !page.HasOlder || next <= 0 || at > 0 && next >= at {
			return nil, nil
		}
		direction, at = "before", next
	}
}

func wholeBlock(rows []orcart.JournalItem, seq int64, id string, images map[string]orcart.JournalBlock) (proto.Item, error) {
	items := chatItems(rows, itemOptions{whole: true, images: images, shown: func(row orcart.JournalItem) bool { return row.Sequence == seq }})
	for _, it := range items {
		if it.ID == id || it.PreviousID != "" && string(it.PreviousID) == id {
			return it, nil
		}
	}
	return proto.Item{}, &rpc.Error{Code: "not_found", Message: "no item " + id}
}

// maxJournalImageBytes bounds decoded inline data: URLs served by session.image, matching orca.Pictures.
const maxJournalImageBytes = 32 << 20

// image answers session.image for a user image-ref block in Orca's journal: reads a local path or file:// URL through
// b.local.Pictures, or decodes an inline data:image/...;base64 URL. Remote URLs and missing files return not_found.
func (b *Bridge) image(ctx context.Context, orca, id string) (*proto.Image, error) {
	gone := &rpc.Error{Code: "not_found", Message: "no image " + id}
	images := map[string]orcart.JournalBlock{}
	whole, err := b.wholeItem(ctx, orca, id, images)
	if err != nil {
		return nil, err
	}
	block, ok := images[whole.ID]
	if !ok {
		return nil, gone
	}
	if img, ok := decodeDataImage(block.URL); ok {
		return img, nil
	}
	if p := blockLocalPath(block); p != "" && b.local != nil {
		if imgs := b.local.Pictures([]string{p}); len(imgs) > 0 {
			return &imgs[0], nil
		}
	}
	return nil, gone
}

func decodeDataImage(raw string) (*proto.Image, bool) {
	raw = strings.TrimSpace(raw)
	if len(raw) < len("data:image/") || !strings.EqualFold(raw[:len("data:")], "data:") {
		return nil, false
	}
	header, payload, ok := strings.Cut(raw[len("data:"):], ",")
	if !ok {
		return nil, false
	}
	mime, enc, hasEnc := strings.Cut(header, ";")
	mime = strings.ToLower(strings.TrimSpace(mime))
	if !hasEnc || !strings.EqualFold(strings.TrimSpace(enc), "base64") || !strings.HasPrefix(mime, "image/") {
		return nil, false
	}
	payload = strings.TrimSpace(payload)
	if payload == "" || len(payload) > base64.StdEncoding.EncodedLen(maxJournalImageBytes) {
		return nil, false
	}
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil || len(decoded) == 0 || len(decoded) > maxJournalImageBytes {
		return nil, false
	}
	return &proto.Image{Mime: mime, Data: base64.StdEncoding.EncodeToString(decoded)}, true
}
