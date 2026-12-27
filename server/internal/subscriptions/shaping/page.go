package shaping

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// Request is one call of a recipe's tool, ready to make: its arguments filled in and held to the tool's input schema.
type Request struct {
	recipe  Recipe
	args    map[string]any
	since   time.Time
	loc     *time.Location
	current *Continuation
}

// Prepare is the call for one page of a recipe that pulls what came after since. current is the durable position the
// preceding page left, nil for a new window; loc is the user's time zone.
func Prepare(r Recipe, since time.Time, loc *time.Location, current *Continuation, inputSchema json.RawMessage) (Request, *Problem) {
	if problem := checkPagination(r); problem != nil {
		return Request{}, problem
	}
	if problem := CheckContinuation(r, current); problem != nil {
		return Request{}, problem
	}
	args, err := FillArgs(r, since, loc, current)
	if err != nil {
		return Request{}, &Problem{CodeBadArgs, err.Error()}
	}
	if len(inputSchema) > 0 {
		if err := CheckArgs(inputSchema, args); err != nil {
			return Request{}, &Problem{CodeBadArgs, "The arguments do not fit the tool: " + FirstLine(err.Error())}
		}
	}
	return Request{recipe: r, args: args, since: since, loc: loc, current: current}, nil
}

// Args are the call's arguments as the tool gets them.
func (q Request) Args() json.RawMessage {
	raw, _ := json.Marshal(q.args)
	return raw
}

// PageLimit is the page size the arguments ask for (0: not said).
func (q Request) PageLimit() int { return pageLimit(q.args) }

// page is what one answer gave: its items mapped (items mode), the connector's rows (things mode) or the one snapshot.
// Page exports it to the package that runs the recipes.
type page struct {
	ItemsPath    string // where the items were read
	Shape        *Shape
	First        any // the first item, for the field pickers
	Items        []Mapped
	Snapshot     *Item
	SnapHash     string
	Weak         bool // an item had no id: dedup by content hash
	TimeBad      bool
	NoTitle      bool // items came, none had a title
	Problem      *Problem
	Continuation *Continuation // the next page to request, nil at the terminal page
}

type Page = page

// Read is the tool's answer out as the recipe reads it. until is the end of the original window, label the
// subscription's own, a snapshot's title. A non-nil Continuation is to be kept only with this page's items; nil means
// this was the terminal page.
func (q Request) Read(out string, until time.Time, label string) Page {
	r, args, current, since, loc := q.recipe, q.args, q.current, q.since, q.loc
	var p Page
	res := ReadResult(out)
	p.ItemsPath = r.ItemsPath
	if p.ItemsPath == "" && r.Mode != wire.ConnectorSubscriptionModeSnapshot && res.IsObj {
		p.ItemsPath = findItems(res.JSON)
	}
	p.Shape = shapeOf(res, p.ItemsPath)
	if r.Mode == wire.ConnectorSubscriptionModeSnapshot {
		content := res.Text
		if res.IsObj {
			b, _ := json.Marshal(res.JSON) // keys sorted: the same state written in another order is unchanged
			content = string(b)
		}
		p.SnapHash = HashOf(content)
		it := Item{Kind: r.Kind, Snapshot: true, UID: "snap:" + p.SnapHash[:24], Title: label, Body: Clip(content, BodyMax)}
		if res.IsObj && r.Fields != nil && r.Fields.Title != "" {
			if t := OneLine(text(at(res.JSON, r.Fields.Title))); t != "" {
				it.Title = Clip(t, TitleMax)
			}
		}
		p.Snapshot = &it
		return p
	}
	if !res.IsObj {
		p.Problem = &Problem{CodeTextNeedsSnap, "The tool answers text, which can only be kept as a snapshot."}
		return p
	}
	if p.ItemsPath == "" {
		p.Problem = &Problem{CodeNoList, "The result has no single list of items: choose items_path."}
		return p
	}
	list, ok := at(res.JSON, p.ItemsPath)
	arr, isArr := list.([]any)
	if !ok || !isArr {
		p.Problem = &Problem{CodeNoList, fmt.Sprintf("%s is not a list in the result.", p.ItemsPath)}
		return p
	}
	if r.Mode == wire.ConnectorSubscriptionModeThings {
		for i, v := range arr {
			if i == 0 {
				p.First = v
			}
			m, ok := thingItem(v, r.Kind)
			if !ok {
				p.Problem = &Problem{CodeBadThing, fmt.Sprintf("Item %d of the answer is not an Inbox row: it needs a thread and a last.", i+1)}
				return p
			}
			p.Items = append(p.Items, m)
		}
		return p // the connector's current rows: one answer, no pages
	}
	titled := false
	for i, v := range arr {
		if i == 0 {
			p.First = v
		}
		m := MapItem(v, r.Fields, r.Kind, loc)
		p.Items = append(p.Items, m)
		if !m.IDFound {
			p.Weak = true
		}
		if m.TimeBad || m.DueBad {
			p.TimeBad = true
		}
		titled = titled || m.HasTitle
	}
	p.NoTitle = len(arr) > 0 && !titled
	p.Continuation, p.Problem = nextContinuation(r, res, args, current, since, until, len(arr))
	return p
}

// CheckRecipe holds a recipe to its own rules before anything is called: its shape (#2037's schema), its paths and
// its template variables.
func CheckRecipe(r Recipe) *Problem {
	raw, err := json.Marshal(r)
	if err == nil {
		err = wire.ValidateJSON("ConnectorSubscriptionRecipe", raw)
	}
	if err != nil {
		return &Problem{CodeBadRecipe, "The recipe is not valid: " + FirstLine(err.Error())}
	}
	if p := checkPagination(r); p != nil {
		return p
	}
	if r.Mode == wire.ConnectorSubscriptionModeThings { // the rows come ready-made (#6296)
		switch {
		case r.GroupBy != wire.ConnectorSubscriptionGroupThread:
			return &Problem{CodeBadRecipe, "A things recipe's rows are the connector's threads: group_by is thread."}
		case r.Fields != nil && *r.Fields != (wire.ConnectorSubscriptionFields{}):
			return &Problem{CodeBadRecipe, "A things recipe maps no fields: its rows come ready-made."}
		case cursorPagination(r) || pagePagination(r):
			return &Problem{CodeBadRecipe, "A things recipe reads one answer: it has no pagination."}
		}
	}
	for _, p := range recipePaths(r) {
		if _, err := parsePath(p); err != nil {
			return &Problem{CodeBadRecipe, err.Error()}
		}
	}
	if _, err := FillArgs(r, time.Now(), time.UTC, nil); err != nil {
		return &Problem{CodeBadArgs, err.Error()}
	}
	return nil
}

func recipePaths(r Recipe) []string {
	ps := []string{cmp.Or(r.ItemsPath, "$")}
	for _, p := range []string{r.NextCursorPath, r.NextPagePath} {
		if p != "" {
			ps = append(ps, p)
		}
	}
	if f := r.Fields; f != nil {
		for _, p := range []string{f.ID, f.Thread, f.Title, f.Sender, f.SenderID, f.Chat, f.ChatName, f.Seen, f.ReplyTo, f.Time, f.Body, f.Link, f.DueDate} {
			if p != "" {
				ps = append(ps, p)
			}
		}
	}
	return ps
}

func FirstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return Clip(s, 300)
}

// thingItem is one row of a things recipe's answer (#6296) as a held item: the row as this build reads the connectors'
// rows (ConnectorInboxThing), its kind the recipe's when it has none; keyed by a hash of all of it, so a row whose
// state changed (read, replied, a new move) is kept again. False when it has no thread or last.
func thingItem(v any, kind string) (Mapped, bool) {
	raw, _ := json.Marshal(v)
	var t connectorwire.InboxThing
	if json.Unmarshal(raw, &t) != nil || strings.TrimSpace(t.Thread) == "" || strings.TrimSpace(t.Last) == "" {
		return Mapped{}, false
	}
	t.Kind = cmp.Or(t.Kind, kind)
	row, err := json.Marshal(t)
	if err != nil {
		return Mapped{}, false
	}
	h := HashOf(string(row))
	it := Item{UID: "t:" + h[:24], Kind: t.Kind, Thread: Clip(t.Thread, TitleMax), Title: Clip(OneLine(t.Title), TitleMax),
		Sender: Clip(OneLine(t.Sender), TitleMax), Body: Clip(t.Preview, BodyMax), Link: t.URL, Thing: row}
	if !t.At.IsZero() {
		at := t.At
		it.Time = &at
	}
	return Mapped{Item: it, IDFound: true, Hash: h, HasTitle: it.Title != ""}, true
}

// NewOnes are the pulled items not seen yet, each once (a page can repeat an item).
func NewOnes(items []Mapped, seen map[string]bool) []Mapped {
	var out []Mapped
	in := map[string]bool{}
	for _, m := range items {
		if seen[m.Item.UID] || in[m.Item.UID] {
			continue
		}
		in[m.Item.UID] = true
		out = append(out, m)
	}
	return out
}

func UIDs(items []Mapped) []string {
	out := make([]string, len(items))
	for i, m := range items {
		out[i] = m.Item.UID
	}
	return out
}

// AnswerOf is a things recipe's answer as kept (Subscription.Answer): its rows' UIDs in its order, a repeated row once.
func AnswerOf(items []Mapped) []string {
	out := make([]string, 0, len(items))
	had := make(map[string]bool, len(items))
	for _, m := range items {
		if !had[m.Item.UID] {
			had[m.Item.UID] = true
			out = append(out, m.Item.UID)
		}
	}
	return out
}
