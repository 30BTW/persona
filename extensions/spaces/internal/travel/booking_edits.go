package travel

import (
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// InternalCalendarValue identifies the opaque linkage without reserving a
// name on unrelated spaces or partially matching custom plan types.
func InternalCalendarValue(t *kernel.Type, key string) bool {
	return key == calendarLink && CalendarField(t, key)
}

// HiddenField reports whether key holds internal travel bookkeeping whose raw
// serialized value must stay out of general queries, search, and generic views.
func HiddenField(sp *kernel.Space, t *kernel.Type, key string) bool {
	return InternalCalendarValue(t, key) || LedgerField(sp, t, key)
}

// PublicSpace returns a read-only shallow view of sp with hidden bookkeeping
// values omitted from entity value maps so generic queries, full-text search,
// cards, and tables never match or display internal ledger or calendar payloads.
// Spaces without hidden values are returned unchanged.
func PublicSpace(sp *kernel.Space) *kernel.Space {
	if sp == nil {
		return nil
	}
	var hidden map[string][]string
	for _, t := range sp.Types {
		if t == nil || (t.Key != "trip" && t.Key != "plan") {
			continue
		}
		for i := range t.Props {
			key := t.Props[i].Key
			if HiddenField(sp, t, key) {
				if hidden == nil {
					hidden = map[string][]string{}
				}
				hidden[t.Key] = append(hidden[t.Key], key)
			}
		}
	}
	if len(hidden) == 0 {
		return sp
	}
	out := *sp
	var cloned bool
	for i, e := range sp.Entities {
		if e == nil || len(e.Values) == 0 {
			continue
		}
		keys := hidden[e.Type]
		if len(keys) == 0 {
			continue
		}
		redact := false
		for _, k := range keys {
			if _, ok := e.Values[k]; ok {
				redact = true
				break
			}
		}
		if !redact {
			continue
		}
		if !cloned {
			out.Entities = slices.Clone(sp.Entities)
			cloned = true
		}
		ne := *e
		ne.Values = maps.Clone(e.Values)
		for _, k := range keys {
			delete(ne.Values, k)
		}
		if len(ne.Values) == 0 {
			ne.Values = nil
		}
		out.Entities[i] = &ne
	}
	if !cloned {
		return sp
	}
	return &out
}

// ManualValues keeps ordinary notes, prices and dates editable. Moving a
// plan to another trip detaches its calendar identity: a later import for
// the old trip must never follow the move and change the other itinerary.
func ManualValues(sp *kernel.Space, t *kernel.Type, e *kernel.Entity, values map[string]any) error {
	if len(values) == 0 {
		return nil
	}
	for k := range values {
		if LedgerField(sp, t, k) {
			return ErrLedgerFields
		}
		if CalendarField(t, k) {
			return errors.New("Calendar links are managed by booking import and recovery.")
		}
	}
	raw, changesTrip := values["trip"]
	if !changesTrip || e == nil {
		return nil
	}
	booking := CalendarField(t, calendarLink) && e.Values[calendarLink] != nil
	allocation := LedgerField(sp, t, assignmentField) && e.Values[assignmentField] != nil
	if !booking && !allocation {
		return nil
	}
	prop, ok := lookup(t, "trip")
	if !ok || prop.Kind != kernel.KindRelation || prop.Many || prop.Target != "trip" {
		return ErrBookingFields
	}
	kind, _ := kernel.KindOf(prop.Kind)
	parsed, err := kind.Parse(&prop, raw)
	if err != nil {
		return err
	}
	if !slices.Equal(kind.Refs(parsed), kind.Refs(e.Values["trip"])) {
		if booking {
			values[calendarLink] = nil
			values[calendarSource] = nil
			values[canceledFor] = nil
		}
		if allocation {
			values[assignmentField] = nil
		}
	}
	return nil
}

// A derived plan is a separate local entry. The linked booking remains
// owned by the original plan even when both entries have the same title.
func DetachCopy(sp *kernel.Space, typ *kernel.Type, e *kernel.Entity, now time.Time) (*kernel.Entity, error) {
	values := map[string]any{}
	for _, key := range []string{calendarLink, calendarSource, canceledFor, assignmentField, ledgerField, paymentsField} {
		if e.Values[key] != nil && (CalendarField(typ, key) || LedgerField(sp, typ, key)) {
			values[key] = nil
		}
	}
	if len(values) == 0 {
		return e, nil
	}
	return sp.PutEntity(nil, kernel.EntityInput{ID: e.ID, Values: values}, now)
}
