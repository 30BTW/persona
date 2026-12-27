package capturelive

import (
	"context"
	"slices"

	"github.com/nwverse/persona/sdk/go/wire"
)

// HeardTo reports whether what was said in recording id up to second at is in
// its live log, as far as it will be. While it is not, a question about what was
// just said waits, and asks again: the hub's job is told to finish its sentences
// once it has the audio, and in the fallback the phone's next upload is what
// brings them.
func (s *Service) HeardTo(ctx context.Context, id string, at float64) bool {
	if docs, err := s.liveDocs(); docs != nil && err == nil {
		if to, on, err := docs.FallbackTo(ctx, id); err == nil && on {
			if to < at {
				return false
			}
			unlock := s.lockRecording(id)
			defer unlock()
			s.fillLive(ctx, docs, id) // the upload may have been stored just now
			return true
		}
	}
	s.liveMu.Lock()
	lt := s.liveRuns[id]
	s.liveMu.Unlock()
	if !lt.settledTo(ctx, at) {
		return false
	}
	defer s.lockSentences(id)()
	sp := s.openSpan(id)
	return sp == nil || !slices.ContainsFunc(sp.held, func(h heldSentence) bool { return h.End <= at })
}

// settledTo reports whether no sentence that ends by second at is still to come
// from the run, and has its job finish them when there may be. A run that is
// over has none.
func (lt *LiveTranscriber) settledTo(ctx context.Context, at float64) bool {
	if lt == nil {
		return true
	}
	if !lt.before.over() {
		return false
	}
	lt.mu.Lock()
	defer lt.mu.Unlock()
	switch {
	case lt.closed || lt.degraded || lt.settled >= at:
		return true
	case lt.ready && !lt.ending && !lt.flushing && float64(lt.sentTo)/audioRate >= at:
		lt.flushing = lt.session.Send(context.WithoutCancel(ctx), wire.TranscriptionFrame{Type: wire.TFFlush}) == nil
	}
	return false
}

func (lt *LiveTranscriber) over() bool { return lt == nil || lt.doneClosed() }

// flushed takes the job's word that every sentence before second at was sent.
func (lt *LiveTranscriber) flushed(at float64) {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	lt.settled, lt.flushing = max(lt.settled, at), false
}
