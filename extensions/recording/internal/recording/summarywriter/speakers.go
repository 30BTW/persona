package summarywriter

import (
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo/wire"
	minutesalgo "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/minutesalgo"
)

// Who said what in the minutes (docs/assistant/meeting-minutes.md "Speakers
// (#17674)"): the model reads the speaker number of each line, and the hub works
// out who holds a position from the line it cites, never the model.

// speakerNames are the names the owner gave, by speaker.
type speakerNames = map[wire.SpeakerID]string

// attributeDebates sets the speaker of each position and of the lines that back
// it: that of the line cited. It is unsure when the line's is, when the model
// read another holder or named somebody else, and when one speaker would hold
// two positions of the same disagreement.
func attributeDebates(debates []minutesalgo.StoredDebate, lines []minutesalgo.Line, names speakerNames) {
	cited := map[minutesalgo.Span]minutesalgo.Line{}
	for _, l := range lines {
		if l.Speaker != "" {
			cited[minutesalgo.Span{l.At, max(l.At, l.End)}] = l
		}
	}
	speakerOf := func(span *minutesalgo.Span, saidBy minutesalgo.SpeakerID, who string) (minutesalgo.SpeakerID, bool) {
		if span == nil {
			return "", false
		}
		l, ok := cited[*span]
		if !ok {
			return "", false
		}
		id := minutesalgo.SpeakerID(l.Speaker)
		name := names[wire.SpeakerID(l.Speaker)]
		return id, l.Unsure || saidBy != "" && saidBy != id ||
			who != "" && name != "" && !strings.EqualFold(strings.TrimSpace(who), strings.TrimSpace(name))
	}
	for _, d := range debates {
		holds := map[minutesalgo.SpeakerID]int{} // in how many positions
		for i := range d.Positions {
			p := &d.Positions[i]
			p.Speaker, p.SpeakerUnsure = speakerOf(p.Span, p.SaidBy, p.Who)
			here := []minutesalgo.SpeakerID{p.Speaker}
			for k := range p.Also {
				a := &p.Also[k]
				a.Speaker, a.SpeakerUnsure = speakerOf(a.Span, a.SaidBy, "")
				here = append(here, a.Speaker)
			}
			slices.Sort(here)
			for _, id := range slices.Compact(here) {
				holds[id]++
			}
		}
		for i := range d.Positions {
			p := &d.Positions[i]
			p.SpeakerUnsure = p.SpeakerUnsure || p.Speaker != "" && holds[p.Speaker] > 1
			for k := range p.Also {
				a := &p.Also[k]
				a.SpeakerUnsure = a.SpeakerUnsure || a.Speaker != "" && holds[a.Speaker] > 1
			}
		}
	}
}

// positionWho is who a position is shown to be held by: its sure speakers, by
// the owner's name or else their number, and without one of its own the name the
// words gave. Empty: nobody can be told.
func positionWho(p minutesalgo.StoredPosition, names speakerNames, lb minuteLabels) string {
	var shown []string
	add := func(name string) {
		if name != "" && !slices.Contains(shown, name) {
			shown = append(shown, name)
		}
	}
	sure := func(id minutesalgo.SpeakerID, unsure bool) string {
		if id == "" || unsure {
			return ""
		}
		if name := names[wire.SpeakerID(id)]; name != "" {
			return minutesalgo.EscapeStars(name)
		}
		return lb.speakerF(strings.TrimPrefix(string(id), "s"))
	}
	if own := sure(p.Speaker, p.SpeakerUnsure); own != "" {
		add(own)
	} else {
		add(minutesalgo.EscapeStars(p.Who))
	}
	for _, a := range p.Also {
		add(sure(a.Speaker, a.SpeakerUnsure))
	}
	if len(shown) == 0 {
		return ""
	}
	return lb.whoF(strings.Join(shown, lb.listSep))
}
