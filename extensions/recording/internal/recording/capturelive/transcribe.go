package capturelive

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
)

const (
	liveIdleDefault     = time.Minute
	liveAwayIdleDefault = 10 * time.Second

	liveRedialWait    = time.Minute      // a job that could not be opened, or failed, is opened again after this
	livePrepareWait   = 5 * time.Second  // the old connection closes, and what a job starts with is read, within this
	liveOpenWait      = 10 * time.Second // a job is dialed and told to start within this
	liveReadyWait     = 30 * time.Second // a job answers ready within this, else the service counts as out of reach
	liveAhead         = 30 * audioRate   // the most audio, in samples, a job is given ahead of what it acknowledged
	liveStall         = 30 * time.Second // a job behind that acknowledges nothing this long has failed
	liveFallbackAfter = 30 * time.Second // without the hub's sentences this long, the phone's text fills the live log
	liveEndWait       = 15 * time.Second // after end, the last sentences come within this
	liveCloseWait     = 5 * time.Second
)

// Why the live log has no new sentences of the hub, as the phone is told.
const (
	problemForbidden   = "upstream_forbidden"
	problemBusy        = "upstream_busy"
	problemUnavailable = "upstream_unavailable"
	problemFailed      = "upstream_failed"
	problemPersist     = "live_persist_failed" // the hub's own: the sentence could not be stored
)

// problemOf is what the phone is told of a job's fatal error code.
func problemOf(code string) string {
	switch code {
	case wire.TEUpstreamForbidden:
		return problemForbidden
	case wire.TEUpstreamBusy:
		return problemBusy
	case wire.TENoUpstream, wire.TEUpstreamUnavailable:
		return problemUnavailable
	}
	return problemFailed
}

// LiveHints returns what a job's start frame says of recording id: its
// language tag and the spellings to use. Both are hints and may be empty.
type LiveHints = func(ctx context.Context, id string) (language string, glossary []string)

// liveMark is what outlives a recording's jobs. It is guarded by markMu.
type liveMark struct {
	edge     int64     // the end of the audio already offered to a job, in samples
	redialAt time.Time // no job is opened before this

	problem  string    // the standing problem, as the listeners were told
	failedAt time.Time // since when it stands
	downAt   time.Time // since when nobody who brings audio is attached
	noWait   bool      // the phone's text is wanted at once: a fatal error, or no live audio will come
	fallback bool      // the phone's text fills the live log

	// gone is set once the recording was deleted or trimmed: no service gets its
	// audio. Each deletion has a pointer of its own, so that who found the recording
	// there takes off only the mark it knew before it looked, not a later one.
	gone *time.Time
}

// LiveTranscriber runs one duplex real-time transcription session for a
// recording: PCM frames go to the Transcriber port, provider interim/sentence
// frames update the live projection and are pushed to feed connections. It
// degrades explicitly when the upstream stream breaks: already persisted
// audio ranges remain readable and the session records a problem state.
//
// It performs no time.Sleep; the read loop is event-driven and cancellation
// driven.
type LiveTranscriber struct {
	s  *Service
	id string

	mu          sync.Mutex
	session     TranscriptionSession
	cancel      context.CancelFunc
	closed      bool
	closeFailed bool
	ending      bool // end was sent: no more audio, the last sentences are coming
	replaced    bool // the host ended it: another service is chosen now
	degraded    bool
	problem     string
	openedAt    time.Time
	lastAudioAt time.Time
	sentTo      int64 // the recording position the job's next audio starts at, in samples

	ready    bool
	exact    bool      // its sentences carry the service's own times
	ackedTo  int64     // what it acknowledged, in samples
	ackAt    time.Time // when it last did
	behindAt time.Time // since when its audio is skipped, zero while it keeps up
	// contentAt is the audio position (samples sent) at which the job last
	// received a sentence or caption; initialized at the position it had
	// sent when it answered ready. It is the only stall criterion the phone's
	// new text is measured against.
	contentAt int64
	settled   float64 // the second up to which it said all its sentences are out
	flushing  bool    // it was told to finish its sentences and did not say so yet

	billed float64 // the seconds it was billed so far; the read pump's own

	// before is the run of the service chosen before this one's, whose last
	// sentences may still come.
	before *LiveTranscriber

	// done is closed by the read pump when it exits, making the run drainable.
	done     chan struct{}
	doneOnce sync.Once
}

// transcribeLock and a recording's id name the lock that is held while a frame
// of it is given to its job, and while the job is opened for it.
const transcribeLock = "transcribe:"

// startLiveRun returns the recording's shared live run, opening one from sample
// from when there is none and one may be opened now. Phone and Lark audio entry
// points therefore cannot dial duplicate providers for the same recording. The
// caller holds the recording's transcription lock.
func (s *Service) startLiveRun(ctx context.Context, id string, from int64) (*LiveTranscriber, error) {
	s.liveMu.Lock()
	lt := s.liveRuns[id]
	s.liveMu.Unlock()
	if lt.usable() {
		return lt, nil
	}
	if lt.finishing() || s.Quiescing() || s.now().Before(s.liveMarkOf(id).redialAt) {
		return nil, errLiveWaits
	}

	// The connection is the recording's, not the caller's: a phone that leaves
	// while it is opened neither breaks it nor counts as a failed service. Nor
	// does what comes before the dial, which has a time of its own.
	ctx = context.WithoutCancel(ctx)
	prepare, prepared := context.WithTimeout(ctx, s.livePrepareWait)
	defer prepared()
	if !lt.wasReplaced() {
		if lt != nil && lt.waitDone(prepare) != nil {
			return nil, errLiveWaits // the broken connection is closed first
		}
		if lt != nil {
			lt = lt.before
		}
	}
	for lt != nil && lt.doneClosed() {
		lt = lt.before
	}
	start := wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive, At: sampleSeconds(from)}
	if s.liveHints != nil {
		start.Language, start.Glossary = s.liveHints(prepare, id)
	}
	ctx, opened := context.WithTimeout(ctx, liveOpenWait)
	defer opened()
	now := s.now()
	sess, err := s.transcriber.Dial(ctx)
	if s.liveMarkOf(id).gone != nil {
		if err == nil {
			_ = sess.Close()
		}
		return nil, errLiveWaits
	}
	if err != nil {
		s.unreachable(id, now)
		return nil, wrapWireError(502, codeUnavailable, "transcription dial failed", err)
	}
	if err := sess.Send(ctx, start); err != nil {
		s.unreachable(id, now)
		_ = sess.Close()
		return nil, wrapWireError(502, codeUnavailable, "transcription start failed", err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	lt = &LiveTranscriber{before: lt, s: s, id: id, session: sess, cancel: cancel, done: make(chan struct{}),
		openedAt: now, lastAudioAt: now, sentTo: from, ackedTo: from}
	s.liveMu.Lock()
	s.liveRuns[id] = lt
	s.liveMu.Unlock()

	go lt.readLoop(runCtx)
	if s.liveMarkOf(id).gone != nil { // DropLiveTranscription marks first: it closes this run, or it is seen here
		_ = lt.closeAll()
		return nil, errLiveWaits
	}
	return lt, nil
}

// errLiveWaits says no job takes audio now: the last one is finishing, the
// extension is draining, or the service failed less than liveRedialWait ago. The
// final pass has the audio.
var errLiveWaits = errors.New("live transcription is waiting")

func sampleSeconds(n int64) *float64 { return wire.F(float64(n) / audioRate) }

func (s *Service) liveMarkOf(id string) liveMark {
	s.markMu.Lock()
	defer s.markMu.Unlock()
	return s.liveMarks[id]
}

func (s *Service) holdRedial(id string, until time.Time) {
	s.markMu.Lock()
	defer s.markMu.Unlock()
	m := s.liveMarks[id]
	m.redialAt = until
	s.liveMarks[id] = m
}

// unreachable says no job could be opened at now. The problem that stands
// already, how the last job ended, stays the reason.
func (s *Service) unreachable(id string, now time.Time) {
	s.holdRedial(id, now.Add(liveRedialWait))
	s.setLiveProblem(id, cmp.Or(s.liveMarkOf(id).problem, problemUnavailable), false)
}

// setLiveProblem says the hub's sentences of recording id stopped coming, for
// the reason code: the listeners are told, and so is a socket that opens later.
// When it stands for liveFallbackAfter, at once when noWait, the phone's text
// fills the live log.
func (s *Service) setLiveProblem(id, code string, noWait bool) {
	s.markMu.Lock()
	m := s.liveMarks[id]
	told := m.problem == code
	m.problem = code
	if m.failedAt.IsZero() {
		m.failedAt = s.now()
	}
	s.liveMarks[id] = m
	s.markMu.Unlock()
	if !told {
		if docs, err := s.liveDocs(); docs != nil && err == nil {
			unlock := s.lockRecording(id)                           // after a sentence that is clearing the one before
			_ = docs.SetLiveProblem(context.Background(), id, code) // the listeners know it either way
			unlock()
		}
		s.broadcast(id, feedEvent{Type: "problem", Code: code})
	}
	if noWait {
		s.fallBackNow(id)
	}
}

// fallBackNow has the phone's text fill recording id's live log without a wait:
// a job ended with a fatal error, or no live audio will come.
func (s *Service) fallBackNow(id string) {
	s.markMu.Lock()
	m := s.liveMarks[id]
	m.noWait = true
	s.liveMarks[id] = m
	s.markMu.Unlock()
	s.checkFallback(context.Background(), id, s.now(), true)
}

// liveIsBack takes a sentence of run's as the hub's sentences of recording id
// coming again, unless run's service is no longer the chosen one. told reports
// whether the listeners were told of a problem. A run is marked replaced before
// the next service is dialed, and not while this holds its lock: a problem of
// the next one's comes after what is cleared here.
func (s *Service) liveIsBack(id string, run *LiveTranscriber) (back, told bool) {
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.replaced {
		return false, false
	}
	s.markMu.Lock()
	defer s.markMu.Unlock()
	m := s.liveMarks[id]
	told = m.problem != ""
	m.problem, m.failedAt, m.noWait, m.fallback = "", time.Time{}, false, false
	s.liveMarks[id] = m
	return true, told
}

// fallbackDue reports whether the phone's text is to start filling recording
// id's live log: a problem, or the audio's absence, has stood long enough.
func (s *Service) fallbackDue(id string, now time.Time, attached bool) bool {
	s.markMu.Lock()
	defer s.markMu.Unlock()
	m := s.liveMarks[id]
	if attached {
		m.downAt = time.Time{}
	} else if m.downAt.IsZero() {
		m.downAt = now
	}
	s.liveMarks[id] = m
	stands := func(since time.Time) bool { return !since.IsZero() && now.Sub(since) >= liveFallbackAfter }
	return !m.fallback && m.gone == nil && (m.noWait || stands(m.failedAt) || stands(m.downAt))
}

// checkFallback starts the fallback of recording id when it is due. One that
// could not be stored is due again at the next check; a recording that is over
// is not looked at again.
func (s *Service) checkFallback(ctx context.Context, id string, now time.Time, attached bool) {
	docs, err := s.liveDocs()
	if docs == nil || err != nil || !s.fallbackDue(id, now, attached) {
		return
	}
	unlock := s.lockRecording(id)
	defer unlock()
	if !s.fallbackDue(id, now, attached) {
		return // a sentence of the hub's came meanwhile
	}
	on, err := docs.StartLiveFallback(ctx, id)
	if err != nil {
		return
	}
	s.markMu.Lock()
	if m, ok := s.liveMarks[id]; on && ok {
		m.fallback = true
		s.liveMarks[id] = m
	} else if m.gone == nil { // else it was deleted meanwhile, which stays known
		delete(s.liveMarks, id)
	}
	s.markMu.Unlock()
	s.fillLive(ctx, docs, id)
}

// uploadedSegmentsReader returns the uploaded segments that count as the
// meeting's own speech (echo and off-role segments already excluded by the
// docwriter, shared with FillLiveFromDevice).
type uploadedSegmentsReader interface {
	MeetingSpeechSegments(ctx context.Context, id string, after float64) ([]docwriter.Segment, error)
}

// checkSilentJob gives up a job whose connection stays up and whose audio is
// acknowledged but which produces no sentences or captions: the phone's
// uploaded text is the evidence. contentAt is the audio position the job had
// sent when it last received service content, so the age gate compares
// recording positions, not the service's possibly stale caption times. Once
// a full window of audio has passed without content, only phone segments that
// start after contentAt count, and their durations are summed (a long pause or
// one short utterance cannot fill the window). The failure path is hung()'s,
// except the phone text fills the live log at once, without a second wait.
// It applies while an audio source is attached and the job keeps
// acknowledging it; a service that stops taking audio is owned by hung()'s
// own stall rule, and a disconnected uplink by its down/idle path. A problem
// or fallback already standing, a run no longer chosen, or a recording that
// is gone is left to its own path.
func (s *Service) checkSilentJob(ctx context.Context, id string, now time.Time, attached bool) {
	if !attached {
		return
	}
	m := s.liveMarkOf(id)
	if m.problem != "" || m.fallback || m.gone != nil {
		return
	}
	s.liveMu.Lock()
	lt := s.liveRuns[id]
	s.liveMu.Unlock()
	if lt == nil {
		return
	}
	lt.mu.Lock()
	active := !lt.closed && !lt.degraded && !lt.ending && !lt.replaced && lt.ready && lt.session != nil
	ackFresh := !lt.ackAt.IsZero() && now.Sub(lt.ackAt) < liveStall && lt.behindAt.IsZero()
	sentTo, contentAt := lt.sentTo, lt.contentAt
	openedAt := lt.openedAt
	lt.mu.Unlock()
	if !active || !ackFresh {
		return
	}
	// Read the uploads only once the sent audio itself has run a full window
	// past the last content event.
	if sentTo-contentAt < int64(liveFallbackAfter.Seconds()*audioRate) {
		return
	}
	pos := float64(contentAt) / audioRate
	reader, ok := s.docs.(uploadedSegmentsReader)
	if !ok {
		return
	}
	// The docwriter has already dropped segments at or before pos and all
	// non-meeting-speech segments; sum the durations of what remains.
	segs, err := reader.MeetingSpeechSegments(ctx, id, pos)
	if err != nil {
		return
	}
	var newSpeech float64
	for _, sg := range segs {
		newSpeech += max(sg.End-sg.Start, 0) // a line of no length, or that ends before it starts, adds none
	}
	if newSpeech < liveFallbackAfter.Seconds() {
		return
	}
	redialAt := openedAt.Add(liveRedialWait)
	// Recheck under the same lock that marks the run degraded: a sentence,
	// caption or seek that moved contentAt while the segments were read means
	// the service is producing again. Leave the connection alone.
	if lt.markDegradedAt(problemFailed, redialAt, contentAt) {
		s.setLiveProblem(id, problemFailed, true)
		_ = lt.Close()
	}
}

// DeviceUploaded is told that an upload of recording id, which the hub
// transcribes, was stored. The phone's text in it fills the live log during the
// fallback; and a phone that uploads but brings no audio is waited for from now.
// The silent-job check runs after the recording lock is released: setLiveProblem
// and the fallback take that same non-reentrant lock.
func (s *Service) DeviceUploaded(ctx context.Context, id string) {
	unlock := s.lockRecording(id)
	stored := s.deviceUploaded(ctx, id)
	unlock()
	if stored {
		s.checkSilentJob(ctx, id, s.now(), s.uploadAttached(id))
	}
}

// uploadAttached is the attachment check for an upload-triggered inspection:
// an open capture feed or the host's phone-audio registry. Without a registry
// only an open feed counts; tests inject WithAttachedPhone.
func (s *Service) uploadAttached(id string) bool {
	if s.hasActiveFeed(id) {
		return true
	}
	return s.attachedPhone != nil && s.attachedPhone(id)
}

func (s *Service) deviceUploaded(ctx context.Context, id string) bool {
	if !s.stillThere(ctx, id) {
		return false
	}
	s.markMu.Lock()
	if _, known := s.liveMarks[id]; !known {
		s.liveMarks[id] = liveMark{downAt: s.now()}
	}
	s.markMu.Unlock()
	if docs, err := s.liveDocs(); docs != nil && err == nil {
		s.fillLive(ctx, docs, id)
	}
	return true
}

// stillThere reports whether recording id, whose upload was stored a moment
// ago, may be transcribed. One that is marked gone may have been deleted after
// that upload, or uploaded again after the deletion: only what is stored says
// which, so it is read, and the mark goes when the recording is there. It stays
// when the recording cannot be read, or was deleted once more since.
func (s *Service) stillThere(ctx context.Context, id string) bool {
	gone := s.liveMarkOf(id).gone
	if gone == nil {
		return true
	}
	docs, ok := s.docs.(capturedDocs)
	if !ok {
		return false
	}
	if st, err := docs.ReadRecordingState(ctx, id); err != nil || st.Trimmed {
		return false
	}
	s.markMu.Lock()
	defer s.markMu.Unlock()
	if s.liveMarks[id].gone == gone {
		delete(s.liveMarks, id)
	}
	return s.liveMarks[id].gone == nil
}

func (s *Service) fillLive(ctx context.Context, docs liveLogDocWriter, id string) {
	if l, added, err := docs.FillLiveFromDevice(ctx, id); err == nil && added > 0 {
		s.publishLive(id, l)
	}
}

// advanceLiveEdge moves the live edge to the end of the n samples at from and
// returns how many of them lie behind it: those were offered before and are not
// transcribed, or paid for, again.
func (s *Service) advanceLiveEdge(id string, from, n int64) (heard int64) {
	s.markMu.Lock()
	defer s.markMu.Unlock()
	m := s.liveMarks[id]
	heard = min(max(m.edge-from, 0), n)
	m.edge = max(m.edge, from+n)
	s.liveMarks[id] = m
	return heard
}

// usable reports whether the run can accept more audio. A run whose upstream
// broke is replaced once the service may be dialed again.
func (lt *LiveTranscriber) usable() bool {
	if lt == nil {
		return false
	}
	lt.mu.Lock()
	defer lt.mu.Unlock()
	return !lt.closed && !lt.degraded && !lt.ending && lt.session != nil
}

// finishing reports whether the run was ended and its last sentences are still
// coming: a second connection to the same service is not opened beside it.
func (lt *LiveTranscriber) finishing() bool {
	if lt == nil {
		return false
	}
	lt.mu.Lock()
	defer lt.mu.Unlock()
	return lt.ending && !lt.replaced && !lt.closed
}

func (lt *LiveTranscriber) wasReplaced() bool {
	if lt == nil {
		return false
	}
	lt.mu.Lock()
	defer lt.mu.Unlock()
	return lt.replaced
}

// writeLiveAudio forwards one durably stored PCM frame, which starts at sample
// from of the recording, to the shared run. Transcription is an enhancement: a
// provider failure degrades the live view but never turns an already durable
// audio append into a failed upload.
func (s *Service) writeLiveAudio(ctx context.Context, id string, from int64, pcm []byte) {
	if s.transcriber == nil || len(pcm) == 0 {
		return
	}
	unlock := s.lockRecording(transcribeLock + id)
	defer unlock()
	if s.liveMarkOf(id).gone != nil {
		return
	}
	heard := s.advanceLiveEdge(id, from, int64(len(pcm)/2))
	from, pcm = from+heard, pcm[heard*2:]
	if len(pcm) == 0 {
		return
	}
	lt, err := s.startLiveRun(ctx, id, from)
	if err != nil {
		return
	}
	if err := lt.WriteAudio(context.WithoutCancel(ctx), from, pcm); err != nil && !errors.Is(err, ErrQuiescing) {
		lt.drop()
	}
}

// CloseLiveTranscription ends one recording's shared run: the job is told there
// is no more audio, its last sentences are waited for at most liveEndWait, and
// the connection is closed whether they came or not. It is safe when no run
// exists. A run whose read pump has not exited is retained for a later close
// attempt. A speaking span still open is over too. The caller must not hold the
// recording's document lock, which the last sentences need.
func (s *Service) CloseLiveTranscription(ctx context.Context, id string) error {
	defer s.endSpeaking(id)
	return s.closeLiveRun(ctx, id)
}

func (s *Service) closeLiveRun(ctx context.Context, id string) error {
	s.liveMu.Lock()
	lt := s.liveRuns[id]
	s.liveMu.Unlock()
	return s.closeLiveRunRef(ctx, liveRunRef{id: id, lt: lt})
}

func (s *Service) closeLiveRunRef(ctx context.Context, run liveRunRef) error {
	if run.lt == nil {
		return nil
	}
	run.lt.end(ctx, s.liveEndWait)

	var errs []error
	if err := run.lt.closeAll(); err != nil {
		errs = append(errs, fmt.Errorf("close transcription %s: %w", run.id, err))
	}
	ctx, cancel := context.WithTimeout(ctx, liveCloseWait)
	defer cancel()
	if err := run.lt.waitAllDone(ctx); err != nil {
		errs = append(errs, fmt.Errorf("wait for transcription %s: %w", run.id, err))
	}
	if run.lt.allDoneClosed() {
		s.liveMu.Lock()
		if s.liveRuns[run.id] == run.lt {
			delete(s.liveRuns, run.id)
		}
		s.liveMu.Unlock()
	}
	return errors.Join(errs...)
}

// Transcribing reports whether audio of recording id may be on its way to a
// service: it has a live job, one is being opened, or a feed is attached.
func (s *Service) Transcribing(id string) bool {
	s.idMu.Lock()
	opening := s.idLocks[transcribeLock+id] != nil
	s.idMu.Unlock()
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	return opening || s.liveRuns[id] != nil || s.hasActiveFeed(id)
}

// DropLiveTranscription closes the live job of a recording that is gone, also
// one that is saying its last sentences: there is nothing left to write them to.
// From its return on, no audio of the recording is sent: a job that is being
// opened is closed once it is, without any.
func (s *Service) DropLiveTranscription(id string) {
	now := s.now()
	s.markMu.Lock()
	s.liveMarks[id] = liveMark{gone: &now}
	s.markMu.Unlock()
	go s.closeDropped(id)
}

func (s *Service) closeDropped(id string) {
	drop := func() {
		s.liveMu.Lock()
		lt := s.liveRuns[id]
		s.liveMu.Unlock()
		if lt != nil {
			_ = lt.closeAll()
		}
	}
	drop()
	unlock := s.lockRecording(transcribeLock + id)
	defer unlock()
	drop()
	s.liveMu.Lock()
	if lt := s.liveRuns[id]; lt != nil && lt.allDoneClosed() {
		delete(s.liveRuns, id)
	}
	s.liveMu.Unlock()
}

// end sends the end frame, once, and waits until the job said its last sentences
// (it answers done and the read pump exits), at most wait.
func (lt *LiveTranscriber) end(ctx context.Context, wait time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if lt.before != nil {
		defer func() { _ = lt.before.waitAllDone(ctx) }()
	}
	lt.mu.Lock()
	if lt.closed || lt.degraded || lt.session == nil {
		lt.mu.Unlock()
		return
	}
	var err error
	if !lt.ending {
		lt.ending = true
		err = lt.session.Send(ctx, wire.TranscriptionFrame{Type: wire.TFEnd})
	}
	lt.mu.Unlock()
	if err == nil {
		_ = lt.waitDone(ctx)
	}
}

type liveRunRef struct {
	id string
	lt *LiveTranscriber
}

// EndLiveTranscriptions ends every shared run of a draining service as
// CloseLiveTranscription does one, side by side and within ctx: a quarter of the
// time left is kept for closing. Every run is closed and waited on; failures are
// joined instead of abandoning the remaining runs. No audio opens another one
// until the service resumes.
func (s *Service) EndLiveTranscriptions(ctx context.Context) error {
	s.liveMu.Lock()
	runs := make([]liveRunRef, 0, len(s.liveRuns))
	for id, lt := range s.liveRuns {
		delete(s.liveRuns, id)
		runs = append(runs, liveRunRef{id: id, lt: lt})
	}
	s.liveMu.Unlock()

	wait := s.liveEndWait
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(deadline)*3/4)
	}
	var ending sync.WaitGroup
	for _, run := range runs {
		ending.Go(func() { run.lt.end(ctx, wait) })
	}
	ending.Wait()

	var errs []error
	// Trigger every upstream close before waiting on any read pump, so one
	// blocked session cannot prevent the others from being closed.
	for _, run := range runs {
		if err := run.lt.closeAll(); err != nil {
			errs = append(errs, fmt.Errorf("close transcription %s: %w", run.id, err))
		}
	}
	for _, run := range runs {
		if err := run.lt.waitAllDone(ctx); err != nil {
			errs = append(errs, fmt.Errorf("wait for transcription %s: %w", run.id, err))
		}
		s.restoreLiveRunIfRunning(run.id, run.lt)
	}
	for _, id := range s.speakingIDs() {
		s.endSpeaking(id)
	}
	return errors.Join(errs...)
}

// restoreLiveRunIfRunning makes an unfinished run visible to a later Drain,
// Resume or CloseLiveTranscription. A newer run for the same recording wins;
// the old one is never overwritten.
func (s *Service) restoreLiveRunIfRunning(id string, lt *LiveTranscriber) {
	if lt.allDoneClosed() {
		return
	}
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if _, exists := s.liveRuns[id]; !exists {
		s.liveRuns[id] = lt
	}
}

func (lt *LiveTranscriber) closeAll() error {
	var errs []error
	for cur := lt; cur != nil; cur = cur.before {
		if err := cur.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (lt *LiveTranscriber) waitAllDone(ctx context.Context) error {
	var errs []error
	for cur := lt; cur != nil; cur = cur.before {
		if err := cur.waitDone(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (lt *LiveTranscriber) allDoneClosed() bool {
	for cur := lt; cur != nil; cur = cur.before {
		if !cur.doneClosed() {
			return false
		}
	}
	return true
}

func (lt *LiveTranscriber) doneClosed() bool {
	if lt.done == nil {
		return true
	}
	select {
	case <-lt.done:
		return true
	default:
		return false
	}
}

func (lt *LiveTranscriber) waitDone(ctx context.Context) error {
	if lt.done == nil {
		return nil
	}
	select {
	case <-lt.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WriteAudio sends the PCM frame that starts at sample from of the recording,
// after a seek when it does not follow the last one. A job too far behind is not
// given it (the final pass has it) and goes on from a later one.
func (lt *LiveTranscriber) WriteAudio(ctx context.Context, from int64, pcm []byte) error {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	if lt.closed || lt.ending || lt.session == nil {
		return ErrQuiescing
	}
	lt.lastAudioAt = lt.s.now()
	if lt.ready && lt.sentTo-lt.ackedTo > liveAhead {
		if lt.behindAt.IsZero() {
			lt.behindAt = lt.lastAudioAt
		}
		return nil
	}
	lt.behindAt = time.Time{}
	if from != lt.sentTo {
		if err := lt.session.Send(ctx, wire.TranscriptionFrame{Type: wire.TFSeek, At: sampleSeconds(from)}); err != nil {
			return err
		}
		lt.ackedTo += from - lt.sentTo // what the seek passes over is not waited for
		// The skipped audio was never sent: do not count it as silence, and do
		// not let its phone segments count as new speech for this job.
		lt.contentAt = from
	}
	lt.sentTo = from + int64(len(pcm)/2)
	return lt.session.SendAudio(ctx, pcm)
}

// hung reports why the job is given up at now although its connection stands,
// "" while it is not, and when the next one may be opened: it never answered its
// start, or it takes no audio any more.
func (lt *LiveTranscriber) hung(now time.Time) (code string, redialAt time.Time) {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	switch {
	case lt.closed || lt.degraded || lt.ending:
	case !lt.ready && now.Sub(lt.openedAt) >= liveReadyWait:
		return problemUnavailable, now.Add(liveRedialWait)
	case !lt.behindAt.IsZero() && now.Sub(lt.behindAt) >= liveStall && now.Sub(lt.ackAt) >= liveStall:
		return problemFailed, lt.openedAt.Add(liveRedialWait)
	}
	return "", time.Time{}
}

// SweepIdleLiveTranscriptions is the live transcriptions' clock. It closes sessions that have received
// no audio past idleLimit (or awayIdleLimit when no phone or capture feed is attached),
// preventing unbounded provider silence billing after disconnect or pause; gives up jobs that hang;
// and has the phone's text fill in for recordings that are without the hub's sentences.
func (s *Service) SweepIdleLiveTranscriptions(ctx context.Context, now time.Time, hasAttached func(id string) bool, idleLimit, awayIdleLimit time.Duration) int {
	if idleLimit <= 0 {
		idleLimit = liveIdleDefault
	}
	if awayIdleLimit <= 0 {
		awayIdleLimit = liveAwayIdleDefault
	}
	isAttached := func(id string) bool { return s.hasActiveFeed(id) || (hasAttached != nil && hasAttached(id)) }
	var wg sync.WaitGroup // side by side: one slow service holds up no other recording
	s.liveMu.Lock()
	var expired []liveRunRef
	for id, lt := range s.liveRuns {
		if lt == nil {
			continue
		}
		lt.mu.Lock()
		last := lt.lastAudioAt
		closed := lt.closed
		lt.mu.Unlock()
		if closed {
			expired = append(expired, liveRunRef{id: id, lt: lt})
			continue
		}
		limit := awayIdleLimit
		if isAttached(id) {
			limit = idleLimit
		}
		if !last.IsZero() && now.Sub(last) >= limit {
			expired = append(expired, liveRunRef{id: id, lt: lt})
			continue
		}
		if code, redialAt := lt.hung(now); code != "" {
			wg.Go(func() {
				if lt.markDegraded(code, redialAt) {
					s.setLiveProblem(id, code, false) // also when the next job may be opened at once: it may hang too
				}
				_ = lt.Close()
			})
		}
	}
	s.liveMu.Unlock()
	if s.beforeIdleSweepClose != nil {
		s.beforeIdleSweepClose()
	}
	for _, run := range expired {
		wg.Go(func() { _ = s.closeLiveRunRef(ctx, run) })
	}
	wg.Wait()
	s.checkSpeaking(now)

	s.markMu.Lock()
	ids := slices.Collect(maps.Keys(s.liveMarks))
	s.markMu.Unlock()
	for _, id := range ids {
		// The silent-job check runs after each upload (DeviceUploaded), not on
		// the idle sweep: phone text arrives only with uploads.
		s.checkFallback(ctx, id, now, isAttached(id))
	}
	return len(expired)
}

// Close releases the upstream session at once. It is idempotent.
func (lt *LiveTranscriber) Close() error {
	lt.mu.Lock()
	shouldClose := !lt.closed || lt.closeFailed
	lt.closed = true
	sess := lt.session
	cancel := lt.cancel
	lt.mu.Unlock()
	// Cancellation unblocks Read even when the provider Close fails. A failed
	// Close remains retryable on a later drain; a successful one need not be
	// repeated.
	if cancel != nil {
		cancel()
	}
	if sess == nil || !shouldClose {
		return nil
	}
	err := sess.Close()
	lt.mu.Lock()
	lt.closeFailed = err != nil
	lt.mu.Unlock()
	return err
}

// Degraded reports whether the upstream stream broke and live mode degraded.
func (lt *LiveTranscriber) Degraded() bool {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	return lt.degraded
}

// Problem returns the standing problem code ("" when healthy).
func (lt *LiveTranscriber) Problem() string {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	return lt.problem
}

func (lt *LiveTranscriber) readLoop(ctx context.Context) {
	if lt.done != nil {
		defer lt.doneOnce.Do(func() { close(lt.done) })
	}
	for {
		lt.mu.Lock()
		sess := lt.session
		closed := lt.closed
		lt.mu.Unlock()
		if closed || sess == nil {
			return
		}
		frame, err := sess.Read(ctx)
		if err != nil {
			if ctx.Err() == nil {
				lt.drop()
			}
			return
		}
		lt.handleFrame(frame)
	}
}

// addUsage adds the seconds a live job was billed to what the recording keeps, for diagnostics only.
func (s *Service) addUsage(id string, seconds float64) {
	if docs, ok := s.docs.(interface {
		UpdateTranscription(context.Context, string, func(*docwriter.TranscriptionInfo) (bool, error)) error
	}); ok {
		_ = docs.UpdateTranscription(context.Background(), id, func(tr *docwriter.TranscriptionInfo) (bool, error) {
			tr.UsageSeconds += seconds
			return true, nil
		})
	}
}

func (lt *LiveTranscriber) handleFrame(frame wire.TranscriptionFrame) {
	switch frame.Type {
	case wire.TFReady:
		lt.mu.Lock()
		lt.ready, lt.ackAt = true, lt.s.now()
		lt.contentAt = lt.sentTo
		lt.exact = slices.Contains(frame.Features, wire.TranscriptionExactTimes)
		lt.mu.Unlock()
	case wire.TFAck:
		if frame.At == nil {
			return
		}
		lt.mu.Lock()
		lt.ackedTo, lt.ackAt = max(lt.ackedTo, int64(*frame.At*audioRate)), lt.s.now()
		lt.mu.Unlock()
	case wire.TFFlushed:
		if frame.At != nil {
			lt.flushed(*frame.At)
		}
	case wire.TFInterim:
		if frame.Start == nil || frame.Text == nil {
			return
		}
		lt.mu.Lock()
		lt.contentAt = lt.sentTo
		lt.mu.Unlock()
		lt.s.takeCaption(lt.id, *frame.Start, *frame.Text)
	case wire.TFSentence:
		sg := liveSegmentFromFrame(frame)
		if sg.Text == "" {
			return
		}
		lt.mu.Lock()
		exact := lt.exact
		lt.contentAt = lt.sentTo
		lt.mu.Unlock()
		lt.s.takeSentence(lt.id, heldSentence{sg, exact, lt})
	case wire.TFUsage:
		if more := frame.Seconds - lt.billed; more > 0 {
			lt.billed = frame.Seconds
			lt.s.addUsage(lt.id, more)
		}
	case wire.TFError:
		if !frame.Fatal {
			return // the job goes on
		}
		if code := problemOf(frame.Code); lt.markDegraded(code, lt.s.now().Add(liveRedialWait)) {
			lt.s.setLiveProblem(lt.id, code, true)
		}
		_ = lt.Close()
	case wire.TFEnd:
		// The host ended the job: its service is not the one chosen any more. Its
		// last sentences still come; the next audio opens a job of the one chosen.
		lt.mu.Lock()
		lt.ending, lt.replaced = true, true
		lt.mu.Unlock()
	case wire.TFDone:
		lt.drop()
	}
}

// drop closes a run whose connection ended. Unless it was told to end, the next
// audio opens a new job, at once when this one had lasted for liveRedialWait,
// else once that long has passed since it was opened: until then that is a
// problem. A service that keeps dropping jobs is thus dialed once a minute, not
// once a frame.
func (lt *LiveTranscriber) drop() {
	lt.mu.Lock()
	ending := lt.ending
	lt.mu.Unlock()
	redialAt := lt.openedAt.Add(liveRedialWait)
	if !ending && lt.markDegraded(problemFailed, redialAt) && redialAt.After(lt.s.now()) {
		lt.s.setLiveProblem(lt.id, problemFailed, false)
	}
	_ = lt.Close()
}

// markDegraded records that the run broke and when the next one may be opened,
// and reports whether it was the first to do so. How the run of a service no
// longer chosen ends says nothing of the one chosen now. The audio ranges already
// persisted through AudioStore remain the source for the final pass.
func (lt *LiveTranscriber) markDegraded(code string, redialAt time.Time) bool {
	return lt.markDegradedAt(code, redialAt, -1)
}

// markDegradedAt is markDegraded's locked body with one extra condition: when
// expectContentAt is non-negative, the content position must still equal it, so
// content that arrived while segments were read cancels the degradation.
func (lt *LiveTranscriber) markDegradedAt(code string, redialAt time.Time, expectContentAt int64) bool {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	if lt.closed || lt.degraded || lt.replaced ||
		(expectContentAt >= 0 && lt.contentAt != expectContentAt) {
		return false
	}
	lt.s.holdRedial(lt.id, redialAt) // before the run reads as broken: the next frame may come now
	lt.degraded = true
	lt.problem = code
	return true
}

func liveSegmentFromFrame(frame wire.TranscriptionFrame) liveSegment {
	sg := liveSegment{}
	if frame.Start != nil {
		sg.Start = *frame.Start
	}
	if frame.End != nil {
		sg.End = *frame.End
	}
	if frame.Text != nil {
		sg.Text = *frame.Text
	}
	return sg
}

// takeCaption keeps the latest caption and tells the listeners. There is none
// while Persona speaks, and only who brings the audio gets one while the role is
// off.
func (s *Service) takeCaption(id string, start float64, text string) {
	defer s.lockSentences(id)()
	if s.openSpan(id) != nil {
		return
	}
	ev := feedEvent{Type: "interim", Start: start, Text: text}
	if !s.attendedNow(id) {
		s.tellSource(id, ev)
		return
	}
	s.setInterim(id, start, text)
	s.broadcast(id, ev)
}

// attendedNow reports whether the role is not off at the live edge. One that
// cannot be read counts as off.
func (s *Service) attendedNow(id string) bool {
	docs, err := s.liveDocs()
	if docs == nil {
		return err == nil
	}
	role, err := docs.RoleAt(context.Background(), id, float64(s.liveMarkOf(id).edge)/audioRate)
	return err == nil && role != "off"
}

// storeSentence stores one sentence of the hub's and tells the listeners: that
// its sentences are back, when they were told otherwise, then the line, at its
// position in the live log. There is no line for one the phone's text said
// already, one said while the role was off and Persona's echo; assumed are
// speaking spans the timeline does not have. One of a service no longer chosen
// is only kept: the problem and the fallback are about the one chosen now. The
// caller holds the sentence lock.
func (s *Service) storeSentence(id string, h heldSentence, assumed ...docwriter.SpokenSpan) {
	sg := h.liveSegment
	at, err := s.appendLiveLine(context.Background(), id, h, assumed)
	if at >= 0 {
		s.broadcast(id, feedEvent{Type: "line", N: at, Start: sg.Start, End: sg.End, Text: sg.Text})
	}
	if err != nil && !h.run.wasReplaced() {
		s.setLiveProblem(id, problemPersist, false)
	}
}

// appendLiveLine adds sg to the stored live log and publishes what is stored
// then. The per-recording lock keeps this write ordered with HTTP live appends
// and uploads, and what it clears, with the listeners' word of it, before the
// problem of a service chosen meanwhile.
func (s *Service) appendLiveLine(ctx context.Context, id string, h heldSentence, assumed []docwriter.SpokenSpan) (at int, err error) {
	unlock := s.lockRecording(id)
	defer unlock()
	docs, err := s.liveDocs()
	if err != nil {
		return -1, err
	}
	told := false
	isBack := func() bool {
		back, was := s.liveIsBack(id, h.run)
		told = told || was
		return back
	}
	var l docwriter.Live
	back := false
	if docs == nil {
		l.Segments = append(toStored(s.liveLines(id)), docwriter.LiveSegment(h.liveSegment))
		at = len(l.Segments) - 1
	} else if l, at, back, err = docs.AppendHubLive(ctx, id, docwriter.LiveSegment(h.liveSegment), h.exact, isBack, assumed...); at < 0 && err != nil {
		return at, err
	}
	s.publishLive(id, l)
	if err == nil {
		isBack()
	}
	if back || told {
		s.broadcast(id, feedEvent{Type: "problem"})
	}
	return at, err
}

// broadcast tells everybody who follows recording id of one event.
func (s *Service) broadcast(id string, ev feedEvent) {
	s.tellSource(id, ev)
	s.emitEventSink(id, ev)
}

// tellSource writes one event to who brings recording id's audio: every open
// feed for id and the phone. It is best-effort: a slow or closed feed is removed
// by its own read loop.
func (s *Service) tellSource(id string, ev feedEvent) {
	s.feedMu.Lock()
	feeds := make([]*feedConn, 0, len(s.feeds))
	for f := range s.feeds {
		if f.id == id {
			feeds = append(feeds, f)
		}
	}
	s.feedMu.Unlock()
	for _, f := range feeds {
		// Fan-out writes must not emit to the sink per connection; broadcast
		// reports the event once for all of them.
		_ = f.writeJSONFrame(ev)
	}
	s.emitToSubscribers(id, ev)
}

// encodeTimeline is a small helper used by tests and future timeline apply.
func encodeTimeline(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

// Ensure livealgo is referenced for the final-pass merge semantics in
// transcribe_final.go; keep the import used here via the audio rate constant
// mirror.
var _ = livealgo.AudioRate

// feedSubscription is one in-process subscriber to a recording's live events.
type feedSubscription struct {
	id string
	fn func(FeedEvent)
}

// Subscribe registers fn for the recording's live events (line, interim,
// problem, error). The returned function removes the subscription; it is safe
// to call more than once. Callbacks run outside Service locks and must not
// block for long.
func (s *Service) Subscribe(id string, fn func(FeedEvent)) func() {
	if fn == nil {
		return func() {}
	}
	sub := &feedSubscription{id: id, fn: fn}
	s.subMu.Lock()
	if s.subs == nil {
		s.subs = map[string]map[*feedSubscription]struct{}{}
	}
	if s.subs[id] == nil {
		s.subs[id] = map[*feedSubscription]struct{}{}
	}
	s.subs[id][sub] = struct{}{}
	s.subMu.Unlock()
	return func() {
		s.subMu.Lock()
		if set := s.subs[id]; set != nil {
			delete(set, sub)
			if len(set) == 0 {
				delete(s.subs, id)
			}
		}
		s.subMu.Unlock()
	}
}

func (s *Service) emitToSubscribers(id string, ev FeedEvent) {
	s.subMu.RLock()
	set := s.subs[id]
	list := make([]*feedSubscription, 0, len(set))
	for sub := range set {
		list = append(list, sub)
	}
	s.subMu.RUnlock()
	for _, sub := range list {
		sub.fn(ev)
	}
}

// liveInterimState is the latest caption of a recording being transcribed,
// with the wall-clock time it arrived and a monotonic revision (milliseconds).
type liveInterimState struct {
	Start float64   `json:"start"`
	Text  string    `json:"text"`
	At    time.Time `json:"-"`
	Rev   int64     `json:"-"`
}

// LiveInterim is the exported alias of the latest caption state.
type LiveInterim = liveInterimState

// Interim returns the recording's latest caption, or nil.
func (s *Service) Interim(id string) *LiveInterim {
	s.subMu.RLock()
	st := s.interims[id]
	s.subMu.RUnlock()
	if st == nil {
		return nil
	}
	cp := *st
	return &cp
}

func (s *Service) setInterim(id string, start float64, text string) {
	now := time.Now().UTC()
	s.subMu.Lock()
	prev := s.interims[id]
	rev := now.UnixMilli()
	if prev != nil && prev.Rev >= rev {
		rev = prev.Rev + 1
	}
	s.interims[id] = &liveInterimState{Start: start, Text: text, At: now, Rev: rev}
	s.subMu.Unlock()
}

// ClearInterim forgets the recording's latest caption (a speaking span opened,
// the socket ended).
func (s *Service) ClearInterim(id string) {
	s.subMu.Lock()
	delete(s.interims, id)
	s.subMu.Unlock()
}

// IngestPhoneAudio forwards a durably stored phone PCM frame, which starts at
// sample from, to the recording's shared live transcription run. Persistent
// audio remains the source of truth; transcription failures only degrade the
// live view.
func (s *Service) IngestPhoneAudio(ctx context.Context, id string, from int64, pcm []byte) {
	s.writeLiveAudio(ctx, id, from, pcm)
}

// Problem returns the recording's standing transcription problem, "" when none.
func (s *Service) Problem(id string) string {
	s.liveMu.Lock()
	lt := s.liveRuns[id]
	s.liveMu.Unlock()
	if lt == nil {
		return ""
	}
	return lt.Problem()
}
