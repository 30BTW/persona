package store

import (
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

// NeedsCorroboration applies the evidence floor before an inferred entry can become stable.
// Count and tally both count distinct (source unit, day) sightings, including trimmed evidence.
func (s *State) NeedsCorroboration(e *entry.Entry, sightings int) bool {
	switch e.Facet {
	case entry.Tools, entry.World, entry.People, entry.Persona:
	default:
		return false
	}
	if max(e.Count, sightings, e.Sessions) > 1 || (e.Grain == entry.Action && s.EntryActiveDaysCount(e) > 1) || entry.IsTrueUserOwned(e) ||
		(e.Origin == entry.Seed && strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustUserConfirmed)) {
		return false
	}
	for i := len(e.Verdicts) - 1; i >= 0; i-- {
		if e.Verdicts[i].By == "user" {
			if e.Verdicts[i].Mark == "right" {
				return false
			}
			break
		}
	}
	for _, ev := range s.EntryEvidence(e) {
		hint := s.QuoteHint(ev.Ref)
		if ev.Era == entry.EraHistory || ev.Role == "tool" || entry.IsExcludedOwnerQuoteAllowSeed(ev, hint, entry.ProfileDefault) {
			continue
		}
		// Older typed statements can lack an authority tag. Their structured speaker and channel still identify the owner.
		channel := entry.ChannelOfWithHint(ev, entry.UnitMeta{}, hint)
		direct := ev.Authority.IsDirectUser() || ev.Who == entry.WhoSelf && ev.Role == "user"
		if channel == entry.ChannelConfirm || direct && (channel == entry.ChannelTyped || channel == entry.ChannelCorrect || channel == entry.ChannelASR) {
			return false
		}
	}
	return true
}

// SecondaryObservation prevents assistant summaries and automated instructions from
// supplying primary evidence for a new fact or a personal preference.
func (s *State) SecondaryObservation(e *entry.Entry) bool {
	if entry.IsAssistantNote(e.Origin) {
		return true
	}
	personal := e.Facet == entry.Interaction || e.Facet == entry.Workflow || e.Facet == entry.Persona || e.Facet == entry.Judgement
	rows := s.EntryEvidence(e)
	for i, ev := range rows {
		if ev.Source == entry.SrcMemory || strings.HasPrefix(ev.Ref, "memory/") {
			return true
		}
		if personal && ev.Authority == entry.AuthAutomatedDispatch {
			// Workflow extraction puts the user's grounded ruling first and can attach
			// the proposal they responded to afterward, as attributed context.
			primary := rows[0]
			if i > 0 && e.Facet == entry.Workflow && primary.Who == entry.WhoSelf &&
				entry.IsOwnerQuote(primary, s.QuoteHint(primary.Ref), entry.ProfileDefault) && !voice.Agreement(s.QuoteOf(primary)) {
				continue
			}
			return true
		}
	}
	return false
}
