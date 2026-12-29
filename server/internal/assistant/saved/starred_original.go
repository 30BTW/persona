package saved

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// An older user input may be saved under <position>#<block>. The numbers alone prove nothing after
// a rewrite. Ask the original node for that exact block and require its explicit alias and original time.
func formerInput(in StarInput) bool {
	return NumericInput(in) && in.InputGeneration == "" && in.WrittenAt != nil && !in.WrittenAt.IsZero() &&
		(in.Seq == 0 || strings.HasPrefix(in.Item, strconv.Itoa(in.Seq)+"#"))
}

// NumericInput identifies user saves whose physical address can be reused.
func NumericInput(in StarInput) bool {
	if in.Conversation != "agent" || in.Role != "user" || in.SourceFingerprint != "" {
		return false
	}
	place, block, ok := strings.Cut(in.Item, "#")
	if !ok {
		return false
	}
	seq, err := strconv.Atoi(place)
	_, blockErr := strconv.ParseUint(block, 10, 32)
	return err == nil && seq > 0 && strconv.Itoa(seq) == place && blockErr == nil
}

func (b *starBook) resolve(ctx context.Context, in StarInput) (string, int) {
	if b.h.original == nil || !formerInput(in) || ctx.Err() != nil {
		return "", 0
	}
	item, err := b.h.original(ctx, in.StarSource)
	if err != nil || item.Role != in.Role || item.Kind != proto.KindText || string(item.PreviousID) != in.Item ||
		!strings.HasPrefix(in.Item, strconv.Itoa(item.Seq)+"#") || item.ID == in.Item || !validStarID(item.ID) ||
		item.Seq <= 0 || item.Seq > proto.MaxNavigationSeq || !item.TS.Equal(*in.WrittenAt) {
		return "", 0
	}
	return item.ID, item.Seq
}

// An add or Undo may be the first access after upgrading. Resolve in either direction before the
// compare-and-swap, so a duplicate add can keep the original snapshot even without a preceding index read.
func (b *starBook) resolveAdd(ctx context.Context, in *StarInput) string {
	if b.h.original == nil || in.InputGeneration != "" || in.Role != "user" || in.Conversation != "agent" || in.WrittenAt == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if formerInput(*in) {
		if id, seq := b.resolve(ctx, *in); id != "" {
			previous := in.Item
			in.Item, in.Seq = id, seq
			return previous
		}
		return ""
	}
	st, ok := b.h.Store().(revisionedSettings)
	if !ok {
		return ""
	}
	doc, err := loadStars(ctx, st)
	if err != nil {
		return ""
	}
	for _, star := range doc.Stars {
		if star.Machine == in.Machine && star.Session == in.Session && star.WrittenAt != nil && star.WrittenAt.Equal(*in.WrittenAt) {
			if id, _ := b.resolve(ctx, star.StarInput); id == in.Item {
				return star.Item
			}
		}
	}
	return ""
}

// Resolve only the requested scope, outside the settings lock. Unreachable originals keep their snapshot.
// A successful binding survives later moves and restarts. Only the address changes, never the snapshot or star ID.
func (b *starBook) relink(ctx context.Context, doc *starCollection, machine, session string, write bool) {
	if b.h.original == nil {
		return
	}
	reads, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var linked map[string]Star
	for i, star := range doc.Stars {
		if machine != "" && (star.Machine != machine || star.Session != session) {
			continue
		}
		if id, seq := b.resolve(reads, star.StarInput); id != "" {
			// The user may already have starred both versions before this upgrade. Preserve both
			// snapshots and keep their distinct removal handles in the compact client index.
			canonical := star.StarSource
			canonical.Item = id
			if doc.hasSource(canonical) {
				continue
			}
			if linked == nil {
				linked = make(map[string]Star)
			}
			star.PreviousID, star.Item, star.Seq = star.Item, id, seq
			linked[star.ID] = star
			doc.Stars[i] = star
		}
	}
	if !write || len(linked) == 0 {
		return
	}
	// A concurrent remove wins. Recheck the saved address and time on every compare-and-swap retry.
	_ = b.change(ctx, func(latest *starCollection) (bool, error) {
		changed := false
		for i, star := range latest.Stars {
			if next, ok := linked[star.ID]; ok && previousSource(next, star.StarInput) &&
				!latest.hasSource(next.StarSource) {
				latest.Stars[i].PreviousID, latest.Stars[i].Item, latest.Stars[i].Seq = star.Item, next.Item, next.Seq
				changed = true
			}
		}
		*doc = *latest
		return changed, nil
	})
}

func (doc starCollection) hasSource(source StarSource) bool {
	return slices.ContainsFunc(doc.Stars, func(s Star) bool { return s.StarSource == source })
}

func previousSource(star Star, in StarInput) bool {
	return star.PreviousID != "" && formerInput(in) && star.PreviousID == in.Item && star.Machine == in.Machine && star.Session == in.Session &&
		star.Conversation == in.Conversation && star.Role == in.Role && star.WrittenAt != nil && in.WrittenAt != nil && star.WrittenAt.Equal(*in.WrittenAt)
}
