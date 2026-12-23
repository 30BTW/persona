package supervisequeue

import (
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Decision describes the current owner decision when a supervision digest is delivered.
type Decision struct {
	AskedAt time.Time
	Pending bool
	Posted  bool
	Held    bool
}

// NeedsMain matches the queued escalation to the same pending, cardless decision.
// Older relays have only a queue timestamp. A newer decision supersedes their snapshot.
func (d Decision) NeedsMain(askedAt, queuedAt time.Time, held bool) bool {
	if !d.Pending || d.Posted || d.Held != held {
		return false
	}
	if !askedAt.IsZero() {
		return d.AskedAt.Equal(askedAt)
	}
	return queuedAt.IsZero() || !d.AskedAt.After(queuedAt)
}

type heldAsk struct {
	ix       proto.Interaction
	step     int
	reminded bool
}

// HeldAsks collects live cards under the fleet lock for rendering after unlock.
type HeldAsks []heldAsk

func (list *HeldAsks) Add(ix proto.Interaction, step int, reminded, pending bool, now time.Time) {
	if pending && now.Before(ix.ExpiresAt) {
		*list = append(*list, heldAsk{ix, step, reminded})
	}
}

func (list HeldAsks) Render(machineName func(string) string, notice func(proto.Interaction) string) []prompts.SuperviseAsk {
	sort.Slice(list, func(i, j int) bool { return list[i].ix.CreatedAt.Before(list[j].ix.CreatedAt) })
	out := make([]prompts.SuperviseAsk, 0, len(list))
	for _, h := range list {
		machine, session := machineName(h.ix.MachineID), textfmt.Short(h.ix.SessionID)
		if h.ix.Agent == "codex" { // Native UUIDs may share a short prefix with their parent.
			machine, session = h.ix.MachineID, h.ix.SessionID
		}
		out = append(out, prompts.SuperviseAsk{ID: h.ix.ID, Kind: h.ix.Kind, Machine: machine, Session: session,
			Text: notice(h.ix), Raised: h.step > 0, Reminded: h.reminded})
	}
	return out
}
