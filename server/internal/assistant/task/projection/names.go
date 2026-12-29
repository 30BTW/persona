package projection

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"iter"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// Names is what an answer says of the to-dos its reader is not shown, once the answer is built: nothing that tells
// which to-do one is. It reads the finished JSON, so a field added later is covered the day it is added; what is listed
// here is only what a field keeps (a count, the reader's own text), never what it gives up.
//
//   - A field that holds such a to-do's id is left out, as it is when there is none, and a title beside it gives way to
//     other, the words for a to-do that is not named.
//   - An entry of a list that is about such a to-do goes, unless the list counts what a row waits for
//     (countedLists): there it stays, unnamed.
//   - A sentence that has the id or a title of one in it says other instead.
//   - The row's own title and notes, which its owner wrote, stay as they are (own).
//
// A to-do no longer kept is known by its id alone. The fields that link a row to another to-do (links) give it up, as they
// did before the answer was read whole; anywhere else its id names nothing, and is left as it is. One that was deleted while its
// reader was not shown it is as one that is kept, without a title: its id gives way everywhere.
type Names struct {
	unshown map[string]string   // the title of each to-do the reader is not shown, by id: "" when none is kept
	gone    map[string]bool     // the ids no to-do is kept under
	records map[string][]byte   // the record of each to-do the answer names, by id
	linked  map[string][]string // the ids each of them holds
	texts   []name              // every title to look for in a sentence, the longest first: one may begin another
	about   map[string]bool     // the to-dos the answer itself is about, which its route judged
	subject []string            // the to-do of the route
	other   string
	quoting bool // the answer is made of other people's messages
}

// name is a title of the to-do id: its own, or one a record still gives it.
type name struct{ id, title string }

// NamesWithout is the Names of a reader who is not shown the to-dos of titles, their titles by id, for an answer about the
// to-dos subject. gone are the words of the answer that look like the id of a to-do and are none's. records are the
// encoded to-dos the answer names, by id: a sentence of a row or of its history may give a title away without the id beside it,
// and a record may keep a title the to-do had before.
func NamesWithout(titles map[string]string, gone []string, records map[string][]byte, subject []string, other string) Names {
	linked := make(map[string][]string, len(records))
	for id, record := range records {
		linked[id] = TodoTokens(record)
	}
	return namesWithout(titles, gone, records, linked, subject, other)
}

func namesWithout(titles map[string]string, gone []string, records map[string][]byte, linked map[string][]string, subject []string, other string) Names {
	n := Names{unshown: titles, gone: map[string]bool{}, records: records, linked: linked, subject: subject, other: other}
	for _, id := range gone {
		if todoID.MatchString(id) { // not a word that starts the same way, as a wait's kind todo_handoff does
			n.gone[id] = true
		}
	}
	return n
}

// judgedKey keys what a request's handlers judged of to-dos, by id: whether the reader is shown it.
type judgedKey struct{}

// Judging is ctx for a request whose handlers note what they judge (Judge), so that its answer is told without judging it again.
func Judging(ctx context.Context) context.Context {
	return context.WithValue(ctx, judgedKey{}, new(sync.Map))
}

// Judge notes that the reader of ctx's request is shown to-do id, or is not.
func Judge(ctx context.Context, id string, shown bool) {
	if judged, ok := ctx.Value(judgedKey{}).(*sync.Map); ok {
		judged.Store(id, shown)
	}
}

// NamesFor is NamesWithout for the answer to ctx's request about the to-dos subject, whose words tokens may be ids of to-dos.
// find is a to-do's title and its record, false when nothing is known of the id; hidden judges those nothing judged yet, true for one the
// reader is not shown. What the records of the to-dos found name is judged with them.
func NamesFor(ctx context.Context, subject, tokens []string, find func(id string) (title string, record any, kept bool), hidden func(ids []string) map[string]bool, other string) Names {
	ids, records, linked := slices.Concat(subject, tokens), map[string][]byte{}, map[string][]string{}
	for _, id := range slices.Clone(ids) {
		if _, record, kept := find(id); kept {
			records[id], _ = json.Marshal(record)
			linked[id] = TodoTokens(records[id])
			ids = append(ids, linked[id]...)
		}
	}
	judged, ok := ctx.Value(judgedKey{}).(*sync.Map)
	if !ok {
		judged = new(sync.Map)
	}
	slices.Sort(ids)
	titles, gone, ask := map[string]string{}, []string(nil), []string(nil)
	for _, id := range slices.Compact(ids) {
		title, _, kept := find(id)
		if !kept {
			gone = append(gone, id)
			continue
		}
		switch shown, known := judged.Load(id); {
		case !known:
			ask = append(ask, id)
		case shown == true:
			continue
		}
		titles[id] = title
	}
	if len(ask) > 0 {
		unshown := hidden(ask)
		maps.DeleteFunc(titles, func(id, _ string) bool { h, asked := unshown[id]; return asked && !h })
	}
	return namesWithout(titles, gone, records, linked, subject, other)
}

// Quoting is n for an answer made of other people's messages, whose words stay as they were sent.
func (n Names) Quoting() Names {
	n.quoting = true
	return n
}

var (
	todoToken = lazyre.New(`todo_[0-9A-Za-z_-]+`)
	todoID    = lazyre.New(`^todo_[0-9a-f]{12,}$`)
)

// TodoTokens are the words of an encoded answer that may be the id of a to-do, each once.
func TodoTokens(answer []byte) []string {
	seen, out := map[string]bool{}, []string(nil)
	for _, token := range todoToken.FindAll(answer, -1) {
		if !seen[string(token)] {
			seen[string(token)] = true
			out = append(out, string(token))
		}
	}
	return out
}

// Refusing is n for the refusal of a request that sent ids itself. It says of a to-do the reader is not shown what it says
// of none: the ids it was sent, and no less when a word of it happens to be such a to-do's title.
func (n Names) Refusing(sent []string) Names {
	for _, id := range n.subject {
		if _, unshown := n.unshown[id]; unshown {
			return Names{}
		}
	}
	n.unshown, n.records, n.linked = maps.Clone(n.unshown), maps.Clone(n.records), maps.Clone(n.linked)
	for _, id := range sent {
		if _, unshown := n.unshown[id]; unshown {
			delete(n.unshown, id)
			delete(n.records, id)
			delete(n.linked, id)
		}
	}
	n.gone = nil
	return n
}

// Answer is the encoded answer raw as its reader is told it: raw itself when there is nothing in it to leave out. An entry of a
// list says what the entry names: a title that gives way in one row is an ordinary word in another. The cards of a feed's
// tasks repeat what the plans beside them say. A row that names no such to-do is not even read: its bytes stay.
func (n Names) Answer(raw []byte) ([]byte, error) {
	if len(n.unshown)+len(n.gone) == 0 || len(raw) == 0 {
		return raw, nil
	}
	root, err := readParts(raw)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return n.whole(raw)
	}
	n.about = map[string]bool{}
	for _, own := range []any{root.values["id"], root.values["todo"], root.values["task"]} {
		if row, ok := own.(*object); ok {
			own = row.values["id"]
		}
		if id, ok := own.(string); ok {
			n.about[id] = true
		}
	}
	if _, row := root.values["id"].(string); row {
		return n.whole(raw) // one row, whose lists are its own
	}
	told, rest, changed := map[string]any{}, newObject(len(root.fields)), false
	all := n.of(TodoTokens(raw), root)
	for _, field := range root.fields {
		rows, ok := root.values[field].([]json.RawMessage)
		if !ok {
			rest.set(field, root.values[field])
			continue
		}
		list := make([]any, 0, len(rows))
		for _, row := range rows {
			ids, cards := TodoTokens(row), field == "task_cards"
			if n.sent(root, field) || !cards && !n.concerns(ids) {
				list = append(list, row)
				continue
			}
			v, err := readAnswer(row)
			if err != nil {
				return nil, err
			}
			says := all
			if !cards {
				says = n.of(ids, v)
			}
			next, _ := says.value("", field, []any{v}).([]any)
			same := len(next) == 1 && equal(next[0], v)
			if changed = changed || !same; same {
				next = []any{row}
			}
			list = append(list, next...)
		}
		told[field] = list
	}
	kept := all.object("", rest)
	if changed = changed || !equal(kept, rest); !changed {
		return raw, nil
	}
	out := newObject(len(root.fields))
	for _, field := range root.fields {
		if list, ok := told[field]; ok {
			out.set(field, list)
		} else if v, ok := kept.values[field]; ok {
			out.set(field, v)
		}
	}
	return encoded(out, raw)
}

// whole is raw, one value, as the reader is told it.
func (n Names) whole(raw []byte) ([]byte, error) {
	v, err := readAnswer(raw)
	if err != nil {
		return nil, err
	}
	told := n.of(TodoTokens(raw), v).value("", "", v)
	if equal(told, v) {
		return raw, nil
	}
	return encoded(told, raw)
}

// concerns reports whether one of ids is of a to-do that is not named, or the record of one is linked to such a to-do.
func (n Names) concerns(ids []string) bool {
	unnamed := func(id string) bool { _, unshown := n.unshown[id]; return unshown || n.gone[id] }
	return slices.ContainsFunc(ids, func(id string) bool {
		return unnamed(id) || slices.ContainsFunc(n.linked[id], unnamed)
	}) || slices.ContainsFunc(n.subject, func(id string) bool { return slices.ContainsFunc(n.linked[id], unnamed) })
}

// Told is params, those of an event, as the reader names is asked for is told them: params itself when there is nothing in
// them to leave out.
func Told(params any, names func(tokens []string) Names) any {
	raw, err := json.Marshal(params)
	if err != nil {
		return params
	}
	if told, err := names(TodoTokens(raw)).Answer(raw); err == nil && !bytes.Equal(told, raw) {
		return json.RawMessage(told)
	}
	return params
}

// TitlesOf are the titles of todos, by id.
func TitlesOf[T any](todos map[string]T, title func(T) string) map[string]string {
	titles := make(map[string]string, len(todos))
	for id, t := range todos {
		titles[id] = title(t)
	}
	return titles
}

// Said are, for each of texts, the to-dos of todos (id, title) it tells of: by their id, or by a title it gives away.
func Said(texts []string, todos iter.Seq2[string, string]) [][]string {
	out, lines := make([][]string, len(texts)), make([]text, len(texts))
	var joined strings.Builder
	for i, text := range texts {
		lines[i] = written(text)
		joined.WriteString(lines[i].line + "\n")
	}
	all := joined.String()
	for id, title := range todos {
		title = oneLine(title)
		start := []rune(title)
		if start = start[:min(len(start), least(title))]; !strings.Contains(all, id) && (title == "" || !strings.Contains(all, string(start))) {
			continue
		}
		n := Names{texts: []name{{title: title}}, other: "\x00"}
		for i, text := range texts {
			if strings.Contains(text, id) || title != "" && n.untitled(lines[i]).s != text {
				out[i] = append(out[i], id)
			}
		}
	}
	return out
}

// of is n for the sentences of v, whose words ids may be to-dos: the titles, now and before, of each to-do v names, or that
// the record of one it names, or of the answer's subject, does.
func (n Names) of(ids []string, v any) Names {
	named := map[string]bool{}
	n.texts = n.besides(v, nil)
	for _, id := range slices.Concat(ids, n.subject) {
		named[id] = true
		linked := false
		for _, link := range n.linked[id] {
			named[link] = true
			linked = linked || n.hides("", "", link)
		}
		if !linked {
			continue // the record keeps no title of one either
		}
		if record, err := readAnswer(n.records[id]); err == nil {
			n.texts = n.besides(record, n.texts)
		}
	}
	for id := range named {
		if title := n.unshown[id]; title != "" && !n.about[id] { // none is kept of a deleted one
			n.texts = append(n.texts, name{id, oneLine(title)})
		}
	}
	slices.SortFunc(n.texts, func(a, b name) int {
		return cmp.Or(cmp.Compare(len(b.title), len(a.title)), strings.Compare(a.title, b.title), strings.Compare(a.id, b.id))
	})
	n.texts = slices.Compact(n.texts)
	return n
}

// besides are out with what v still says beside the id of a to-do in unshown: the title it had before, or what was said for
// one when it is long enough to be no word any line may have. Any other no longer kept gives up no more than its fields.
func (n Names) besides(v any, out []name) []name {
	var walk func(in string, v any)
	walk = func(in string, v any) {
		switch v := v.(type) {
		case []any:
			for _, entry := range v {
				walk(in, entry)
			}
		case *object:
			for _, field := range v.fields {
				held := v.values[field]
				id, _ := held.(string)
				for next, title := range beside[field] {
					said, _ := v.values[next].(string)
					if _, kept := n.unshown[id]; !kept || !title || said == "" || !n.hides(in, field, id) || !titled(v, field, next) {
						continue
					}
					if line := oneLine(said); next != "summary" || utf8.RuneCountInString(line) > least(line) {
						out = append(out, name{id, line})
					}
				}
				walk(field, held)
			}
		}
	}
	walk("", v)
	return out
}

// titled reports whether next, beside the id field holds, is about the to-do of the id: the title of a row with an id of its own
// is the row's.
func titled(row *object, field, next string) bool {
	_, own := row.values["id"].(string)
	return !own || field == "id" || next != "title"
}

// oneLine is a title as a sentence takes it: whatever white space it is typed with, and whichever way its letters are encoded.
func oneLine(title string) string { return written(strings.TrimSpace(title)).line }

// text is what titles are looked for in: s as it is, line as oneLine writes a title, and where in s each byte of line is; at is nil
// when they are the same.
type text struct {
	s, line string
	at      []int
}

// written is s with its line.
func written(s string) text {
	normal, blank := norm.NFC.IsNormalString(s), func(r rune) bool { return r != ' ' && unicode.IsSpace(r) }
	if normal && !strings.Contains(s, "  ") && !strings.ContainsFunc(s, blank) {
		return text{s: s, line: s}
	}
	line, at := make([]byte, 0, len(s)), make([]int, 0, len(s)+1)
	for i, size := 0, 0; i < len(s); i += size {
		r, width := utf8.DecodeRuneInString(s[i:])
		size = width
		switch {
		case unicode.IsSpace(r):
			if len(line) == 0 || line[len(line)-1] != ' ' {
				line, at = append(line, ' '), append(at, i)
			}
		case normal:
			for k := range width {
				line, at = append(line, s[i+k]), append(at, i+k)
			}
		default: // a letter with its marks, which may be fewer bytes in one
			size = norm.NFC.NextBoundaryInString(s[i:], true)
			for _, b := range []byte(norm.NFC.String(s[i : i+size])) {
				line, at = append(line, b), append(at, i)
			}
		}
	}
	return text{s: s, line: string(line), at: append(at, len(s))}
}

// inside reports whether the byte at i of line is within what is one letter in s.
func (t text) inside(i int) bool {
	return t.at != nil && i > 0 && t.at[i] == t.at[i-1]
}

// part is what s has where line has the bytes from start to end.
func (t text) part(start, end int) string {
	if t.at == nil {
		return t.s[start:end]
	}
	return t.s[t.at[start]:t.at[end]]
}

// hides reports whether v, what field of the value of in holds, is the id of a to-do that is not named there.
func (n Names) hides(in, field string, v any) bool {
	id, ok := v.(string)
	if !ok || n.about[id] {
		return false
	}
	if _, unshown := n.unshown[id]; unshown {
		return true
	}
	return n.gone[id] && (links[field] && in != "lineage" || links[in+"."+field])
}

// links are the fields that link a row to another to-do, by their name, or by what they are in and their name.
var links = map[string]bool{
	"part_of": true, "split_from": true, "covered_by": true, "merged_into": true, "after": true, "handoff_todo_id": true,
	"follow_up_todo_id": true, "follow_up_todo_ids": true, "needs_user_todo_id": true, "owner_abandoned_follow_ups": true,
	"prerequisite_blockers": true, "request_gate": true, "parent": true, "continues": true, "reuse_todo": true,
	"prerequisites.todo_id": true, "active_blockers.target_ref": true, "distinct_from.todo_id": true, "covered_by.todo_id": true,
	"handoff.todo_id": true, "target.todo_id": true, "wait_target.ref": true, "primary_wait.todo_id": true, "args.todo_id": true,
}

// own reports whether field of row is what the owner wrote of the row itself. A reader that may edit a row writes its
// title and notes back, so they are never reworded. The title of what is no to-do, task or plan's task is no such words.
func own(row *object, field string) bool {
	switch field {
	case "notes":
		return true
	case "title":
		for _, mark := range []string{"notes", "prompt", "plan_id"} {
			if _, ok := row.values[mark]; ok {
				return true
			}
		}
		id, _ := cmp.Or(row.values["id"], row.values["todo_id"]).(string)
		return todoToken.MatchString(id)
	}
	return false
}

// sent reports whether field of row is a message as it was sent, in an answer made of messages: a row of the Inbox has
// its preview always, and a row's messages are a list beside it.
func (n Names) sent(row *object, field string) bool {
	if !n.quoting || field == "messages" {
		return n.quoting
	}
	_, message := row.values["preview"]
	return message && messages[field]
}

// messages are the fields of an Inbox row that hold what was sent.
var messages = map[string]bool{
	"title": true, "sender": true, "preview": true, "body": true, "context": true, "summary": true, "translations": true,
	"mail": true, "lark": true, "doc": true, "moment": true, "connector": true, "conversation": true,
}

// countedLists are the lists whose entries stay, unnamed: what a row counts what it waits for with, and the cards of an
// Agent's session, which its session tells whether to show.
var countedLists = map[string]bool{
	"interactions":  true,
	"prerequisites": true, "active_blockers": true, "overlaps": true, // objects
	"prerequisite_blockers": true, "blockers": true, // ids
}

// codes are the fields that hold a state, a kind, a name of a tool or a place, in one word that a title may happen to
// spell. Only an id gives way in it.
var codes = map[string]bool{
	"state": true, "status": true, "kind": true, "key": true, "type": true, "code": true, "verdict": true, "phase": true, "stage": true,
	"section": true, "source": true, "role": true, "mode": true, "permission": true, "capability": true, "priority": true,
	"item_type": true, "stage_kind": true, "waiting_kind": true, "reason_key": true, "error_code": true, "lifecycle_state": true,
	"runtime": true, "agent": true, "launcher": true, "model": true, "effort": true, "speed": true, "tier": true, "channel": true,
	"cwd": true, "path": true, "branch": true, "url": true, "machine": true, "machine_id": true, "session_id": true, "project": true,
}

// always are the fields that hold an id wherever they are defined: one that is not told is empty.
var always = map[string]bool{"todo_id": true, "ref": true, "target": true, "target_ref": true}

// beside are the fields that say more of the to-do whose id the field named by the key holds, next to it: its title,
// and what else tells of it. true: a title, which gives way to other; false: left empty.
var beside = map[string]map[string]bool{
	"id":              {"title": true},
	"todo_id":         {"title": true, "todo_title": true, "task_title": true, "title_from": true, "title_to": true, "todo_url": false, "todo_state": false},
	"task_id":         {"title": true, "task_title": true},
	"part_of":         {"parent_title": true},
	"covered_by":      {"covered_by_title": true},
	"owner_id":        {"owner_title": true},
	"handoff_todo_id": {"waiting_on": true},
	"target_ref":      {"target_title": true, "target_status": false},
	"ref":             {"summary": true},
	"target":          {"url": false},
}

// value is v, what field key of the value of in holds, as the reader is told it.
func (n Names) value(in, key string, v any) any {
	switch v := v.(type) {
	case string:
		if n.hides(in, key, v) {
			return ""
		}
		return n.sentence(key, v)
	case []any:
		out := make([]any, 0, len(v))
		for _, entry := range v {
			about := n.hides(in, key, entry)
			if row, ok := entry.(*object); ok {
				about = n.hides(key, "id", row.values["id"]) || n.hides(key, "todo_id", row.values["todo_id"])
				entry = n.value("", key, entry)
			} else {
				entry = n.value(in, key, entry)
			}
			if !about || countedLists[key] {
				out = append(out, entry)
			}
		}
		return out
	case *object:
		return n.object(key, v)
	default:
		return v
	}
}

// object is v, the value of field key, as the reader is told it.
func (n Names) object(key string, v *object) *object {
	out := newObject(len(v.fields))
	for _, field := range v.fields {
		held := v.values[field]
		if n.hides("", key, field) {
			continue // a map by to-do
		}
		if of, ok := held.(*object); ok && field == "result" && n.hides(field, "todo_id", of.values["todo_id"]) {
			continue // how another to-do ended
		}
		hidden := n.hides(key, field, held)
		if id, _ := held.(string); hidden && slices.Contains(n.subject, id) {
			out.set(field, held) // the reader named it itself
			continue
		}
		// Required planning notes become empty when the entire value is a hidden id.
		if hidden && !always[field] && !(key == "planning" && field == "notes") {
			continue
		}
		if !hidden && (own(v, field) || n.sent(v, field)) {
			out.set(field, held)
			continue
		}
		next := n.value(key, field, held)
		if list, ok := next.([]any); ok && len(list) == 0 {
			if before, _ := held.([]any); len(before) > 0 {
				continue // as when there is none
			}
		}
		out.set(field, next)
	}
	for field := range beside {
		if !n.hides(key, field, v.values[field]) {
			continue
		}
		for next, title := range beside[field] {
			if said, ok := v.values[next].(string); !ok || said == "" || !titled(v, field, next) {
				continue
			}
			if title {
				out.set(next, n.other)
			} else {
				out.set(next, "")
			}
		}
	}
	return out
}

// sentence is s, the text of field key, with other for the id and the titles of each to-do n does not name, a title cut
// short included.
func (n Names) sentence(key, s string) string {
	out, word := s, !strings.ContainsFunc(s, unicode.IsSpace)
	for _, id := range TodoTokens([]byte(s)) {
		if _, unshown := n.unshown[id]; !unshown || n.about[id] {
			continue
		}
		if word && strings.Contains(s, "://") {
			return "" // a link to it
		}
		out = n.replace(text{s: out, line: out}, id).s
	}
	if word && codes[key] || norm.NFC.IsNormalString(out) && !slices.ContainsFunc(n.texts, func(name name) bool { return strings.Contains(out, begins(name.title)) }) {
		return out
	}
	return n.untitled(written(out)).s
}

// untitled is t with other for the titles of each to-do n does not name.
func (n Names) untitled(t text) text {
	for _, name := range n.texts {
		t = n.uncut(n.replace(t, name.title), name.title)
	}
	return t
}

// replace is t with other for each word that is name: a name that ends in a letter is not looked for inside a longer
// word. Scripts that write without spaces have no such words.
func (n Names) replace(t text, name string) text {
	if name == "" || !strings.Contains(t.line, name) {
		return t
	}
	var out strings.Builder
	for at := 0; ; {
		i := strings.Index(t.line[at:], name)
		if i < 0 {
			out.WriteString(t.part(at, len(t.line)))
			return written(out.String())
		}
		start, end := at+i, at+i+len(name)
		before, _ := utf8.DecodeLastRuneInString(t.line[:start])
		first, _ := utf8.DecodeRuneInString(name)
		last, _ := utf8.DecodeLastRuneInString(name)
		after, _ := utf8.DecodeRuneInString(t.line[end:])
		out.WriteString(t.part(at, start))
		if spaced(before) && spaced(first) || spaced(last) && spaced(after) || t.inside(start) || t.inside(end) {
			out.WriteString(t.part(start, end))
		} else {
			out.WriteString(n.other)
		}
		at = end
	}
}

// spaced reports whether r is of a script that puts spaces between its words.
func spaced(r rune) bool {
	return (unicode.IsLetter(r) || unicode.IsDigit(r)) && !unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai)
}

const (
	ellipsis = "…"
	// leastCut is how many characters of a title before a cut tell it is that title's, and leastDense how many of a script
	// that writes without spaces, where each says as much as a syllable. Fewer are words any line may end with.
	leastCut, leastDense = 8, 4
	// leastLong is how long a text is that may have been cut at its end without an ellipsis: a list cuts its lines at 160.
	leastLong = 100
)

// least is how many characters tell the start of title from words any line may have.
func least(title string) int {
	n := 0
	for _, r := range title {
		if spaced(r) {
			return leastCut
		}
		if n++; n == leastDense {
			break
		}
	}
	return leastDense
}

// begins is what a text with title in it, or with title cut short, has whatever white space it is written with.
func begins(title string) string {
	word, _, _ := strings.Cut(title, " ")
	start := []rune(word)
	return string(start[:min(len(start), least(title))])
}

// begun reports whether said is what a cut leaves of letter: the letter itself, unless the cut is only inside it (short), or its
// beginning, as a letter may be written with its marks apart.
func begun(letter, said rune, short bool) bool {
	if letter == said {
		return !short
	}
	whole, part := []rune(norm.NFD.String(string(letter))), []rune(norm.NFD.String(string(said)))
	return whole[0] == part[0] && !slices.ContainsFunc(part, func(mark rune) bool { return !slices.Contains(whole, mark) }) // in any order
}

// uncut is t with other for title where t cuts it short: before an ellipsis, or at the end of a long text.
func (n Names) uncut(t text, title string) text {
	full, least := []rune(title), least(title)
	if len(full) <= least || !strings.Contains(t.line, string(full[:least])) {
		return t
	}
	cut := func(part string) string {
		t := written(part)
		said, starts := []rune(t.line), []int(nil)
		for i := range t.line {
			starts = append(starts, i)
		}
		for k := min(len(full), len(said)); k >= least; k-- {
			at, last := len(said)-k, len(said)-1
			if string(said[at:last]) == string(full[:k-1]) && begun(full[k-1], said[last], k == len(full)) && !t.inside(starts[at]) && (at == 0 || !spaced(said[at-1]) || !spaced(full[0])) {
				return t.part(0, starts[at]) + n.other
			}
		}
		return part
	}
	parts := strings.Split(t.s, ellipsis)
	for i := range parts[:len(parts)-1] {
		parts[i] = cut(parts[i])
	}
	if last := len(parts) - 1; utf8.RuneCountInString(t.s) >= leastLong {
		parts[last] = cut(parts[last])
	}
	if told := strings.Join(parts, ellipsis); told != t.s {
		return written(told)
	}
	return t
}
