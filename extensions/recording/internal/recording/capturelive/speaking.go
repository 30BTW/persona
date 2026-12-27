package capturelive

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/echo"
)

// speakingHoldMost is longer than any answer Persona says: a speaking span open
// this long has lost its end, or has it late.
const speakingHoldMost = 3 * time.Minute

// speakingSpan is a stretch Persona is speaking in, not over yet. While it is
// open the sentences that may be its echo wait: what was said in it, and until
// when, decides whether they are (docs/assistant/meeting-minutes.md "No echo
// goes out first"). Its fields are guarded by the recording's sentence lock.
type speakingSpan struct {
	from    float64
	text    string
	since   time.Time
	by      any  // the connection that told of it, nil once that is gone
	assumed bool // open for speakingHoldMost: taken to last until each sentence's end
	held    []heldSentence
}

type heldSentence struct {
	liveSegment
	exact bool
}

// lockSentences keeps recording id's sentences, and what decides about them, in
// order. It is taken before the recording's document lock.
func (s *Service) lockSentences(id string) func() { return s.lockRecording("sentences:" + id) }

func (s *Service) openSpan(id string) *speakingSpan {
	s.markMu.Lock()
	defer s.markMu.Unlock()
	return s.spans[id]
}

func (s *Service) setOpenSpan(id string, sp *speakingSpan) {
	s.markMu.Lock()
	defer s.markMu.Unlock()
	if sp == nil {
		delete(s.spans, id)
		return
	}
	s.spans[id] = sp
}

// Speaking is told by the connection by that Persona starts (on) or stops
// speaking in recording id at second at, saying text. A start sent again, after
// a reconnect, is the same span; a later one means that the span before it ended
// unseen.
func (s *Service) Speaking(ctx context.Context, id string, by any, on bool, at float64, text string) {
	defer s.lockSentences(id)()
	sp := s.openSpan(id)
	if !on {
		if sp == nil {
			return // the next upload's timeline has it
		}
		if text != "" {
			sp.text = text
		}
		s.closeSpan(ctx, id, sp, max(at, sp.from))
		return
	}
	if sp != nil && at > sp.from+1.0/audioRate {
		s.assumeClosed(id, sp, at)
		sp = nil
	}
	if sp == nil {
		sp = &speakingSpan{from: at, text: text, since: s.now()}
		s.setOpenSpan(id, sp)
		s.ClearInterim(id)
	}
	sp.by = by
}

// joinTimeline adds t, told by a capture's own connection, to recording id's.
func (s *Service) joinTimeline(ctx context.Context, id string, t docwriter.MeetingTimeline) {
	if s.docs != nil {
		_ = s.docs.MergeTranscriptionTimeline(context.WithoutCancel(ctx), id, &t) // a bot tells it once
	}
}

// SpeakerGone is told that the connection by is over: the end of a span it told
// of may now come with an upload.
func (s *Service) SpeakerGone(id string, by any) {
	defer s.lockSentences(id)()
	if sp := s.openSpan(id); sp != nil && sp.by == by {
		sp.by = nil
	}
}

// TimelineTold is told of a timeline that recording id's was joined with, by a
// connection's start or by an upload. A timeline has only spans that are over,
// so it may have the end of the open one, lost with a connection; an upload does
// not end the span of a connection that is still there to tell.
func (s *Service) TimelineTold(ctx context.Context, id string, t docwriter.MeetingTimeline, upload bool) {
	defer s.lockSentences(id)()
	sp := s.openSpan(id)
	if sp == nil || upload && sp.by != nil {
		return
	}
	if to, ok := echo.SpanClosed(t.Spoken(), sp.from); ok {
		s.closeSpan(ctx, id, sp, to)
	}
}

// closeSpan stores the span, over at to, and decides about what it held.
func (s *Service) closeSpan(ctx context.Context, id string, sp *speakingSpan, to float64) {
	if s.docs != nil {
		_ = s.docs.MergeTranscriptionTimeline(context.WithoutCancel(ctx), id,
			&docwriter.MeetingTimeline{Speaking: []docwriter.SpokenSpan{{Start: sp.from, End: to, Text: sp.text}}})
	}
	s.assumeClosed(id, sp, to)
}

// assumeClosed decides about what the span held as if it was over at to. An end
// nobody told is not stored: the timeline has only what was told.
func (s *Service) assumeClosed(id string, sp *speakingSpan, to float64) {
	s.setOpenSpan(id, nil)
	for _, h := range sp.held {
		s.storeSentence(id, h, sp.until(to))
	}
}

// takeSentence stores one sentence of the hub's and tells the listeners, or has
// it wait while it may be the echo of what Persona is saying. What comes after a
// waiting one waits too.
func (s *Service) takeSentence(id string, sg liveSegment, exact bool) {
	defer s.lockSentences(id)()
	h, sp := heldSentence{sg, exact}, s.openSpan(id)
	switch {
	case sp != nil && sp.assumed:
		s.storeSentence(id, h, sp.until(sg.End))
	case sp != nil && (len(sp.held) > 0 || echo.Held(sg.End, sp.from)):
		sp.held = append(sp.held, h)
	default:
		s.storeSentence(id, h)
	}
}

func (sp *speakingSpan) until(end float64) docwriter.SpokenSpan {
	return docwriter.SpokenSpan{Start: sp.from, End: max(sp.from, end), Text: sp.text}
}

// checkSpeaking lets go what spans open for too long hold.
func (s *Service) checkSpeaking(now time.Time) {
	for _, id := range s.speakingIDs() {
		s.releaseHeld(id, now)
	}
}

func (s *Service) releaseHeld(id string, now time.Time) {
	defer s.lockSentences(id)()
	sp := s.openSpan(id)
	if sp == nil || sp.assumed || now.Sub(sp.since) < speakingHoldMost {
		return
	}
	held := sp.held
	sp.assumed, sp.held = true, nil
	for _, h := range held {
		s.storeSentence(id, h, sp.until(h.End))
	}
}

// endSpeaking: recording id's live transcription is over, and so is the span
// still open.
func (s *Service) endSpeaking(id string) {
	defer s.lockSentences(id)()
	if sp := s.openSpan(id); sp != nil {
		s.assumeClosed(id, sp, float64(s.liveMarkOf(id).edge)/audioRate)
	}
}

func (s *Service) speakingIDs() []string {
	s.markMu.Lock()
	defer s.markMu.Unlock()
	return slices.Collect(maps.Keys(s.spans))
}
