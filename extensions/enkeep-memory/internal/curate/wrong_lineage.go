package curate

import (
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func (c *Curator) faultInWrongLineages(specs []entry.LineageTombstone) error {
	ids := map[string]bool{}
	if err := c.St.S.StreamColdEntries(false, func(e *entry.Entry) error {
		if store.IsEntrySuppressedByTombstones(e, e.ID, specs) {
			ids[e.ID] = true
		}
		return nil
	}); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := c.St.FaultInBatch(ids)
	return err
}

func (c *Curator) retireWrongLineages(specs []entry.LineageTombstone, v entry.Verdict) error {
	if err := c.faultInWrongLineages(specs); err != nil {
		return err
	}
	s := c.St.S
	for _, ts := range specs {
		ts.MarkedAt, ts.MarkedBy, ts.Reason = v.At, v.By, v.Note
		s.RememberWrongLineage(ts)
	}
	for _, id := range sortedKeys(s.Entries) {
		e := s.Entries[id]
		if e == nil || (markedWrong(e) && e.Status == entry.Retired) || !store.IsEntrySuppressedByTombstones(e, id, specs) {
			continue
		}
		e = c.mutateEntry(id)
		if e.MarkWrong(v) {
			c.commitFullAt(entry.EvUser, e, "", ActWrong+" by "+v.By, "", v.At)
		}
	}
	return nil
}

// Older builds persisted the wrong verdict without retiring its entry. Marked
// entries stay hot, so their lineages can be recovered during a normal pass.
func (c *Curator) retireLegacyWrongLineages() error {
	var specs []entry.LineageTombstone
	for _, id := range sortedKeys(c.St.S.Entries) {
		if e := c.St.S.Entries[id]; e != nil && e.Status != entry.Retired && markedWrong(e) {
			specs = append(specs, store.WrongLineageForEntry(e))
		}
	}
	if len(specs) == 0 {
		return nil
	}
	return c.retireWrongLineages(specs, entry.Verdict{Mark: ActWrong, At: c.stamp(), By: "assistant", Note: "matches an earlier correction"})
}

func (c *Curator) restoreWrongLineages(specs []entry.LineageTombstone, v entry.Verdict) error {
	s := c.St.S
	probe := *s
	var removed []entry.LineageTombstone
	for _, ts := range specs {
		removed = append(removed, probe.ClearWrongLineages(ts)...)
	}
	if len(removed) == 0 {
		return nil
	}
	if err := c.faultInWrongLineages(removed); err != nil {
		return err
	}
	s.WrongLineages = probe.WrongLineages
	for _, id := range sortedKeys(s.Entries) {
		e := s.Entries[id]
		if e == nil || !store.IsEntrySuppressedByTombstones(e, id, removed) ||
			store.IsEntrySuppressedByTombstones(e, id, s.WrongLineages) {
			continue
		}
		e = c.mutateEntry(id)
		if e.RestoreWrong(v) {
			c.commitFullAt(entry.EvUser, e, "", ActRestore+" by "+v.By, "", v.At)
		}
	}
	return nil
}
