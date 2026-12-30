package lifecycle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// Reminder is one item as the phone sends it. Its fields are private; JSON decoding and NewReminder are the two
// construction paths, and readReminder is the only consumer.
type Reminder struct {
	externalID string
	title      string
	notes      string
	dueAt      json.RawMessage
	dueDate    json.RawMessage
}

// NewReminder builds a Reminder from the module entry's decoded values. dueAt/dueDate keep the raw JSON so an
// explicit null stays distinguishable from a missing field.
func NewReminder(externalID, title, notes string, dueAt, dueDate json.RawMessage) Reminder {
	return Reminder{externalID: externalID, title: title, notes: notes, dueAt: dueAt, dueDate: dueDate}
}

// BadImport is a batch the phone sent wrong (400), as against a store failure (500).
type BadImport struct{ error }

// Unwrap exposes the validation error to errors.As/Is.
func (e *BadImport) Unwrap() error { return e.error }

// ReminderActions are the root-owned to-do operations the importer drives in batch order.
type ReminderActions interface {
	Store() db.PersonalTodoStore
	Create(ctx context.Context, title, notes string, due db.TodoEdit) (string, error)
	Remove(ctx context.Context, id string)
	Alive(id string) bool
	Edit(ctx context.Context, id string, edit db.TodoEdit) error
}

// Importer serializes reminder batches and owns their in-memory fallback links.
type Importer struct {
	mu     sync.Mutex
	memory map[[2]string]db.TodoImport
}

const importExternalIDMax = 512

const dayLayout = "2006-01-02"

// importFields is what a to-do takes from a reminder, and fingerprint the hashes it keeps of each.
type importFields struct {
	title, notes string
	due          db.TodoEdit
}

func fieldHash(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:8])
}

func (f importFields) dueKey() string {
	switch {
	case f.due.DueAt != nil:
		return "at:" + f.due.DueAt.UTC().Format(time.RFC3339)
	case f.due.DueDate != nil:
		return "day:" + f.due.DueDate.Format(dayLayout)
	}
	return ""
}

// fingerprint is "<title>.<notes>.<due>", a short hash of each, so a later import can tell which of them changed.
func (f importFields) fingerprint() string {
	return fieldHash(f.title) + "." + fieldHash(f.notes) + "." + fieldHash(f.dueKey())
}

// changedSince is the edit that brings a to-do from what was taken last (fingerprint old) to f.
func (f importFields) changedSince(old string) (db.TodoEdit, bool) {
	was := strings.Split(old, ".")
	if len(was) != 3 {
		was = []string{"", "", ""} // unreadable: take all of it
	}
	now := strings.Split(f.fingerprint(), ".")
	var e db.TodoEdit
	ok := false
	if now[0] != was[0] {
		t := f.title
		e.Title, ok = &t, true
	}
	if now[1] != was[1] {
		n := f.notes
		e.Notes, ok = &n, true
	}
	if now[2] != was[2] {
		e.SetDue, e.DueAt, e.DueDate, ok = true, f.due.DueAt, f.due.DueDate, true
	}
	return e, ok
}

// readReminder checks an item: its id and its fields as a to-do takes them. skip is true for one without a title.
func readReminder(in Reminder) (id string, f importFields, skip bool, err error) {
	id = strings.TrimSpace(in.externalID)
	if id == "" {
		return "", f, false, errors.New("external_id cannot be empty")
	}
	if utf8.RuneCountInString(id) > importExternalIDMax {
		return "", f, false, fmt.Errorf("external_id is longer than %d characters", importExternalIDMax)
	}
	plan := assistantwire.TodoPlanInput{DueAt: assistantwire.PlanValue(in.dueAt), DueDate: assistantwire.PlanValue(in.dueDate)}
	if in.dueAt == nil && in.dueDate == nil {
		plan.DueAt = assistantwire.PlanValue("null") // no due date in Reminders: none here either
	}
	if err := tododir.EditPlanInput(plan, &f.due); err != nil {
		return "", f, false, fmt.Errorf("%s: %w", id, err)
	}
	f.title, f.notes = strings.TrimSpace(in.title), strings.TrimSpace(in.notes)
	return id, f, f.title == "", nil
}

// ImportReminders fully validates the batch first, then serializes it and applies each item in order. The first error
// stops the batch; what was done stays done and the next import picks up the rest.
func (b *Importer) ImportReminders(ctx context.Context, items []Reminder, actions ReminderActions) (modapi.ReminderImportResult, error) {
	var res modapi.ReminderImportResult
	type item struct {
		id     string
		f      importFields
		noName bool
	}
	read := make([]item, 0, len(items))
	for _, in := range items {
		id, f, skip, err := readReminder(in)
		if err != nil {
			return res, &BadImport{error: err}
		}
		read = append(read, item{id, f, skip})
	}

	b.mu.Lock() // one batch at a time: two at once would make two to-dos of a new reminder
	defer b.mu.Unlock()
	if b.memory == nil {
		b.memory = map[[2]string]db.TodoImport{}
	}
	links := newImportLinks(actions.Store(), b.memory)
	const src = db.TodoImportSourceReminders
	for _, it := range read {
		now := time.Now().UTC()
		link, seen, err := links.get(ctx, src, it.id)
		if err != nil {
			return res, err
		}
		switch {
		case it.noName:
			res.Skipped++
		case !seen:
			id, err := actions.Create(ctx, it.f.title, it.f.notes, it.f.due)
			if err != nil {
				return res, err
			}
			ok, err := links.insert(ctx, db.TodoImport{Source: src, ExternalID: it.id, TodoID: id, Fingerprint: it.f.fingerprint()}, now)
			if err != nil || !ok {
				actions.Remove(ctx, id) // another manager imported it first: keep theirs
				if err != nil {
					return res, err
				}
				res.Unchanged++
				continue
			}
			res.Created++
		default:
			if link.TodoID == "" || !actions.Alive(link.TodoID) {
				res.Skipped++ // deleted in Persona: not brought back
				continue
			}
			edit, changed := it.f.changedSince(link.Fingerprint)
			if !changed {
				res.Unchanged++
				continue
			}
			if err := actions.Edit(ctx, link.TodoID, edit); errors.Is(err, db.ErrTodoNotFound) {
				res.Skipped++
				continue
			} else if err != nil {
				return res, err
			}
			if err := links.setFingerprint(ctx, src, it.id, it.f.fingerprint(), now); err != nil {
				return res, err
			}
			res.Updated++
		}
	}
	return res, nil
}
