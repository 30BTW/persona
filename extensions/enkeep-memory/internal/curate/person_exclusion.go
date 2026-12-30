package curate

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

const legacyPersonExclusionNeeds = "kb.update people status=ignored"
const personExclusionDetail = "Exclude this contact from scoring and the Focus Roster. You can undo the exclusion."

func exclusionPersonID(target string) (string, bool) {
	id, ok := strings.CutPrefix(target, "people/")
	return id, ok && id != "" && !strings.ContainsAny(id, "/\\") && strings.TrimSpace(id) == id
}

// releasePersonExclusions replaces the old Hub action with a local one when the
// weekly health check can still find the person. A read from the KB never applies it.
func (c *Curator) releasePersonExclusions(rows []wire.KBEntry) {
	names := make(map[string]string, len(rows))
	for _, p := range rows {
		names["people/"+p.ID] = people.CanonicalName(p.Name)
	}
	for i, p := range c.St.S.Proposals {
		if p.Kind != "not_a_person" || p.Status != "blocked" || p.Needs != legacyPersonExclusionNeeds {
			continue
		}
		name := names[p.Target]
		if _, ok := exclusionPersonID(p.Target); !ok || name == "" {
			continue
		}
		p = c.St.MutateProposals()[i]
		p.Change, _ = json.Marshal(Change{ContactName: name})
		p.Status, p.Needs, p.Shown = "pending", "", ""
		p.Risk = ProposalKinds[p.Kind].Risk
		p.Title, p.Detail = name, personExclusionDetail
		p.LastEvidenceAt = max(p.LastEvidenceAt, c.today())
	}
}

func (c *Curator) applyPersonExclusion(p *store.Proposal, ch Change, run string) error {
	pid, ok := exclusionPersonID(p.Target)
	name := people.CanonicalName(ch.ContactName)
	if !ok || name == "" || ch.Update != nil {
		return errors.New("Invalid Focus Roster exclusion.")
	}
	who := speaker.PersonRef(pid)
	contacts := c.St.MutateContacts()
	ct := contacts[who]
	if ct == nil {
		ct = &entry.Contact{Person: who, Name: name}
		contacts[who] = ct
	}
	if ct.FocusExclusion != "" {
		return errors.New("This contact already has a reviewed exclusion.")
	}
	s := c.St.S
	s.NextApplied++
	a := &store.Applied{ID: fmt.Sprintf("A-%04d", s.NextApplied), Proposal: p.ID, Run: run,
		At: c.now().UTC().Format(time.RFC3339), Kind: p.Kind, Entity: p.Target}
	s.Applied = append(s.Applied, a)
	ct.FocusExclusion, p.ApplyLog = a.ID, a.ID
	return nil
}
