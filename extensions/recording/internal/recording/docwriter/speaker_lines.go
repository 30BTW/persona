package docwriter

import (
	"context"
)

// LabelSpeakers sets who said each line of segs, recording id's text of record
// as ReadRecord gave it with timing, by its stored speaker timeline, and returns
// the names the owner gave, by speaker. A line whose time says nothing keeps no
// speaker, and an unsure one says so. Without a timeline that can be relied on
// segs are left as they are.
func (s *Service) LabelSpeakers(ctx context.Context, id string, segs []Segment, timing string) (map[SpeakerID]string, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, ErrNotFound
	}
	rec, err := s.readRecord(ctx, did)
	if err != nil {
		return nil, err
	}
	if !rec.hubTranscribed() {
		return nil, nil
	}
	block, err := rec.speakersBlock()
	if err != nil || block == nil || block.State != SpeakerStateReady || block.Quality != speakerQualityOk {
		return nil, err
	}
	turns, err := s.readSpeakerTurns(ctx, did)
	if err != nil || turns == nil {
		return nil, err
	}
	lines := make([]spSegment, len(segs))
	for i, sg := range segs {
		lines[i] = spSegment{Start: sg.Start, End: sg.End, Text: sg.Text, Source: sg.Source, Echo: sg.Echo}
	}
	for i, label := range spAlignSegments(lines, turns.Turns, turns.Covered, effectiveTiming(timing), block.People, block.Quality) {
		segs[i].Speaker, segs[i].SpeakerUnsure = label.Speaker, label.Unsure
	}
	names := map[SpeakerID]string{}
	for _, p := range block.People {
		if p.Name != "" {
			names[p.ID] = p.Name
		}
	}
	return names, nil
}
