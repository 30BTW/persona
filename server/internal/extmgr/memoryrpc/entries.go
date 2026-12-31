package memoryrpc

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Page bounds shared by memory_sources reads.
const (
	PageEntriesMost = 500
	AfterMost       = 512
)

// InitialProcReady reports whether a read that began before the extension
// process was ready (beginGen == 0) completed after the process became ready
// (curGen > 0) without an intervening generation advance.
func InitialProcReady(beginGen, stateGen, curGen uint64) bool {
	return beginGen == 0 && curGen > 0 && (stateGen == 0 || stateGen == curGen)
}

type memoryPageShape struct {
	Entries *[]json.RawMessage `json:"entries"`
	Tagged  *bool              `json:"tagged"`
	HasMore *bool              `json:"has_more"`
	After   *string            `json:"after"`
	// StandingBytes is the budget the program wants for its standing entries; the assistant caps it.
	StandingBytes *int64 `json:"standing_bytes"`
}

// memoryEntryWithoutTriple is a fresh defined type so it carries no methods;
// the outer struct's raw where/who/when fields shadow the typed ones.
type memoryEntryWithoutTriple wire.MemoryEntry

type memoryEntryJSON struct {
	memoryEntryWithoutTriple
	Where json.RawMessage `json:"where"`
	Who   json.RawMessage `json:"who"`
	When  json.RawMessage `json:"when"`
}

// DecodePage decodes one memory.entries page within most bytes and validates its
// schema fields. Optional applicability blocks with wrong JSON types are nulled
// and aggregated into drops (when non-nil) so the rest of the entry survives.
func DecodePage(raw json.RawMessage, most int, drops *map[string]int) (wire.MemoryEntriesResult, error) {
	return DecodePageFiltered(raw, most, drops, nil)
}

// DecodePageFiltered applies an optional negotiated grant before decoding
// applicability dimensions. Legacy pages have no additional grant fields.
func DecodePageFiltered(raw json.RawMessage, most int, drops *map[string]int, allow func(json.RawMessage, *wire.MemoryEntry) bool) (wire.MemoryEntriesResult, error) {
	if len(raw) > most {
		return wire.MemoryEntriesResult{}, fmt.Errorf("an answer of %d bytes, over %d", len(raw), most)
	}
	var shape memoryPageShape
	if err := json.Unmarshal(raw, &shape); err != nil {
		return wire.MemoryEntriesResult{}, errors.New("an answer that is not a page")
	}
	switch {
	case shape.Entries == nil:
		return wire.MemoryEntriesResult{}, errors.New("a page without its entries")
	case shape.Tagged == nil || shape.HasMore == nil:
		return wire.MemoryEntriesResult{}, errors.New("a page without tagged or has_more")
	case len(*shape.Entries) > PageEntriesMost:
		return wire.MemoryEntriesResult{}, fmt.Errorf("a page of %d entries, over %d", len(*shape.Entries), PageEntriesMost)
	case shape.After != nil && utf8.RuneCountInString(*shape.After) > AfterMost:
		return wire.MemoryEntriesResult{}, fmt.Errorf("a cursor over %d characters", AfterMost)
	case shape.StandingBytes != nil && *shape.StandingBytes < 0:
		return wire.MemoryEntriesResult{}, errors.New("a negative standing_bytes")
	}
	page := wire.MemoryEntriesResult{Tagged: *shape.Tagged, HasMore: *shape.HasMore, Entries: make([]wire.MemoryEntry, 0, len(*shape.Entries))}
	if shape.After != nil {
		page.After = *shape.After
	}
	if shape.StandingBytes != nil {
		// Past any budget the assistant allows: kept at its cap there (memoryExtensionStandingMost), never wrapped.
		page.StandingBytes = int(min(*shape.StandingBytes, 1<<30))
	}
	for _, e := range *shape.Entries {
		var rawEntry memoryEntryJSON
		if json.Unmarshal(e, &rawEntry) != nil {
			continue
		}
		w := wire.MemoryEntry(rawEntry.memoryEntryWithoutTriple)
		if allow != nil && !allow(e, &w) {
			continue
		}
		decodeMemoryDimension(rawEntry.Where, &w.Where, drops, "where")
		decodeMemoryDimension(rawEntry.Who, &w.Who, drops, "who")
		decodeMemoryWhen(rawEntry.When, &w.When, drops)
		page.Entries = append(page.Entries, w)
	}
	return page, nil
}

// decodeMemoryDimension decodes one optional block on its own. A wrong JSON
// type nulls only that dimension and counts it; the rest of the entry survives.
func decodeMemoryDimension[T any](raw json.RawMessage, dst **T, drops *map[string]int, dimension string) {
	if len(raw) == 0 {
		return
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		*dst = nil
		memoryDimensionDrop(drops, dimension, "json_type")
	}
}

func decodeMemoryWhen(raw json.RawMessage, dst **wire.MemoryWhen, drops *map[string]int) {
	if len(raw) == 0 {
		return
	}
	if err := json.Unmarshal(raw, dst); err == nil {
		return
	}
	*dst = todoClosedWhen(raw)
	memoryDimensionDrop(drops, "when", "json_type")
}

func todoClosedWhen(raw json.RawMessage) *wire.MemoryWhen {
	var shape struct {
		End *struct {
			Event json.RawMessage `json:"event"`
		} `json:"end"`
	}
	if json.Unmarshal(raw, &shape) != nil || shape.End == nil {
		return nil
	}
	var event string
	if json.Unmarshal(shape.End.Event, &event) != nil || event != "todo_closed" {
		return nil
	}
	return &wire.MemoryWhen{End: &wire.MemoryWhenEnd{Event: event}}
}

func memoryDimensionDrop(drops *map[string]int, dimension, reason string) {
	if drops == nil {
		return
	}
	if *drops == nil {
		*drops = map[string]int{}
	}
	(*drops)[dimension+"/"+reason]++
}

// FormatDropsSummary renders sorted "dimension/reason=count" pairs for one log
// line. It contains no entry ids or text.
func FormatDropsSummary(drops map[string]int) string {
	keys := make([]string, 0, len(drops))
	for key := range drops {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", key, drops[key]))
	}
	return strings.Join(parts, " ")
}
