package store

import (
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

func latestUserVerdict(e *entry.Entry) string {
	if e == nil {
		return ""
	}
	for i := len(e.Verdicts) - 1; i >= 0; i-- {
		if e.Verdicts[i].By == "user" {
			return strings.ToLower(strings.TrimSpace(e.Verdicts[i].Mark))
		}
	}
	return ""
}

func hasExplicitUserConfirmation(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	switch latestUserVerdict(e) {
	case "wrong":
		return false
	case "right":
		return true
	}
	if entry.IsTrueUserOwned(e) {
		return true
	}
	return e.Origin == entry.Seed && strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustUserConfirmed)
}

func isPersonalFacet(f entry.Facet) bool {
	return f == entry.Interaction || f == entry.Workflow || f == entry.Persona || f == entry.Judgement
}

func isMemoryEvidenceRow(ev entry.Evidence) bool {
	return ev.Source == entry.SrcMemory || strings.HasPrefix(strings.TrimSpace(ev.Ref), "memory/")
}

func isSecondaryEvidenceRow(f entry.Facet, ev entry.Evidence) bool {
	if isMemoryEvidenceRow(ev) {
		return true
	}
	return isPersonalFacet(f) && ev.Authority == entry.AuthAutomatedDispatch
}

func (s *State) isDirectUserPrimaryEvidence(ev entry.Evidence) bool {
	if isMemoryEvidenceRow(ev) || ev.Era == entry.EraHistory || ev.Role == "tool" {
		return false
	}
	hint := s.QuoteHint(ev.Ref)
	if entry.IsExcludedOwnerQuoteAllowSeed(ev, hint, entry.ProfileDefault) {
		return false
	}
	// Older typed statements can lack an authority tag. Their structured speaker and channel still identify the owner.
	channel := entry.ChannelOfWithHint(ev, entry.UnitMeta{}, hint)
	if channel == entry.ChannelConfirm {
		return true
	}
	direct := ev.Authority.IsDirectUser() || (ev.Who == entry.WhoSelf && ev.Role == "user")
	return direct && (channel == entry.ChannelTyped || channel == entry.ChannelCorrect || channel == entry.ChannelASR)
}

func (s *State) isWorkflowGroundedOwnerRuling(ev entry.Evidence) bool {
	if isMemoryEvidenceRow(ev) || ev.Era == entry.EraHistory || ev.Role == "tool" || ev.Authority == entry.AuthAutomatedDispatch {
		return false
	}
	return ev.Who == entry.WhoSelf &&
		entry.IsOwnerQuote(ev, s.QuoteHint(ev.Ref), entry.ProfileDefault) &&
		!voice.Agreement(s.QuoteOf(ev))
}

func (s *State) isPersonalPrimaryEvidence(facet entry.Facet, ev entry.Evidence, hasDispatch bool) bool {
	if facet == entry.Workflow && s.isWorkflowGroundedOwnerRuling(ev) {
		return true
	}
	if !s.isDirectUserPrimaryEvidence(ev) {
		return false
	}
	hint := s.QuoteHint(ev.Ref)
	if entry.ChannelOfWithHint(ev, entry.UnitMeta{}, hint) == entry.ChannelConfirm {
		return true
	}
	quote := strings.TrimSpace(s.QuoteOf(ev))
	if quote == "" {
		return !hasDispatch
	}
	return !voice.Agreement(quote)
}

func hasPrimarySourceIdentity(ev entry.Evidence) bool {
	return strings.TrimSpace(ev.Source) != "" ||
		strings.TrimSpace(ev.Ref) != "" ||
		strings.TrimSpace(ev.Role) != "" ||
		strings.TrimSpace(ev.Who) != "" ||
		ev.Authority != ""
}

func (s *State) isPrimaryEvidenceForSecondaryCheck(facet entry.Facet, ev entry.Evidence, hasDispatch bool) bool {
	if isSecondaryEvidenceRow(facet, ev) || ev.Era == entry.EraHistory || ev.Authority == entry.AuthAIInferred {
		return false
	}
	if isPersonalFacet(facet) {
		return s.isPersonalPrimaryEvidence(facet, ev, hasDispatch)
	}
	if ev.Authority == entry.AuthAutomatedDispatch {
		return false
	}
	if s.isDirectUserPrimaryEvidence(ev) {
		return true
	}
	return hasPrimarySourceIdentity(ev)
}

// NeedsCorroboration applies the evidence floor before an inferred entry can become stable.
// Count and tally both count distinct (source unit, day) sightings, including trimmed evidence.
func (s *State) NeedsCorroboration(e *entry.Entry, sightings int) bool {
	if e == nil {
		return false
	}
	switch e.Facet {
	case entry.Tools, entry.World, entry.People, entry.Persona:
	default:
		return false
	}
	if max(e.Count, sightings, e.Sessions) > 1 || (e.Grain == entry.Action && s.EntryActiveDaysCount(e) > 1) || hasExplicitUserConfirmation(e) {
		return false
	}
	for _, ev := range s.EntryEvidence(e) {
		if s.isDirectUserPrimaryEvidence(ev) {
			return false
		}
	}
	return true
}

// SecondaryObservation reports whether e rests solely on assistant summaries or
// personal-track automated dispatches without explicit user confirmation or
// qualifying primary evidence.
func (s *State) SecondaryObservation(e *entry.Entry) bool {
	if e == nil || hasExplicitUserConfirmation(e) {
		return false
	}
	personal := isPersonalFacet(e.Facet)
	rows := s.EntryEvidence(e)
	hasSecondary := entry.IsAssistantNote(e.Origin)
	hasDispatch := false
	for _, ev := range rows {
		if isMemoryEvidenceRow(ev) {
			hasSecondary = true
		}
		if personal && ev.Authority == entry.AuthAutomatedDispatch {
			hasSecondary = true
			hasDispatch = true
		}
	}
	if !hasSecondary {
		return false
	}
	for _, ev := range rows {
		if s.isPrimaryEvidenceForSecondaryCheck(e.Facet, ev, hasDispatch) {
			return false
		}
	}
	return true
}
