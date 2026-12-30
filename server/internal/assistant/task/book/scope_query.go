package book

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/identity"
)

// KnownRow reports whether id exists.
func KnownRow(rows map[string]*Todo, id string) bool {
	return rows[id] != nil
}

// SpaceHolder returns the todo holding a space key.
func SpaceHolder(spaces map[string]string, key string) string {
	return spaces[key]
}

// SpaceLinkSessions returns agent session ids linked through a space key.
func SpaceLinkSessions(rows map[string]*Todo, id, machine, key string) []string {
	row := rows[id]
	if row == nil {
		return nil
	}
	var out []string
	for _, agent := range row.Agents {
		if agent.Source == "space" && agent.Via == key && agent.MachineID == machine && identity.InSpace(agent.Cwd) {
			out = append(out, agent.SessionID)
		}
	}
	return out
}

// BlockerPRFact is one observation of the pull request a blocker waits for; the zero value is none.
type BlockerPRFact struct {
	url, state string
	checkedAt  time.Time
}

// NewBlockerPRFact is what was seen of the pull request at url at checkedAt.
func NewBlockerPRFact(url, state string, checkedAt time.Time) BlockerPRFact {
	return BlockerPRFact{url: url, state: state, checkedAt: checkedAt}
}

func (f BlockerPRFact) State() string        { return f.state }
func (f BlockerPRFact) CheckedAt() time.Time { return f.checkedAt }
func (f BlockerPRFact) Known() bool          { return f.url != "" }

func (f BlockerPRFact) IsMerged() bool {
	return strings.EqualFold(strings.TrimSpace(f.state), "merged")
}

// At is the same observation filed under url.
func (f BlockerPRFact) At(url string) BlockerPRFact {
	f.url = url
	return f
}

// WithoutState keeps only when the pull request was seen, a watermark against older observations.
func (f BlockerPRFact) WithoutState() BlockerPRFact {
	f.state = ""
	return f
}

// Supersedes reports whether f replaces previous: a merge is final, otherwise the later one does. If two sources give
// different states at the same instant, waiting is preferred.
func (f BlockerPRFact) Supersedes(previous BlockerPRFact) bool {
	if f.IsMerged() != previous.IsMerged() {
		return f.IsMerged()
	}
	if !previous.Known() || f.checkedAt.After(previous.checkedAt) {
		return true
	}
	return f.checkedAt.Equal(previous.checkedAt) &&
		strings.EqualFold(previous.state, "closed") && !strings.EqualFold(f.state, "closed")
}

// BlockerKey normalizes a PR reference for fact de-duplication.
func BlockerKey(ref string) string {
	return strings.ToLower(gates.NormalizePRRef(ref))
}

// LocalBlockerFacts returns the preferred local PR observation per normalized key.
func LocalBlockerFacts(rows map[string]*Todo) map[string]BlockerPRFact {
	out := map[string]BlockerPRFact{}
	for _, row := range rows {
		if row == nil {
			continue
		}
		keep := func(status stages.TodoPRStatus) {
			key := BlockerKey(status.URL)
			if key == "" {
				return
			}
			if fact := NewBlockerPRFact(status.URL, status.State, status.CheckedAt); fact.Supersedes(out[key]) {
				out[key] = fact
			}
		}
		if row.PRStatus != nil {
			keep(*row.PRStatus)
		}
		for _, status := range row.OtherPRs {
			keep(status)
		}
	}
	return out
}

// PieceRefs collects the to-dos an edit of id's part_of and after names or could name in an error: the new parent and
// its own parent, id's pieces, and the prerequisites.
func PieceRefs(rows map[string]*Todo, id string, partOf *string, after *[]string) []string {
	var refs []string
	add := func(ref string) {
		if ref != "" && ref != id && !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	if partOf != nil {
		if parent := strings.TrimSpace(*partOf); parent != "" {
			add(parent)
			if root := rows[parent]; root != nil {
				add(root.PartOf)
			}
			if id != "" {
				for _, row := range rows {
					if row != nil && row.PartOf == id {
						add(row.ID)
					}
				}
			}
		}
	}
	if after != nil {
		for _, ref := range cleanIDs(*after) {
			add(ref)
		}
	}
	return refs
}

// EvidenceSteps returns part-of steps for evidence traversal.
func EvidenceSteps(rows map[string]*Todo, gone map[string]Todo) map[string][]string {
	return fleetinventory.Steps(rows, gone, func(row *Todo) string { return row.PartOf },
		func(row Todo) string { return row.PartOf })
}

// Evidence runs the shared evidence graph while the caller holds the book lock.
func Evidence[T, L any](ids []string, rows map[string]*Todo, extra, copied map[string]Todo,
	steps map[string][]string, of map[string]string, on map[string]map[string]L, refs map[string][]string,
	evidence func(*Todo) *T, merge func(*T, *Todo), include func(*T, []string)) (map[string]*T, func(string, func(string))) {
	return records.Evidence(ids, rows, extra, copied, steps, of, on, refs, evidence, merge, include)
}

// MembershipIndex is a todo id membership index.
type MembershipIndex map[string]map[string]struct{}

// SupersededRelatedGroups returns each failed-start candidate followed by its related rows.
func SupersededRelatedGroups(rows map[string]*Todo, byWork, closedBy map[string]map[string]struct{}, candidates []Todo) [][]Todo {
	var out [][]Todo
	for _, candidate := range candidates {
		if candidate.StartError == "" || candidate.Cancelled() {
			continue
		}
		group := []Todo{CopyTodo(&candidate)}
		visitRelated(rows, byWork, closedBy, &candidate, func(row *Todo) { group = append(group, CopyTodo(row)) })
		out = append(out, group)
	}
	return out
}

// visitRelated visits the rows that share row's work identity, and for a closed one also those it is related to by
// plan. row itself need not be among rows: a closed one can come from history.
func visitRelated(rows map[string]*Todo, byWork, closedBy map[string]map[string]struct{}, row *Todo, visit func(*Todo)) {
	added := map[string]bool{row.ID: true}
	records.Related(rows, byWork, row.ID, row, func(r *Todo) []string {
		return projection.WorkIdentityKeys(projection.Facts{Title: r.Title, PRURL: r.PRURL})
	}, added, visit)
	if row.DoneAt != nil {
		records.Related(rows, closedBy, row.ID, row, func(r *Todo) []string {
			return projection.RelatedKeys(projection.Facts{Title: r.Title, PlanID: r.PlanID, PRURL: r.PRURL})
		}, added, visit)
	}
}
