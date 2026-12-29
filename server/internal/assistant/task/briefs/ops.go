package briefs

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// ---- named state operations ----

// RecordDispatch records one task_plan round, unless that round is already on the log.
func (b *Book) RecordDispatch(ctx context.Context, h Host, id string, ev BriefEvent, roundID string) (TaskBrief, bool, error) {
	return b.change(ctx, h, id, func(tb *Entry) bool {
		for _, e := range tb.st.Log {
			if e.Kind == EventDispatch && e.RoundID == roundID {
				return false
			}
		}
		tb.st.Log = append(tb.st.Log, ev)
		return true
	})
}

// RecordCompletion records the first active completion of roundID for todoID; a later report for the same round is
// ignored.
func (b *Book) RecordCompletion(ctx context.Context, h Host, id string, ev BriefEvent, roundID, todoID string) (TaskBrief, bool, error) {
	return b.change(ctx, h, id, func(tb *Entry) bool {
		if tb.CompletionFor(roundID, todoID) != nil {
			return false
		}
		tb.st.Log = append(tb.st.Log, ev)
		return true
	})
}

// RecordEstimateDueTold marks accepted delivery of the current estimate_due, once per estimate clock.
func (b *Book) RecordEstimateDueTold(ctx context.Context, h Host, id string, ev BriefEvent) (bool, error) {
	_, changed, err := b.change(ctx, h, id, func(tb *Entry) bool {
		if tb.estimateDueToldAt() != nil {
			return false
		}
		tb.st.Log = append(tb.st.Log, ev)
		return true
	})
	return changed, err
}

// MarkOverdue records the overdue mark for the current clock, once.
func (b *Book) MarkOverdue(ctx context.Context, h Host, id string, ev BriefEvent) (bool, error) {
	_, changed, err := b.change(ctx, h, id, func(tb *Entry) bool {
		if tb.overdueAt() != nil {
			return false
		}
		tb.st.Log = append(tb.st.Log, ev)
		return true
	})
	return changed, err
}

// SetResult stores the work's final result.
func (b *Book) SetResult(ctx context.Context, h Host, id string, result BriefResult) (TaskBrief, bool, error) {
	return b.change(ctx, h, id, func(tb *Entry) bool {
		tb.st.Result = &result
		return true
	})
}

// RecordMemory notes the memory entries a to-do's first start carried, once per distinct set.
func (b *Book) RecordMemory(ctx context.Context, h Host, id, todoID string, entries, sensitive []string) (bool, error) {
	_, changed, err := b.change(ctx, h, id, func(tb *Entry) bool {
		for i := len(tb.st.Log) - 1; i >= 0; i-- {
			e := tb.st.Log[i]
			if e.Kind == EventMemory && e.Todo == todoID {
				if slices.Equal(e.Entries, entries) {
					return false
				}
				break
			}
		}
		tb.st.Log = append(tb.st.Log, BriefEvent{At: time.Now().UTC(), Kind: EventMemory, Todo: todoID,
			Entries: entries, SensitiveEntries: sensitive})
		return true
	})
	return changed, err
}

// ---- read-only link index for lists ----

// Index is the read-once link aggregation a whole to-do list needs: each to-do's brief, the links on each brief and the
// conversations each brief names.
type Index interface {
	// Of maps a to-do id to its brief id.
	Of() map[string]string
	// On maps a brief id to its to-do links.
	On() map[string]map[string]TaskBriefLink
	// Convs maps a brief id to the conversations it references.
	Convs() map[string][]string
}

type index struct {
	of    map[string]string
	on    map[string]map[string]TaskBriefLink
	convs map[string][]string
}

func (i *index) Of() map[string]string                   { return i.of }
func (i *index) On() map[string]map[string]TaskBriefLink { return i.on }
func (i *index) Convs() map[string][]string              { return i.convs }

// ColdLink is a link from archived to-do history the root still holds; its entry is the decoded cold brief. Its
// fields are unexported; construct it with NewColdLink.
type ColdLink struct {
	todoID string
	entry  *Entry
	link   TaskBriefLink
	head   db.TaskBriefHeader
}

// NewColdLink builds a cold link value.
func NewColdLink(todoID string, entry *Entry, link TaskBriefLink, head db.TaskBriefHeader) ColdLink {
	return ColdLink{todoID: todoID, entry: entry, link: link, head: head}
}

// BuildIndex aggregates live links and the root's cold (archived) links under one lock.
func (b *Book) BuildIndex(cold []ColdLink) Index {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := &index{
		of:    make(map[string]string, len(b.links)),
		on:    map[string]map[string]TaskBriefLink{},
		convs: map[string][]string{},
	}
	for todo, l := range b.links {
		records.IndexBriefs(out.of, out.on, out.convs, todo, l.Brief, l, func() []string {
			head, _ := b.history.Header(l.Brief)
			return refsOf(b.briefs[l.Brief], head)
		})
	}
	for _, c := range cold {
		records.IndexBriefs(out.of, out.on, out.convs, c.todoID, c.link.Brief, c.link, func() []string {
			return refsOf(c.entry, c.head)
		})
	}
	return out
}

func refsOf(tb *Entry, head db.TaskBriefHeader) []string {
	if tb != nil {
		return append(ConversationsOf(tb.rec, tb.st.Log), tb.history.Conversations...)
	}
	return head.Conversations
}

// ConversationsOf lists the conversations a brief record, its request and its log reference.
func ConversationsOf(rec BriefRecord, log []BriefEvent) []string {
	return records.Conversations(rec.Conversation, rec.Request, log,
		func(r *BriefRequest) (string, []string) { return r.Conversation, r.Via },
		func(e BriefEvent) (string, *BriefRequest) { return e.By, e.Approval })
}

// ---- projection facts for the to-do list ----

// ProjectionFact is the brief-derived part of one list row's projection, computed under one lock.
// ProjectionFact is the brief-derived part of one list row's projection, computed under one lock.
type ProjectionFact interface {
	BriefID() string
	WorkMode() assistantwire.WorkMode
	CompletionMode() assistantwire.CompletionMode
	HasCriteria() bool
	Known() bool
	HasEntry() bool
	Historical() bool
}

type projectionFact struct {
	briefID        string
	workMode       assistantwire.WorkMode
	completionMode assistantwire.CompletionMode
	hasCriteria    bool
	known          bool
	hasEntry       bool
	historical     bool
}

func (f *projectionFact) BriefID() string                              { return f.briefID }
func (f *projectionFact) WorkMode() assistantwire.WorkMode             { return f.workMode }
func (f *projectionFact) CompletionMode() assistantwire.CompletionMode { return f.completionMode }
func (f *projectionFact) HasCriteria() bool                            { return f.hasCriteria }
func (f *projectionFact) Known() bool                                  { return f.known }
func (f *projectionFact) HasEntry() bool                               { return f.hasEntry }
func (f *projectionFact) Historical() bool                             { return f.historical }

// ProjectionFacts returns the brief facts for todoIDs in one locked pass, falling back to the cold links the root
// holds for archived rows.
func (b *Book) ProjectionFacts(todoIDs []string, cold map[string]ColdLink) map[string]ProjectionFact {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]ProjectionFact, len(todoIDs))
	for _, id := range todoIDs {
		f := &projectionFact{briefID: b.links[id].Brief}
		brief := b.briefs[f.BriefID()]
		head, known := b.history.Header(f.BriefID())
		if c, ok := cold[id]; ok && f.briefID == "" {
			brief, head, known = c.entry, c.head, c.link.Brief != ""
			f.historical = true
		}
		if brief != nil {
			contract := brief.contract()
			f.workMode, f.completionMode = contract.WorkMode, contract.CompletionMode
			f.hasCriteria = len(brief.rec.DoneWhen) > 0
			f.hasEntry = true
		} else if known {
			f.workMode = assistantwire.WorkMode(head.WorkMode)
			f.completionMode = assistantwire.CompletionMode(head.CompletionMode)
			f.hasCriteria = head.HasCriteria
			f.known = true
		}
		out[id] = f
	}
	return out
}
