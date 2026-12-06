package progress

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// CardPrefix starts the key of a run's card (the run's id follows): Apply serves its form, and the model's view_update
// refuses it.
const CardPrefix = "view_progress_"

// What the card shows: at most rowsMost rows a section on its first page, the rest on a page of their own (at most
// pageRowsMost); at most confirmMost new tasks and unsure lines on the confirm page, each unsure line offering at most
// choicesMost open tasks; how far back unsure lines are offered; and how much of a text a row shows.
const (
	rowsMost     = 5
	pageRowsMost = 20
	confirmMost  = 6
	choicesMost  = 5
	unsureSince  = 7 * 24 * time.Hour
	rowText      = 120
	optionText   = 60
	fallbackMost = 2000
)

// The form's actions and values (the confirm page).
const (
	applyAction  = "apply"
	confirmPage  = "confirm"
	valueKeep    = "keep"
	valueNotTask = "not_task"
	valueSkip    = "skip"
	valueNew     = "new"
	valueTask    = "task:"
	fieldTask    = "task:"
	fieldLine    = "line:"
)

// tr is key of the namespace assistant-owner_words in l.
func tr(l i18n.Lang, key string, args ...i18n.Args) string {
	return i18n.T(l, "assistant-owner_words."+key, args...)
}

// cardID is a run's card.
func cardID(run string) string { return CardPrefix + run }

// title is a run's conversation's name.
func title(l i18n.Lang) string { return tr(l, "progress_conversation_title") }

// hasCard says r's card is in the main chat.
func (p *Progress) hasCard(r *run) bool {
	n := p.loadState(p.host.RunCtx()).Card
	return n != nil && n.ID == cardID(r.id)
}

// showCard puts r's card into the main chat, the newest thing there and pinned to its top (the host's ShowCard), and
// redraws the one before as replaced.
func (p *Progress) showCard(ctx context.Context, r *run) {
	machine, conversation := p.host.MainConversation(ctx)
	if conversation == "" {
		p.host.Logf("assistant: owner words progress: run %s: no main chat for its card", r.id)
		return
	}
	p.drawing.Lock()
	defer p.drawing.Unlock()
	prev := p.loadState(ctx).Card
	n := &cardNote{Machine: machine, Conversation: conversation, ID: cardID(r.id)}
	v, offered, status := p.view(ctx, r, n)
	if err := checkCard(v); err != nil {
		p.host.Logf("assistant: owner words progress: run %s: its card does not hold: %v", r.id, err)
		return
	}
	// The new card first: it takes the pin from the one before in the same write (#23000), so the old card's last
	// drawing, below, reaches the apps without it.
	if err := p.host.ShowCard(ctx, machine, conversation, n.ID, v); err != nil {
		p.host.Logf("assistant: owner words progress: run %s: show its card: %v", r.id, err)
		return
	}
	n.Draws, n.Offered, n.Status = 1, offered, status
	p.logCard(n, v)
	p.updateState(ctx, func(s *state) { s.Card = n })
	if prev != nil && prev.ID != n.ID {
		if err := p.host.DrawCard(ctx, prev.Conversation, prev.ID, replaced(r.lang)); err != nil {
			p.host.Logf("assistant: owner words progress: retire the card %s: %v", prev.ID, err)
		}
	}
}

// drawCard redraws r's card from what is stored now.
func (p *Progress) drawCard(ctx context.Context, r *run) {
	p.drawing.Lock()
	defer p.drawing.Unlock()
	note := p.loadState(ctx)
	if note.Card == nil || note.Card.ID != cardID(r.id) {
		return
	}
	p.redraw(ctx, r, note.Card)
}

// redraw draws card n of r (nil r: its run is over) and keeps its new version; p.drawing is held.
func (p *Progress) redraw(ctx context.Context, r *run, n *cardNote) {
	v, offered, status := p.view(ctx, r, n)
	if err := checkCard(v); err != nil {
		p.host.Logf("assistant: owner words progress: the card %s does not hold: %v", n.ID, err)
		return
	}
	if err := p.host.DrawCard(ctx, n.Conversation, n.ID, v); err != nil {
		p.host.Logf("assistant: owner words progress: draw the card %s: %v", n.ID, err)
		return
	}
	n.Draws, n.Offered, n.Status = n.Draws+1, offered, status
	p.logCard(n, v)
	p.updateState(ctx, func(s *state) {
		if s.Card != nil && s.Card.ID == n.ID {
			s.Card.Draws, s.Card.Offered, s.Card.Status, s.Card.Title = n.Draws, offered, status, n.Title
		}
	})
}

// logCard logs that card n was drawn: its id, how many times and its size, never its words.
func (p *Progress) logCard(n *cardNote, v wire.View) {
	raw, _ := json.Marshal(v)
	p.host.Logf("assistant: owner words progress: card %s drawn (%d), %d bytes", n.ID, n.Draws, len(raw))
}

// replaced is the card a newer run's card replaces.
func replaced(l i18n.Lang) wire.View {
	text := tr(l, "progress_replaced")
	return withFallback(wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: "text", Text: text, Style: "caption"}}}}}, text)
}

// checkCard refuses a card the apps would not draw (the schema's checks for an assistant card).
func checkCard(v wire.View) error {
	raw, err := json.Marshal(v)
	if err == nil {
		_, err = wire.ParseAssistantView(raw)
	}
	return err
}

// withFallback is v with its plain-text fallback, cut to the schema's limit.
func withFallback(v wire.View, text string) wire.View {
	v.Fallback = textfmt.Cut(text, fallbackMost)
	return v
}

// cardFacts is what a card is drawn from: the open tasks with their progress, the owner's recent lines with their
// responses, the tasks and lines waiting to be confirmed, and the run's decisions.
type cardFacts struct {
	tasks     []db.ProgressTask
	lines     []db.ProgressLine
	confirm   confirmations
	decisions map[string][]decisionRow
}

// decisionRow is a decision the run put to the owner, with where its question card is.
type decisionRow struct {
	question, options     string
	machine, conversation string
}

// confirmations are the tasks the triage opened that the owner has not seen, and the lines it left unsure.
type confirmations struct {
	tasks []db.ProgressTask
	lines []db.OwnerUtteranceRow
}

// confirmations reads what waits for the owner to confirm.
func (p *Progress) confirmations(ctx context.Context, st Store) (confirmations, error) {
	var c confirmations
	tasks, err := withTimeout(ctx, func(ctx context.Context) ([]db.ProgressTask, error) { return st.ProgressTasks(ctx, tasksRead) })
	if err != nil {
		return c, err
	}
	for _, t := range tasks {
		if t.Opened && !t.Seen && len(c.tasks) < confirmMost {
			c.tasks = append(c.tasks, t)
		}
	}
	c.lines, err = withTimeout(ctx, func(ctx context.Context) ([]db.OwnerUtteranceRow, error) {
		return st.UnsureOwnerUtterances(ctx, time.Now().Add(-unsureSince), confirmMost)
	})
	return c, err
}

// facts reads what card n is drawn from: the database, and the decisions its run put to the owner (kept on the card's
// note, so they stay after the run).
func (p *Progress) facts(ctx context.Context, n *cardNote) cardFacts {
	f := cardFacts{decisions: map[string][]decisionRow{}}
	st := p.store()
	if st == nil {
		return f
	}
	var err error
	if f.tasks, err = withTimeout(ctx, func(ctx context.Context) ([]db.ProgressTask, error) { return st.ProgressTasks(ctx, tasksRead) }); err != nil {
		p.host.Logf("assistant: owner words progress: card: tasks: %v", err)
	}
	var ids []string
	for _, t := range f.tasks {
		if !t.LastAt.IsZero() && time.Since(t.LastAt) <= linesSince {
			ids = append(ids, t.ID)
		}
	}
	if f.lines, err = withTimeout(ctx, func(ctx context.Context) ([]db.ProgressLine, error) {
		return st.ProgressLines(ctx, ids, time.Now().Add(-linesSince), linesPerTask)
	}); err != nil {
		p.host.Logf("assistant: owner words progress: card: lines: %v", err)
	}
	if f.confirm, err = p.confirmations(ctx, st); err != nil {
		p.host.Logf("assistant: owner words progress: card: confirmations: %v", err)
	}
	for _, d := range n.Decisions {
		f.decisions[d.Task] = append(f.decisions[d.Task], decisionRow{question: d.Question, options: strings.Join(d.Options, " / "),
			machine: d.Machine, conversation: d.Conversation})
	}
	return f
}

// view is card n of r (nil: a run that is over, whose status line n keeps) as stored now, with the rows the owner settled
// on it; and what its form offers and its status line.
func (p *Progress) view(ctx context.Context, r *run, n *cardNote) (wire.View, map[string]offer, string) {
	l := p.host.Lang(ctx)
	f := p.facts(ctx, n)
	b := builder{l: l, loc: p.host.Location(ctx), settled: n.Settled, offered: map[string]offer{}, pages: map[string]wire.View{}}
	status := n.Status
	if r != nil {
		status = b.statusOf(r)
	}
	if status != "" {
		b.sections = append(b.sections, wire.Section{Key: "status", Items: []wire.Component{{Type: "text", Text: status, Style: "caption"}}})
		b.fallback = append(b.fallback, status)
	}
	b.decide(f)
	b.unanswered(f)
	b.state(f, db.ProgressDoneForReview, lookDone)
	b.working(f)
	b.confirm(f)
	head := cmpOr(n.Title, tr(l, "progress_title_asked"))
	if r != nil && !r.asked {
		head = tr(l, "progress_title_away")
	}
	if r != nil {
		n.Title = head
	}
	v := wire.View{Title: head, Sections: b.sections, Counts: b.counts}
	if len(b.pages) > 0 {
		v.Pages = b.pages
	}
	return withFallback(v, strings.Join(append([]string{head}, b.fallback...), "\n")), b.offered, status
}

// builder draws a card section by section: its first page's sections, its pages, its fallback lines and what its form
// offers.
type builder struct {
	l        i18n.Lang
	loc      *time.Location
	actions  int
	settled  map[string]settled
	sections []wire.Section
	pages    map[string]wire.View
	fallback []string
	offered  map[string]offer
	counts   []wire.ViewCount
}

// statusOf is the line that says where r stands.
func (b *builder) statusOf(r *run) string {
	tasks, waiting := r.counts()
	r.mu.Lock()
	ended, failed := r.ended, r.failed
	r.mu.Unlock()
	if !ended {
		if tasks > 0 {
			return tr(b.l, "progress_reading", i18n.Args{"count": tasks})
		}
		return tr(b.l, "progress_getting")
	}
	text := tr(b.l, "progress_updated", i18n.Args{"time": time.Now().In(b.loc).Format("15:04")})
	switch {
	case failed:
		text = tr(b.l, "progress_failed")
	case tasks == 0:
		text = tr(b.l, "progress_nothing_new")
	}
	if waiting > 0 {
		text += " · " + tr(b.l, "progress_not_read", i18n.Args{"count": waiting})
	}
	return text
}

// row is one row of a section, opening open ("" for nothing).
func (b *builder) row(title, subtitle, open string) wire.Component {
	c := wire.Component{Type: "row", Title: textfmt.Cut(oneLine(title), rowText), Subtitle: textfmt.Cut(oneLine(subtitle), rowText*2)}
	if open != "" {
		c.Action = &wire.Action{ID: b.action(), Open: open}
	}
	return c
}

// action is a new action id: ids are unique across every page of a card.
func (b *builder) action() string {
	b.actions++
	return fmt.Sprintf("a%d", b.actions)
}

// again is rows for another page: the same rows with actions of their own.
func (b *builder) again(rows []wire.Component) []wire.Component {
	out := slices.Clone(rows)
	for i := range out {
		if a := out[i].Action; a != nil {
			c := *a
			c.ID = b.action()
			out[i].Action = &c
		}
	}
	return out
}

// look is how a section of the card is drawn and counted (#23000): its title, its icon in its named color (the same color
// as its count), its page of more rows, and its count's short label ("" for a section the card does not count).
type look struct {
	title, icon, color, page, count string
}

// The card's sections, in the order drawn: blue is the owner's call (Needs you is blue on every client), orange what got
// no answer, green what is done, gray what is under way, purple what waits to be sorted. In progress is not counted:
// it asks nothing of the owner, and the main chat's chips count it by another rule (#23240).
var (
	lookDecide     = look{title: "progress_section_decide", icon: "bell", color: "blue", page: "more_decide", count: "progress_count_decide"}
	lookUnanswered = look{title: "progress_section_unanswered", icon: "chat", color: "orange", page: "more_unanswered", count: "progress_count_unanswered"}
	lookDone       = look{title: "progress_section_done", icon: "check", color: "green", page: "more_done", count: "progress_count_done"}
	lookWorking    = look{title: "progress_section_working", icon: "clock", color: "gray", page: "more_working"}
	lookConfirm    = look{title: "progress_section_confirm", icon: "tag", color: "purple", count: "progress_count_confirm"}
)

// section is a section of the card in its look, its icon and title before items.
func (b *builder) section(key string, lk look, items []wire.Component) wire.Section {
	return wire.Section{Key: key, Title: tr(b.l, lk.title), Icon: lk.icon, IconColor: lk.color, Items: items}
}

// count counts n of a section in its look, in the order the sections are drawn; a section it does not count, or with
// nothing to count, adds none.
func (b *builder) count(lk look, n int) {
	if lk.count != "" && n > 0 {
		b.counts = append(b.counts, wire.ViewCount{Label: tr(b.l, lk.count), Count: n, Color: lk.color})
	}
}

// add adds a section of rows: the first rowsMost on the first page, all on a page of their own when there are more.
func (b *builder) add(key string, lk look, rows []wire.Component) {
	if len(rows) == 0 {
		return
	}
	head, page := tr(b.l, lk.title), lk.page
	b.fallback = append(b.fallback, head+": "+fmt.Sprint(len(rows)))
	b.count(lk, len(rows))
	s := b.section(key, lk, slices.Clone(rows[:min(len(rows), rowsMost)]))
	if len(rows) > rowsMost {
		b.pages[page] = wire.View{Title: head, Sections: []wire.Section{{Items: b.again(rows[:min(len(rows), pageRowsMost)])}}}
		s.Items = append(s.Items, wire.Component{Type: "row", Title: tr(b.l, "progress_more", i18n.Args{"count": len(rows) - rowsMost}),
			Action: &wire.Action{ID: b.action(), Push: &wire.Push{Page: page, Title: head}}})
	}
	b.sections = append(b.sections, s)
}

// taskTitle is task id's title among f's tasks (its id when gone).
func (f cardFacts) taskTitle(id string) string {
	for _, t := range f.tasks {
		if t.ID == id {
			return t.Title
		}
	}
	return id
}

// decide is "Waiting for your decision": the run's decisions (the question itself, its options under it), the owner's
// lines an Agent waits on them for, and the tasks waiting for them with no line or decision that says so.
func (b *builder) decide(f cardFacts) {
	var rows []wire.Component
	told := map[string]bool{}
	for _, t := range f.tasks {
		for _, d := range f.decisions[t.ID] {
			rows = append(rows, b.row(d.question, tr(b.l, "progress_options", i18n.Args{"options": d.options}),
				sessionLink(d.machine, d.conversation)))
			told[t.ID] = true
		}
	}
	for _, line := range f.lines {
		if line.Response.Kind == db.ResponseWaitingOnYou {
			rows = append(rows, b.row(f.taskTitle(line.TaskID), line.Response.Summary, sessionLink(line.MachineID, line.SessionID)))
			told[line.TaskID] = true
		}
	}
	for _, t := range f.tasks {
		if t.ProgressState == db.ProgressWaitingOnYou && !told[t.ID] {
			rows = append(rows, b.row(t.Title, cmpOr(t.ProgressOn, t.ProgressSummary), taskLink(t.ID)))
		}
	}
	b.add("decide", lookDecide, rows)
}

// unanswered is "Your messages with no answer": lines whose response says nothing came of them.
func (b *builder) unanswered(f cardFacts) {
	var rows []wire.Component
	for _, line := range f.lines {
		if line.Response.Kind == db.ResponseNoAnswer {
			rows = append(rows, b.row("“"+line.Text+"”", f.taskTitle(line.TaskID)+" · "+line.Response.Summary,
				sessionLink(line.MachineID, line.SessionID)))
		}
	}
	b.add("unanswered", lookUnanswered, rows)
}

// state is a section of the tasks in one state, a row each.
func (b *builder) state(f cardFacts, state string, lk look) {
	var rows []wire.Component
	for _, t := range f.tasks {
		if t.ProgressState == state {
			rows = append(rows, b.row(t.Title, t.ProgressSummary, taskLink(t.ID)))
		}
	}
	b.add(state, lk, rows)
}

// working is "In progress": the tasks under way or stuck, one line each; a stuck one says what it is stuck on under a
// Stuck badge in the caution tone.
func (b *builder) working(f cardFacts) {
	var rows []wire.Component
	for _, t := range f.tasks {
		switch t.ProgressState {
		case db.ProgressStuck:
			r := b.row(t.Title, t.ProgressOn, taskLink(t.ID))
			r.Badge = &wire.Badge{Text: tr(b.l, "progress_stuck"), Tone: "caution"}
			rows = append(rows, r)
		case db.ProgressWorking:
			rows = append(rows, b.row(t.Title, t.ProgressSummary, taskLink(t.ID)))
		}
	}
	b.add("working", lookWorking, rows)
}

// confirm is "New tasks and unsure sorting": a row each on the first page (a new task's is its title under a New task
// badge), and the confirm page with a field each and Apply. A row the owner settled stays, saying how, with no field;
// the count is of the rows still to sort.
func (b *builder) confirm(f cardFacts) {
	var rows, fields []wire.Component
	for _, t := range f.confirm.tasks {
		name := fieldTask + t.ID
		if _, ok := b.settled[name]; ok {
			continue
		}
		title, open := tr(b.l, "progress_new_task", i18n.Args{"title": t.Title}), taskLink(t.ID)
		r := b.row(t.Title, "", open)
		r.Badge = &wire.Badge{Text: tr(b.l, "progress_new_task_badge"), Color: lookConfirm.color}
		rows = append(rows, r)
		fields = append(fields, wire.Component{Type: "field", Kind: "choice", Name: name, Label: textfmt.Cut(oneLine(t.Title), rowText),
			Value: valueKeep, Choices: []wire.Choice{{Value: valueKeep, Title: tr(b.l, "progress_keep")}, {Value: valueNotTask, Title: tr(b.l, "progress_not_task")}}})
		b.offered[name] = offer{Title: title, Open: open, Values: []string{valueKeep, valueNotTask}}
	}
	open := f.openTasks()
	for _, line := range f.confirm.lines {
		name := fieldLine + fmt.Sprint(line.ID)
		if _, ok := b.settled[name]; ok {
			continue
		}
		words, link := "“"+line.Text+"”", sessionLink(line.MachineID, line.SessionID)
		rows = append(rows, b.row(words, tr(b.l, "progress_unsure_line"), link))
		choices := []wire.Choice{{Value: valueSkip, Title: tr(b.l, "progress_leave")}, {Value: valueNotTask, Title: tr(b.l, "progress_not_task")},
			{Value: valueNew, Title: tr(b.l, "progress_a_new_task")}}
		allowed := []string{valueSkip, valueNotTask, valueNew}
		for _, t := range open {
			choices = append(choices, wire.Choice{Value: valueTask + t.ID, Title: textfmt.Cut(oneLine(t.Title), optionText)})
			allowed = append(allowed, valueTask+t.ID)
		}
		fields = append(fields, wire.Component{Type: "field", Kind: "choice", Name: name, Label: textfmt.Cut(oneLine(words), rowText),
			Value: valueSkip, Choices: choices})
		b.offered[name] = offer{Title: words, Open: link, Values: allowed}
	}
	for _, name := range slices.Sorted(maps.Keys(b.settled)) {
		x := b.settled[name]
		rows = append(rows, b.row(x.Title, x.Done, x.Open))
	}
	if len(rows) == 0 {
		return
	}
	head := tr(b.l, lookConfirm.title)
	s := b.section("confirm", lookConfirm, rows[:min(len(rows), rowsMost*2)])
	b.fallback = append(b.fallback, head+": "+fmt.Sprint(len(rows)))
	b.count(lookConfirm, len(fields))
	if len(fields) > 0 {
		s.Items = append(s.Items, wire.Component{Type: "button", Title: tr(b.l, "progress_review"),
			Action: &wire.Action{ID: b.action(), Push: &wire.Push{Page: confirmPage, Title: tr(b.l, "progress_confirm_title")}}})
		page := []wire.Component{{Type: "text", Text: tr(b.l, "progress_confirm_help"), Style: "caption"}}
		page = append(page, fields...)
		page = append(page, wire.Component{Type: "button", Title: tr(b.l, "progress_apply"),
			Action: &wire.Action{ID: applyAction, Reply: tr(b.l, "progress_applied"), Submit: true}})
		b.pages[confirmPage] = wire.View{Title: tr(b.l, "progress_confirm_title"), Sections: []wire.Section{{Items: page}}}
	}
	b.sections = append(b.sections, s)
}

// openTasks are the open tasks an unsure line may go to: the most recently updated, at most choicesMost.
func (f cardFacts) openTasks() []db.ProgressTask {
	return f.tasks[:min(len(f.tasks), choicesMost)]
}

// sessionLink opens a session in the app; taskLink a task.
func sessionLink(machine, session string) string {
	if machine == "" || session == "" {
		return ""
	}
	return "persona://session/" + url.PathEscape(machine) + "/" + url.PathEscape(session)
}

func taskLink(id string) string { return "persona://task/" + url.PathEscape(id) }

// oneLine is text on one line.
func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
