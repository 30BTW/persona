package sessionspatch

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ResetArchived requests a new archive after a Hub handshake, even when a
// machine published its primary list before FleetUp.
func (h *History) ResetArchived() { h.archived = nil }

// ForgetArchived drops one machine's archived baseline so the next publication
// sends a complete EventFleetArchived snapshot.
func (h *History) ForgetArchived(machine string) { delete(h.archived, machine) }

// archivedSentKey tracks the fast-path inputs to tellArchived so unchanged
// node+archive inputs skip building rows and attaching views altogether.
type archivedSentKey struct {
	of         *map[string]archiveread.Record
	listed     string
	hidden     string
	incomplete bool
	n          int
	sum        [sha256.Size]byte
}

// archivedSent tracks what was last sent for a machine's archived rows, plus
// the per-row SHA-256 baseline when incremental fleet.archived_patch is active.
type archivedSent struct {
	key     archivedSentKey
	patched bool
	patches int
	rows    map[string][sha256.Size]byte
}

// TellArchived tells the hub machine's archived rows (fleet.archived) when they are not what it was told last, the reviewers in hide left out as from the list. sentMu is held.
func (h *History) TellArchived(machine string, part archiveread.Part, hide map[[2]string]bool, attach func(string, []proto.Session), tell func(string, any) error) bool {
	return h.tellArchived(machine, part, hide, false, false, attach, tell)
}

// TellArchivedPatch sends machine's archived rows using incremental
// EventFleetArchivedPatch diffs when patch is true and a complete baseline has
// already been established, falling back to full EventFleetArchived otherwise.
func (h *History) TellArchivedPatch(machine string, part archiveread.Part, hide map[[2]string]bool, patch bool, attach func(string, []proto.Session), tell func(string, any) error) bool {
	return h.tellArchived(machine, part, hide, false, patch, attach, tell)
}

func (h *History) tellArchived(machine string, part archiveread.Part, hide map[[2]string]bool, incomplete, allowPatch bool, attach func(string, []proto.Session), tell func(string, any) error) bool {
	hidden, withheld := []string(nil), []wireids.SessionID{}
	for k := range hide {
		if k[0] == machine {
			hidden = append(hidden, k[1])
		}
	}
	sort.Strings(hidden)
	for _, id := range hidden {
		withheld = append(withheld, wireids.SessionID(id))
	}
	rows := make([]proto.Session, 0, len(part.Rows))
	for _, r := range part.Rows {
		if !hide[[2]string{machine, r.SessionID}] {
			rows = append(rows, r)
		}
	}
	b, _ := json.Marshal(rows)
	key := archivedSentKey{of: part.Of, listed: part.Listed, hidden: strings.Join(hidden, "\n"), incomplete: incomplete, n: len(b), sum: sha256.Sum256(b)}
	canPatch := allowPatch && !incomplete
	last, hadLast := h.archived[machine]
	if hadLast && last.key == key && (!canPatch || last.patched) {
		return true
	}
	rows = slices.Grow(rows, len(part.Keys))
	release := part.Read()
	for _, key := range part.Keys {
		if r := archiveread.Row(part.Records[key]); !hide[[2]string{machine, r.SessionID}] {
			rows = append(rows, r)
		}
	}
	release()
	if h.archived == nil {
		h.archived = map[string]archivedSent{}
	}
	attach(machine, rows)
	var rowDigests map[string][sha256.Size]byte
	var digestsOK bool
	if canPatch {
		rowDigests, digestsOK = digestArchivedRows(rows)
	}
	if canPatch && digestsOK && hadLast && last.patched {
		upsert, remove := diffArchivedRows(rows, rowDigests, last.rows)
		same := last.key.hidden == key.hidden
		if len(upsert) == 0 && len(remove) == 0 && same {
			last.key = key
			h.archived[machine] = last
			return true
		}
		told := &withheld
		if same {
			told = nil
		}
		base := last.patches
		if err := tell(assistantwire.EventFleetArchivedPatch, assistantwire.FleetArchivedPatch{
			MachineID: wireids.MachineID(machine),
			Base:      &base,
			Upsert:    upsert,
			Remove:    remove,
			Withheld:  told,
		}); err != nil {
			delete(h.archived, machine)
			return false
		}
		h.archived[machine] = archivedSent{
			key:     key,
			patched: true,
			patches: last.patches + 1,
			rows:    rowDigests,
		}
		return true
	}
	if err := tell(assistantwire.EventFleetArchived, assistantwire.FleetArchived{
		MachineID:  wireids.MachineID(machine),
		Sessions:   rows,
		Incomplete: incomplete,
		Withheld:   &withheld,
	}); err != nil {
		delete(h.archived, machine)
		return false
	}
	next := archivedSent{key: key}
	if canPatch && digestsOK {
		next.patched = true
		next.rows = rowDigests
	}
	h.archived[machine] = next
	return true
}

func digestArchivedRows(rows []proto.Session) (map[string][sha256.Size]byte, bool) {
	digests := make(map[string][sha256.Size]byte, len(rows))
	for i := range rows {
		id := rows[i].SessionID
		if id == "" {
			return nil, false
		}
		if _, dup := digests[id]; dup {
			return nil, false
		}
		raw, err := json.Marshal(&rows[i])
		if err != nil {
			return nil, false
		}
		digests[id] = sha256.Sum256(raw)
	}
	return digests, true
}

func diffArchivedRows(rows []proto.Session, next, prev map[string][sha256.Size]byte) (upsert []proto.Session, remove []wireids.SessionID) {
	for i := range rows {
		id := rows[i].SessionID
		if oldSum, existed := prev[id]; !existed || oldSum != next[id] {
			upsert = append(upsert, rows[i])
		}
	}
	for id := range prev {
		if _, exists := next[id]; !exists {
			remove = append(remove, wireids.SessionID(id))
		}
	}
	slices.Sort(remove)
	return upsert, remove
}
