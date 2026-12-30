package convpins

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// groupedPinOrigin records that a conversation entered a custom sidebar group straight from Pinned,
// together with its machine ID and the ordered pinned neighbor snapshots around it when it left Pinned.
// Keeping both Before and After lists lets Ungroup place single or multiple restored chats near their
// earlier slot even when intermediate neighbors were also moved or unpinned, falling back to index 0.
type groupedPinOrigin struct {
	ConversationID wireids.ConversationID `json:"conversation_id"`
	MachineID      wireids.MachineID      `json:"machine_id"`
	Before         []string               `json:"before,omitempty"`
	After          []string               `json:"after,omitempty"`
}

func normalizeGroupedPinOrigins(items []groupedPinOrigin, main, background string, valid func(string) bool) []groupedPinOrigin {
	if len(items) == 0 {
		return nil
	}
	excluded := map[string]bool{main: true, background: true}
	var out []groupedPinOrigin
	for _, it := range items {
		id := strings.TrimSpace(string(it.ConversationID))
		machine := strings.TrimSpace(string(it.MachineID))
		if excluded[id] || !valid(id) || machine == "" {
			continue
		}
		excluded[id] = true
		out = append(out, groupedPinOrigin{
			ConversationID: wireids.ConversationID(id),
			MachineID:      wireids.MachineID(machine),
			Before:         compactOriginAnchors(it.Before, id),
			After:          compactOriginAnchors(it.After, id),
		})
	}
	return out
}

// maxOriginAnchors bounds the number of predecessor/successor IDs persisted per grouped-pin origin
// so profile JSON stays compact even when many pinned chats are grouped at once.
const maxOriginAnchors = 16

func compactOriginAnchors(ids []string, self string) []string {
	if len(ids) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(ids), maxOriginAnchors))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" || id == self || slices.Contains(out, id) {
			continue
		}
		out = append(out, id)
		if len(out) == maxOriginAnchors {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// DropForGroup removes id from Pinned when it enters a custom sidebar group and records its
// Pinned origin (machine ID and surrounding Pinned neighbors) so Ungroup can restore it.
// For dropping several chats in one batch against the same pre-batch Pinned order, use DropForGroups.
func (s *Settings) DropForGroup(id string) bool {
	return s.DropForGroupFrom(id, s.v.PinnedConversations)
}

// DropForGroupFrom drops id from Pinned while capturing its Before/After anchors from snapshot
// (or from the current Pinned list if id is not found in snapshot).
func (s *Settings) DropForGroupFrom(id string, snapshot []assistantwire.ConversationPin) bool {
	curIdx := slices.IndexFunc(s.v.PinnedConversations, func(pin assistantwire.ConversationPin) bool {
		return string(pin.ConversationID) == id
	})
	if curIdx < 0 {
		return false
	}
	pin := s.v.PinnedConversations[curIdx]
	refList := snapshot
	refIdx := slices.IndexFunc(refList, func(p assistantwire.ConversationPin) bool {
		return string(p.ConversationID) == id
	})
	if refIdx < 0 {
		refList = s.v.PinnedConversations
		refIdx = curIdx
	}
	before := make([]string, 0, refIdx)
	for i := refIdx - 1; i >= 0; i-- {
		before = append(before, string(refList[i].ConversationID))
	}
	after := make([]string, 0, len(refList)-refIdx-1)
	for i := refIdx + 1; i < len(refList); i++ {
		after = append(after, string(refList[i].ConversationID))
	}
	origin := groupedPinOrigin{
		ConversationID: pin.ConversationID,
		MachineID:      pin.MachineID,
		Before:         compactOriginAnchors(before, id),
		After:          compactOriginAnchors(after, id),
	}
	nextOrigins := slices.DeleteFunc(slices.Clone(s.v.GroupedPinOrigins), func(it groupedPinOrigin) bool {
		return string(it.ConversationID) == id
	})
	s.v.GroupedPinOrigins = append(nextOrigins, origin)
	s.v.PinnedConversations = slices.Delete(slices.Clone(s.v.PinnedConversations), curIdx, curIdx+1)
	return true
}

// DropForGroups removes each currently pinned id in ids from Pinned in one batch, capturing
// every dropped chat's Before/After neighbor anchors against the pre-batch Pinned order so
// batch group creation / shared-tag absorption preserves exact relative order on Ungroup.
func (s *Settings) DropForGroups(ids []string) []string {
	if len(ids) == 0 || len(s.v.PinnedConversations) == 0 {
		return nil
	}
	snapshot := slices.Clone(s.v.PinnedConversations)
	var dropped []string
	for _, id := range ids {
		if s.DropForGroupFrom(id, snapshot) {
			dropped = append(dropped, id)
		}
	}
	return dropped
}

// HasGroupPinOrigin reports whether id has a stored Pinned-origin record for Ungroup restoration.
func (s Settings) HasGroupPinOrigin(id string) bool {
	return id != "" && slices.ContainsFunc(s.v.GroupedPinOrigins, func(it groupedPinOrigin) bool {
		return string(it.ConversationID) == id
	})
}

// NewOriginRestoreChecker caches archive and deletion evidence across one SyncResidentSeats batch so
// Ungroup never restores a pin for an archived or deleted conversation while still allowing offline chats
// to return to Pinned. When readGuarded is provided, the read archive/deletion revisions are fenced in
// the same multi-key CAS transaction.
func NewOriginRestoreChecker(
	ctx context.Context,
	store platform.Store,
	readGuarded func(context.Context, string, any) error,
	sameMachine func(string, string) bool,
) func(Settings, string) (bool, error) {
	var facts evidence
	var loaded bool
	return func(s Settings, id string) (bool, error) {
		idx := slices.IndexFunc(s.v.GroupedPinOrigins, func(it groupedPinOrigin) bool {
			return string(it.ConversationID) == id
		})
		if idx < 0 {
			return false, nil
		}
		machine := string(s.v.GroupedPinOrigins[idx].MachineID)
		if machine == "" {
			return false, nil
		}
		if !loaded {
			reader := readGuarded
			if reader == nil {
				if store == nil {
					return false, ErrUnavailable
				}
				reader = func(ctx context.Context, key string, out any) error {
					_, err := store.Setting(ctx, key, out)
					return err
				}
			}
			var err error
			facts, err = readEvidence(ctx, reader, sameMachine)
			if err != nil {
				return false, err
			}
			loaded = true
		}
		return facts.check(machine, id) == nil, nil
	}
}

// DropGroupPinOrigin clears any stored Pinned-origin record for id and reports whether one was removed.
func (s *Settings) DropGroupPinOrigin(id string) bool {
	match := func(it groupedPinOrigin) bool { return string(it.ConversationID) == id }
	if !slices.ContainsFunc(s.v.GroupedPinOrigins, match) {
		return false
	}
	next := slices.DeleteFunc(slices.Clone(s.v.GroupedPinOrigins), match)
	if len(next) == 0 {
		next = nil
	}
	s.v.GroupedPinOrigins = next
	return true
}

// ClearGroupPinOrigins removes all stored Pinned-origin records (used when stripping internal fields for API views).
func (s *Settings) ClearGroupPinOrigins() {
	s.v.GroupedPinOrigins = nil
}

// RestoreFromGroup restores eligible conversations that left a removed sidebar group (Ungroup)
// back into PinnedConversations near their earlier positions (or to the front when no anchor remains)
// and clears their Pinned-origin records. Like convpins.Migrate, restoration never blocks Ungroup at
// the manual Limit of 100 (new manual pins remain capped at Limit). It returns the restored IDs.
func (s *Settings) RestoreFromGroup(ids []string) []string {
	if len(ids) == 0 || len(s.v.GroupedPinOrigins) == 0 {
		return nil
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" {
			wanted[id] = true
		}
	}
	var toRestore []groupedPinOrigin
	var remaining []groupedPinOrigin
	for _, it := range s.v.GroupedPinOrigins {
		id := string(it.ConversationID)
		if wanted[id] {
			toRestore = append(toRestore, it)
		} else {
			remaining = append(remaining, it)
		}
	}
	if len(toRestore) == 0 {
		return nil
	}
	s.v.GroupedPinOrigins = remaining
	if len(s.v.GroupedPinOrigins) == 0 {
		s.v.GroupedPinOrigins = nil
	}

	// Build a single merged order across the surviving pins and the restoring batch, enforcing:
	// 1. Existing PinnedConversations keep their current order intact.
	// 2. Pairwise original ordering constraints among restoring items (direct Before/After plus shared-anchor
	//    indirect edges) hold even for interleaved sequential moves (e.g. [A,B,C,D] moving C, B, D -> [A,B,C,D])
	//    and asymmetric anchor survival (e.g. B anchored after A while C only appeared in B.After).
	// 3. Restoring items with no surviving anchor fall back to the front (ahead of surviving pins)
	//    in their original relative order; anchored items sit right after their nearest surviving
	//    predecessor or right before their nearest surviving successor.
	pins := slices.Clone(s.v.PinnedConversations)
	var eligible []groupedPinOrigin
	for _, it := range toRestore {
		id := string(it.ConversationID)
		if id == "" || string(it.MachineID) == "" || HasPin(pins, id) {
			continue
		}
		eligible = append(eligible, it)
	}
	if len(eligible) == 0 {
		return nil
	}
	ordered, edges := orderOriginsForRestore(eligible)
	restored := make([]string, 0, len(ordered))

	survivingPos := make(map[string]int, len(pins))
	for i, p := range pins {
		survivingPos[string(p.ConversationID)] = i
	}
	type restorePlacement struct {
		origin   groupedPinOrigin
		slot     int // target slot index in [0..len(pins)]: insert before surviving pins[slot]
		anchored bool
	}
	placements := make([]restorePlacement, len(ordered))
	for i, it := range ordered {
		slot, anchored := survivingSlotForOrigin(survivingPos, it)
		placements[i] = restorePlacement{origin: it, slot: slot, anchored: anchored}
	}

	// Propagate surviving-pin anchors along the unified directed ordering graph (both forward u -> v
	// and backward v -> u when one side lost its direct anchor), preferring predecessors first.
	for pass := 0; pass < len(placements); pass++ {
		changed := false
		for u, vs := range edges {
			if !placements[u].anchored {
				continue
			}
			for _, v := range vs {
				if !placements[v].anchored {
					placements[v].slot = placements[u].slot
					placements[v].anchored = true
					changed = true
				}
			}
		}
		for u, vs := range edges {
			if placements[u].anchored {
				continue
			}
			for _, v := range vs {
				if placements[v].anchored {
					placements[u].slot = placements[v].slot
					placements[u].anchored = true
					changed = true
					break
				}
			}
		}
		if !changed {
			break
		}
	}

	// Enforce monotonic slots across all directed ordering edges (u -> v implies slot[u] <= slot[v]),
	// iterating until fixed point (bounded by len(placements)) so multi-hop and indirect chains converge.
	for pass := 0; pass < len(placements); pass++ {
		changed := false
		for u, vs := range edges {
			if !placements[u].anchored {
				continue
			}
			for _, v := range vs {
				if placements[v].anchored && placements[v].slot < placements[u].slot {
					placements[v].slot = placements[u].slot
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}

	// Bucket placements by slot in [0..len(pins)]. Within each slot, placements are already sorted
	// in topological original Pinned order (`ordered`), so every item keeps exact relative order.
	buckets := make([][]groupedPinOrigin, len(pins)+1)
	for _, pl := range placements {
		slot := pl.slot
		if !pl.anchored {
			slot = 0
		}
		buckets[slot] = append(buckets[slot], pl.origin)
	}
	merged := make([]assistantwire.ConversationPin, 0, len(pins)+len(placements))
	for slot := 0; slot <= len(pins); slot++ {
		for _, it := range buckets[slot] {
			merged = append(merged, assistantwire.ConversationPin{
				ConversationID: it.ConversationID,
				MachineID:      it.MachineID,
			})
			restored = append(restored, string(it.ConversationID))
		}
		if slot < len(pins) {
			merged = append(merged, pins[slot])
		}
	}
	s.v.PinnedConversations = merged
	return restored
}

func survivingSlotForOrigin(survivingPos map[string]int, origin groupedPinOrigin) (int, bool) {
	// Prefer inserting right after the nearest surviving predecessor (closest-first).
	for _, prevID := range origin.Before {
		if idx, ok := survivingPos[prevID]; ok {
			return idx + 1, true
		}
	}
	// Otherwise insert right before the nearest surviving successor (closest-first).
	for _, nextID := range origin.After {
		if idx, ok := survivingPos[nextID]; ok {
			return idx, true
		}
	}
	return 0, false
}

// orderOriginsForRestore sorts a batch of restoring origins in top-to-bottom original Pinned order
// using their recorded Before/After neighbor snapshots (including indirect ordering through shared
// neighbors), preserving input order on ties or cycles. It also returns the directed adjacency list
// indexed by positions in the returned ordered slice (u -> v means ordered[u] preceded ordered[v]).
func orderOriginsForRestore(items []groupedPinOrigin) ([]groupedPinOrigin, [][]int) {
	n := len(items)
	if n <= 1 {
		return items, make([][]int, n)
	}
	indexByID := make(map[string]int, n)
	for i, it := range items {
		indexByID[string(it.ConversationID)] = i
	}
	// edge[u][v] means u was earlier (higher) in Pinned than v.
	adj := make([][]int, n)
	indeg := make([]int, n)
	hasEdge := make([][]bool, n)
	for i := range n {
		hasEdge[i] = make([]bool, n)
	}
	addEdge := func(u, v int) {
		if u == v || hasEdge[u][v] || hasEdge[v][u] {
			return
		}
		hasEdge[u][v] = true
		adj[u] = append(adj[u], v)
		indeg[v]++
	}
	// Direct edges: u appears in v.Before, or v appears in u.After.
	for i, it := range items {
		for _, prevID := range it.Before {
			if u, ok := indexByID[prevID]; ok {
				addEdge(u, i)
			}
		}
		for _, nextID := range it.After {
			if v, ok := indexByID[nextID]; ok {
				addEdge(i, v)
			}
		}
	}
	// Indirect edges via shared anchors: if item i has anchor X in After and item j has X in Before,
	// then i < X < j, so i must precede j even if i and j never directly saw each other in Before/After.
	for i := range n {
		for j := range n {
			if i == j || hasEdge[i][j] || hasEdge[j][i] {
				continue
			}
			for _, x := range items[i].After {
				if slices.Contains(items[j].Before, x) {
					addEdge(i, j)
					break
				}
			}
		}
	}
	used := make([]bool, n)
	out := make([]groupedPinOrigin, 0, n)
	oldToNew := make([]int, n)
	for len(out) < n {
		picked := -1
		for i := range n {
			if !used[i] && indeg[i] == 0 {
				picked = i
				break
			}
		}
		if picked < 0 {
			for i := range n {
				if !used[i] {
					picked = i
					break
				}
			}
		}
		used[picked] = true
		oldToNew[picked] = len(out)
		out = append(out, items[picked])
		for _, v := range adj[picked] {
			indeg[v]--
		}
	}
	// Remap directed edges to the output order, keeping only forward edges (u < v) so the returned
	// graph is strictly acyclic even if pathological historical edits introduced a cycle.
	orderedAdj := make([][]int, n)
	for u, vs := range adj {
		nu := oldToNew[u]
		for _, v := range vs {
			nv := oldToNew[v]
			if nu < nv {
				orderedAdj[nu] = append(orderedAdj[nu], nv)
			}
		}
	}
	return out, orderedAdj
}
