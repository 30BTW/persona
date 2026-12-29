package capturelive

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/kbport"
)

// oneRecordStore holds one recording's documents, as much of the store as the
// document writer needs to keep a meeting's live text.
type oneRecordStore struct {
	kbport.Store
	mu    sync.Mutex
	rev   int64
	parts map[kbdoc.DocKind][]byte
	files map[string][]byte
}

func (s *oneRecordStore) ReadSnapshot(_ context.Context, id kbdoc.DomainID, _ ...kbdoc.DocKind) (kbdoc.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rev == 0 {
		return kbdoc.Snapshot{}, &kbdoc.Error{Code: kbdoc.CodeNotFound}
	}
	snap := kbdoc.Snapshot{DomainID: id, Revision: s.rev}
	for kind, raw := range s.parts {
		snap.Parts = append(snap.Parts, kbdoc.DocPart{Kind: kind, Content: raw})
	}
	return snap, nil
}

func (s *oneRecordStore) ReadPart(_ context.Context, _ kbdoc.DomainID, kind kbdoc.DocKind) (kbdoc.DocPart, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.parts[kind] == nil {
		return kbdoc.DocPart{}, &kbdoc.Error{Code: kbdoc.CodeNotFound}
	}
	return kbdoc.DocPart{Kind: kind, Content: s.parts[kind]}, nil
}

func (s *oneRecordStore) Commit(_ context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.BaseRevision != s.rev {
		return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "base_revision"}
	}
	s.rev++
	for _, p := range c.Docs {
		s.parts[p.Kind] = p.Content
	}
	return kbdoc.CommitReceipt{DomainID: c.DomainID, Revision: s.rev}, nil
}

func (s *oneRecordStore) AuxRead(_ context.Context, _, file string) (bool, []byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, found := s.files[file]
	return found, raw, "", nil
}

func (s *oneRecordStore) AuxWrite(_ context.Context, _, file string, data []byte, _ string, _ bool) (string, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[file] = data
	return "", len(data), nil
}

// countedDocs is the real document writer, counting how often the fallback starts.
type countedDocs struct {
	*docwriter.Service
	starts int
}

func (d *countedDocs) StartLiveFallback(ctx context.Context, id string) (bool, error) {
	d.starts++
	return d.Service.StartLiveFallback(ctx, id)
}

// hangRig is a meeting whose audio comes at the speed it is said.
type hangRig struct {
	*liveRig
	docs  *countedDocs
	dials []time.Time // when each job was opened
	phone []segmentWire
}

func newHangRig(t *testing.T) *hangRig {
	t.Helper()
	docs := &countedDocs{Service: docwriter.New(&oneRecordStore{parts: map[kbdoc.DocKind][]byte{}, files: map[string][]byte{}})}
	r := &hangRig{liveRig: newLiveRig(t, &liveProvider{}, WithDocWriter(docs)), docs: docs}
	r.upload(t)
	return r
}

// live lets n seconds pass, each with its second of audio and a look of the sweep.
func (r *hangRig) live(t *testing.T, n int) {
	t.Helper()
	for range n {
		r.hear(1)
		if dials, _, _ := r.p.counts(); dials > len(r.dials) {
			r.dials = append(r.dials, r.s.now())
			r.job(t, dials-1)
		}
		r.p.mu.Lock()
		deaf := r.p.deaf
		r.p.mu.Unlock()
		for lt := storedLiveRun(r.s, "rec"); !deaf; <-time.After(time.Millisecond) {
			lt.mu.Lock()
			caughtUp := lt.ackedTo == lt.sentTo
			lt.mu.Unlock()
			if caughtUp {
				break
			}
		}
		r.pass(time.Second)
	}
}

// hang has the service keep its connections and acknowledge nothing from now on.
func (r *hangRig) hang() {
	r.p.mu.Lock()
	defer r.p.mu.Unlock()
	r.p.deaf = true
}

// upload stores the phone's whole text so far, with segs added.
func (r *hangRig) upload(t *testing.T, segs ...segmentWire) {
	t.Helper()
	r.phone = append(r.phone, segs...)
	rec := doJSON(t, r.s.Handler(), http.MethodPut, "/capture/recordings/rec", testToken, putRequest{
		Revision: int64(len(r.phone) + 1), StartedAt: r.s.now(), Device: "phone", Kind: "meeting", Transcription: "hub",
		Room: &roomWire{Attendance: "listener"}, Segments: r.phone,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("upload = %d %s", rec.Code, rec.Body)
	}
}

func (r *hangRig) wantState(t *testing.T, when, problem string, fallback bool, dials int) {
	t.Helper()
	st, err := r.docs.ReadRecordingState(context.Background(), "rec")
	if err != nil {
		t.Fatal(err)
	}
	if tr := st.Transcription; tr.Problem != problem || tr.Fallback != fallback {
		t.Fatalf("%s: problem = %q, fallback = %v; want %q, %v", when, tr.Problem, tr.Fallback, problem, fallback)
	}
	if len(r.dials) != dials {
		t.Fatalf("%s: %d jobs opened, want %d", when, len(r.dials), dials)
	}
}

// standing reads the stored problem/fallback without failing the test.
func (r *hangRig) standing() (problem string, fallback bool) {
	st, err := r.docs.ReadRecordingState(context.Background(), "rec")
	if err != nil || st.Transcription == nil {
		return "", false
	}
	return st.Transcription.Problem, st.Transcription.Fallback
}

func (r *hangRig) wantLog(t *testing.T, want ...string) {
	t.Helper()
	l, err := r.docs.ReadLiveDoc(context.Background(), "rec")
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, sg := range l.Segments {
		got = append(got, sg.Source+": "+sg.Text)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("live log = %q, want %q", got, want)
	}
}

// A service that keeps its connections but takes no audio is noticed a minute
// after it stopped, when another job may be opened at once. It is a problem all
// the same: the phone's text fills in, also when the next jobs hang too, until
// the hub's next sentence.
func TestAServiceThatHangsIsAProblemAtTheSpeedOfSpeech(t *testing.T) {
	for name, worked := range map[string]int{"from the first job's start": 0, "after 90 s that went well": 90} {
		t.Run(name, func(t *testing.T) {
			r := newHangRig(t)
			at := func(from, to int, text string) segmentWire {
				return segmentWire{Start: float64(worked + from), End: float64(worked + to), Text: text}
			}
			say := func(sg segmentWire) {
				r.p.session(t, len(r.dials)-1).frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: &sg.Start, End: &sg.End, Text: &sg.Text}
			}
			var log []string
			if worked > 0 {
				r.live(t, worked)
				say(segmentWire{Start: 0, End: 2, Text: "before it hung"})
				r.w.waitEvent(t, "line")
				log = append(log, "hub: before it hung")
			}
			r.hang()
			r.upload(t, at(10, 12, "the phone's first"))

			r.live(t, 60)
			r.wantState(t, "before it is given up", "", false, 1)
			r.live(t, 1)
			r.wantState(t, "given up", problemFailed, false, 1)
			r.live(t, 29)
			r.wantState(t, "29 s later, with the next job open", problemFailed, false, 2)
			r.wantLog(t, log...)
			r.live(t, 1)
			r.wantState(t, "30 s later", problemFailed, true, 2)
			log = append(log, "device: the phone's first")
			r.wantLog(t, log...)

			r.live(t, 40) // the second job was given up as well, and a third one opened
			r.wantState(t, "the next job hung too", problemFailed, true, 3)
			r.upload(t, at(70, 72, "the phone's second"))
			log = append(log, "device: the phone's second")
			r.wantLog(t, log...)
			if r.docs.starts != 1 {
				t.Errorf("the fallback was started %d times, want once", r.docs.starts)
			}
			for i := 1; i < len(r.dials); i++ {
				if apart := r.dials[i].Sub(r.dials[i-1]); apart < time.Minute {
					t.Errorf("jobs %d and %d were opened %s apart, want a minute at least", i, i+1, apart)
				}
			}

			say(at(70, 73, "the phone's second, as the hub heard it"))
			say(at(128, 130, "the hub is back"))
			r.wantProblem(t, problemFailed) // told once, however many jobs hung
			r.wantProblem(t, "")
			if ev := r.w.waitEvent(t, "line"); ev.N != len(log) || ev.Text != "the hub is back" {
				t.Errorf("line = %+v, want the hub's new sentence at %d", ev, len(log))
			}
			r.upload(t, at(128, 130, "back, as the phone heard it"), at(140, 142, "the phone's later"))
			r.wantState(t, "back", "", false, 3)
			r.wantLog(t, append(log, "hub: the hub is back")...)
		})
	}
}

// A job that keeps its connection and acknowledges every frame but sends no
// content is judged from the phone's text: once the audio sent since the last
// service content runs liveFallbackAfter, and the phone's segments starting
// after that content position total a full window of speech, the job ends as
// failed and the phone's text fills the log in the same sweep.
func TestAConnectedJobThatStopsProducingContentFallsBackFromPhoneText(t *testing.T) {
	r := newHangRig(t)
	r.live(t, 10)
	say := func(n int, start, end float64, text string) {
		sg := segmentWire{Start: start, End: end, Text: text}
		r.p.session(t, n).frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: &sg.Start, End: &sg.End, Text: &sg.Text}
	}
	say(0, 8, 10, "hub sentence")
	r.w.waitEvent(t, "line")

	// 20 s more audio with no content: the age gate is not met yet.
	r.live(t, 20)
	r.upload(t, segmentWire{Start: 11, End: 21, Text: "phone one"}, segmentWire{Start: 21, End: 31, Text: "phone two"})
	r.pass(time.Second)
	r.wantState(t, "20 s without content", "", false, 1)

	// 10 s more: the sent audio is 30 s past the last content, and the segments
	// after that position total 30 s of speech. The next sweep ends the job and
	// starts the fallback in the same moment.
	r.live(t, 10)
	r.upload(t, segmentWire{Start: 31, End: 41, Text: "phone three"})
	r.pass(time.Second)
	r.wantState(t, "30 s without content", problemFailed, true, 1)
	waitClosed(t, r.p.session(t, 0))
	r.wantLog(t,
		"hub: hub sentence",
		"device: phone one",
		"device: phone two",
		"device: phone three",
	)
	if r.docs.starts != 1 {
		t.Fatalf("the fallback started %d times, want once", r.docs.starts)
	}

	// The redial wait is unchanged: no second job before liveRedialWait after
	// the first job was opened.
	redialAt := r.s.liveMarkOf("rec").redialAt
	for r.s.now().Add(time.Second).Before(redialAt) {
		r.clock.add(time.Second)
		r.hear(1)
	}
	r.pass(time.Second) // a sweep at the wait closes the old run, but dials nothing
	if dials, _, _ := r.p.counts(); dials != 1 {
		t.Fatalf("jobs opened = %d before the redial wait, want 1", dials)
	}
	r.hear(1) // exactly at the wait: the next audio opens the chosen service
	r.job(t, 1)
	r.dials = append(r.dials, r.s.now())

	// The hub's sentence clears the problem and the fallback. One already
	// covered by the phone's text joins no duplicate line; a later one does.
	say(1, 33, 39, "phone three, as the hub heard it")
	r.wantProblem(t, problemFailed)
	r.wantProblem(t, "")
	r.wantLog(t,
		"hub: hub sentence",
		"device: phone one",
		"device: phone two",
		"device: phone three",
	)
	say(1, 42, 44, "hub is back")
	ev := r.w.waitEvent(t, "line")
	if ev.N != 4 || ev.Text != "hub is back" {
		t.Fatalf("line = %+v, want the hub's new sentence at 4", ev)
	}
	r.pass(time.Second)
	r.wantState(t, "recovered", "", false, 2)
}

// Nobody speaks and the phone uploads no new text: a connected, acknowledging
// job is not given up, and an echo segment (Persona's own answer heard again)
// is not evidence of the meeting's text either.
func TestNoPhoneTextMeansNoSilentJobFailure(t *testing.T) {
	r := newHangRig(t)
	r.live(t, 40)
	r.upload(t, segmentWire{Start: 30, End: 40, Text: "Persona said it", Echo: true})
	r.live(t, 50)
	r.wantState(t, "no phone text", "", false, 1)
	if dials, open, _ := r.p.counts(); dials != 1 || open != 1 {
		t.Fatalf("dials = %d, open = %d, want the one job still connected", dials, open)
	}
}

// A service that keeps receiving audio and sending captions keeps the job
// healthy even when every caption carries the same fixed start: the rule
// measures content events against the audio sent since, not the caption's own
// start position.
func TestContinuousSpeechWithAFixedCaptionStartIsNotGivenUp(t *testing.T) {
	r := newHangRig(t)
	for i := range 45 {
		r.live(t, 1)
		start, text := 1.0, "caption"
		r.p.session(t, 0).frames <- wire.TranscriptionFrame{Type: wire.TFInterim, Start: &start, Text: &text}
		r.w.waitEvent(t, "interim")
		switch i {
		case 30: // 31 s: the phone's 15 s segment ends at 31
			r.upload(t, segmentWire{Start: 16, End: 31, Text: "phone one"})
		case 44:
			r.upload(t, segmentWire{Start: 31, End: 45, Text: "phone two"})
		}
	}
	r.wantState(t, "captions keep coming", "", false, 1)
}

// After a long silence, a short phone segment arriving before the service's
// first caption of new speech must not trigger: duration is summed, and a gap
// between the phone position and the last content position is not speech.
func TestShortSegmentAfterALongGapIsNotGivenUp(t *testing.T) {
	r := newHangRig(t)
	r.live(t, 10)
	sg := segmentWire{Start: 8, End: 10, Text: "hub sentence"}
	r.p.session(t, 0).frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: &sg.Start, End: &sg.End, Text: &sg.Text}
	r.w.waitEvent(t, "line")

	r.live(t, 58) // the room is silent; audio still goes out to 68 s
	r.upload(t, segmentWire{Start: 68, End: 70, Text: "first words back"})
	r.pass(time.Second)
	r.wantState(t, "only 2 s of new speech", "", false, 1)

	// The service's caption arrives a second or two late; it advances the
	// content position again.
	start, text := 68.0, "first words back"
	r.p.session(t, 0).frames <- wire.TranscriptionFrame{Type: wire.TFInterim, Start: &start, Text: &text}
	r.w.waitEvent(t, "interim")
	r.pass(time.Second)
	r.wantState(t, "caption caught up", "", false, 1)
}

// A service that lags the live edge by 40 s but keeps emitting sentences is
// not given up: each sentence counts as content at the audio edge reached.
func TestALaggingJobThatKeepsSentencesIsNotGivenUp(t *testing.T) {
	r := newHangRig(t)
	r.live(t, 60) // silent for a minute; no phone text yet, so nothing can trigger
	for i := range 12 {
		r.live(t, 5)
		end := float64(60 + (i+1)*5 - 40)
		sg := segmentWire{Start: end - 2, End: end, Text: "lagging hub sentence"}
		r.p.session(t, 0).frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: &sg.Start, End: &sg.End, Text: &sg.Text}
		r.w.waitEvent(t, "line")
		r.upload(t, segmentWire{Start: end + 35, End: end + 40, Text: "phone text"})
	}
	r.pass(time.Second)
	r.wantState(t, "sentences keep coming", "", false, 1)
}

// A service switch opens a new job whose content position starts at the audio
// edge then: old phone text is not new speech for it. The new job can still
// be given up once it goes silent and new phone segments total 30 s.
func TestANewJobIgnoresOldPhoneTextButCanStillHang(t *testing.T) {
	r := newHangRig(t)
	r.live(t, 30)
	sg := segmentWire{Start: 28, End: 30, Text: "hub sentence"}
	r.p.session(t, 0).frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: &sg.Start, End: &sg.End, Text: &sg.Text}
	r.w.waitEvent(t, "line")
	r.upload(t, segmentWire{Start: 5, End: 35, Text: "old phone text"})

	// The host ends the job to choose another service (TFEnd, no failure).
	if err := r.s.CloseLiveTranscription(context.Background(), "rec"); err != nil {
		t.Fatal(err)
	}
	r.live(t, 30) // opens job 1 from the edge; it stays silent
	r.wantState(t, "new job, old text", "", false, 2)
	if at := r.p.session(t, 1).frame(t, wire.TFStart).At; at == nil || *at != 30 {
		t.Fatalf("new job start = %v, want 30 s at the recording edge", at)
	}

	// Continue silent audio until the new job is a full window past its own
	// content position; the old segment still starts before that position.
	lt := storedLiveRun(r.s, "rec")
	for range 35 {
		if float64(lt.sentTo-lt.contentAt)/audioRate >= 31 {
			break
		}
		r.hear(1)
		r.pass(time.Second)
		if p, on := r.standing(); p != "" || on {
			break
		}
	}
	r.wantState(t, "old text still excluded", "", false, 2)

	pos := float64(lt.contentAt) / audioRate
	r.upload(t, segmentWire{Start: pos + 1, End: pos + 31, Text: "new phone speech"})
	r.pass(time.Second)
	r.wantState(t, "new job silent", problemFailed, true, 2)
}

// Pausing the uplink does not move the recording coordinate, and reconnecting
// opens the new job at the edge the phone resumes from: segments already
// uploaded stay behind the content position.
func TestPauseAndReconnectKeepTheRecordingCoordinates(t *testing.T) {
	t.Run("pause and resume", func(t *testing.T) {
		r := newHangRig(t)
		r.live(t, 10)
		sg := segmentWire{Start: 8, End: 10, Text: "hub sentence"}
		r.p.session(t, 0).frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: &sg.Start, End: &sg.End, Text: &sg.Text}
		r.w.waitEvent(t, "line")

		r.pass(5 * time.Second) // paused: no audio is sent, the edge does not move
		r.live(t, 30)           // resumed at the same recording clock, now 40 s
		r.upload(t, segmentWire{Start: 11, End: 41, Text: "after the pause"})
		r.pass(time.Second)
		r.wantState(t, "resumed speech", problemFailed, true, 1)
	})

	t.Run("reconnect opens at the edge", func(t *testing.T) {
		r := newHangRig(t)
		r.live(t, 10)
		sg := segmentWire{Start: 8, End: 10, Text: "hub sentence"}
		r.p.session(t, 0).frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: &sg.Start, End: &sg.End, Text: &sg.Text}
		r.w.waitEvent(t, "line")

		// The phone is gone past the away idle limit: the job is closed as idle.
		r.clock.add(11 * time.Second)
		if closed := r.s.SweepIdleLiveTranscriptions(context.Background(), r.s.now(), func(string) bool { return false }, time.Minute, 10*time.Second); closed != 1 {
			t.Fatalf("closed = %d idle runs, want 1", closed)
		}
		r.live(t, 30) // reconnect: a new job starts at the 10 s edge
		if at := r.p.session(t, 1).frame(t, wire.TFStart).At; at == nil || *at != 10 {
			t.Fatalf("reconnected job start = %v, want 10 s", at)
		}
		lt := storedLiveRun(r.s, "rec")
		for range 35 {
			if float64(lt.sentTo-lt.contentAt)/audioRate >= 31 {
				break
			}
			r.hear(1)
			r.pass(time.Second)
			if p, on := r.standing(); p != "" || on {
				break
			}
		}
		pos := float64(lt.contentAt) / audioRate
		r.upload(t,
			segmentWire{Start: 5, End: 15, Text: "old before reconnect"},
			segmentWire{Start: pos + 1, End: pos + 31, Text: "new after reconnect"},
		)
		r.pass(time.Second)
		r.wantState(t, "reconnected", problemFailed, true, 2)
	})
}

// A disconnected uplink keeps its own waiting path: phone text ahead does not
// make the silent-job rule end the run while nothing is attached.
func TestDisconnectedUplinkKeepsItsDownFallbackPath(t *testing.T) {
	r := newHangRig(t)
	r.live(t, 10)
	sg := segmentWire{Start: 8, End: 10, Text: "hub sentence"}
	r.p.session(t, 0).frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: &sg.Start, End: &sg.End, Text: &sg.Text}
	r.w.waitEvent(t, "line")

	r.away = true
	r.upload(t, segmentWire{Start: 12, End: 40, Text: "phone text"})
	r.pass(0) // anchor downAt now
	r.pass(29 * time.Second)
	r.wantState(t, "uplink down 29 s", "", false, 1)
	r.pass(time.Second)
	r.wantState(t, "uplink down 30 s", "", true, 1)
	if dials, open, _ := r.p.counts(); dials != 1 || open != 1 {
		t.Fatalf("dials = %d, open = %d; the down path must not end the connected job", dials, open)
	}
}

// A seek skips audio that is never sent to the job: that span must not count as
// silence, and phone text inside it must not be evidence. Real silence after the
// seek still trips once 30 s of new audio and new segments accumulate.
func TestSeekDoesNotCountSkippedAudioAsSilence(t *testing.T) {
	r := newHangRig(t)
	r.live(t, 10)
	sg := segmentWire{Start: 8, End: 10, Text: "hub sentence"}
	r.p.session(t, 0).frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: &sg.Start, End: &sg.End, Text: &sg.Text}
	r.w.waitEvent(t, "line")
	r.live(t, 19) // edge 29 s, no content since 10 s

	// Phone text inside the span the upcoming seek skips.
	r.upload(t, segmentWire{Start: 12, End: 42, Text: "text in the skipped span"})

	seek := func(fromSec float64) {
		r.s.writeLiveAudio(context.Background(), "rec", int64(fromSec*audioRate), make([]byte, audioRate*2))
		r.pos = int64((fromSec + 1) * audioRate)
	}
	seek(40) // jump over 11 s; content position resets to 40 s
	r.pass(time.Second)
	r.wantState(t, "after the seek", "", false, 1)

	r.live(t, 30) // 41 s to 71 s of real audio, still no service content
	r.upload(t, segmentWire{Start: 41, End: 71, Text: "new speech after seek"})
	r.pass(time.Second)
	r.wantState(t, "silence after the seek", problemFailed, true, 1)
}

// Content arriving while ReadSegments is in flight cancels the degradation:
// the content position is rechecked under the same lock that would mark the
// run, and the connection is left open.
func TestContentArrivingDuringSegmentReadCancelsTheFailure(t *testing.T) {
	for _, interim := range []bool{false, true} {
		name := "sentence"
		if interim {
			name = "caption"
		}
		t.Run(name, func(t *testing.T) {
			r := newLiveRig(t, &liveProvider{})
			r.hear(1)
			r.job(t, 0)
			r.s.DeviceUploaded(context.Background(), "rec") // create the mark
			for range 31 {
				r.hear(1)
				r.pass(time.Second)
			}
			r.docs.segments = []docwriter.Segment{{Start: 2, End: 32, Text: "new speech"}}

			sess := r.p.session(t, 0)
			r.docs.readHook = func() {
				frame := wire.TranscriptionFrame{Type: wire.TFSentence}
				if interim {
					frame.Type = wire.TFInterim
				}
				start, text := 30.0, "late content"
				frame.Start, frame.Text = &start, &text
				sess.frames <- frame
				if interim {
					r.w.waitEvent(t, "interim")
				} else {
					r.w.waitEvent(t, "line")
				}
			}
			r.pass(time.Second)
			r.docs.readHook = nil

			if problem, fallback, starts := r.docs.standing(); problem != "" || fallback || starts != 0 {
				t.Fatalf("problem=%q fallback=%v starts=%d; want no failure", problem, fallback, starts)
			}
			select {
			case <-sess.closed:
				t.Fatal("the job connection was closed after content arrived")
			default:
			}
		})
	}
}

// The rule is driven by the real sweep with random phone segments, captions,
// sentences, cold audio and service switches. The oracle is the recording
// clock and the segments the test itself uploaded: content within the last
// 30 sent seconds, or no new speech, must never trip it; continuous speech
// with no content and 30 s of new segments must trip it.
func TestSilentJobRulePropertyThroughTheSweep(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		r := newLiveRig(t, &liveProvider{})
		r.hear(1)
		r.job(t, 0)
		docs := r.docs
		var segs []docwriter.Segment
		edge := 0 // seconds of audio sent
		contentAt := 0.0
		newJob := func() {
			if err := r.s.CloseLiveTranscription(context.Background(), "rec"); err != nil {
				rt.Fatalf("close: %v", err)
			}
			r.hear(1)
			edge++
			r.job(t, len(r.p.sessions)-1)
			contentAt = float64(edge) // ready initializes the content position
		}
		upload := func() {
			n := rapid.IntRange(1, 3).Draw(rt, "segments")
			for range n {
				start := float64(rapid.IntRange(0, edge).Draw(rt, "start"))
				dur := float64(rapid.IntRange(1, 20).Draw(rt, "duration"))
				text := "speech"
				segs = append(segs, docwriter.Segment{Start: start, End: start + dur, Text: text})
			}
			docs.segments = slices.Clone(segs)
			r.s.DeviceUploaded(context.Background(), "rec")
		}
		sendContent := func(interim bool) {
			sess := r.p.session(t, len(r.p.sessions)-1)
			sg := segmentWire{Start: 1, End: 2, Text: "content"}
			if interim {
				sess.frames <- wire.TranscriptionFrame{Type: wire.TFInterim, Start: &sg.Start, Text: &sg.Text}
			} else {
				sess.frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: &sg.Start, End: &sg.End, Text: &sg.Text}
			}
			r.w.waitEvent(t, map[bool]string{true: "interim", false: "line"}[interim])
			contentAt = float64(edge)
		}
		seek := func() {
			delta := int64(rapid.IntRange(5, 20).Draw(rt, "seek-seconds"))
			from := int64(edge)*audioRate + delta*audioRate
			r.s.writeLiveAudio(context.Background(), "rec", from, make([]byte, audioRate*2))
			edge = int(from/audioRate) + 1
			r.pos = int64(edge) * audioRate
			contentAt = float64(from / audioRate) // the skipped span is not silence
		}

		upload() // create the mark and the first phone text
		for step := range 80 {
			age := float64(edge) - contentAt
			newSpeech := 0.0
			for _, sg := range segs {
				if sg.Text != "" && !sg.Echo && sg.Start > contentAt && sg.End > sg.Start {
					newSpeech += sg.End - sg.Start
				}
			}
			due := age >= liveFallbackAfter.Seconds() && newSpeech >= liveFallbackAfter.Seconds()

			action := rapid.IntRange(0, 6).Draw(rt, "action")
			switch action {
			case 0, 1: // audio of a cold room, or simply the next second
				r.hear(1)
				edge++
			case 2:
				sendContent(true)
			case 3:
				sendContent(false)
			case 4:
				if step > 0 {
					newJob()
				}
				upload()
			case 5: // jump over audio the service never received
				seek()
			default: // content arrives while ReadSegments is in flight
				if due {
					docs.readHook = func() {
						sendContent(rapid.IntRange(0, 1).Draw(rt, "race-interim") == 0)
					}
				}
			}
			r.pass(time.Second)
			docs.readHook = nil

			age = float64(edge) - contentAt
			newSpeech = 0.0
			for _, sg := range segs {
				if sg.Text != "" && !sg.Echo && sg.Start > contentAt && sg.End > sg.Start {
					newSpeech += sg.End - sg.Start
				}
			}
			problem, fallback, _ := docs.standing()
			due = age >= liveFallbackAfter.Seconds() && newSpeech >= liveFallbackAfter.Seconds()
			if fallback || problem == problemFailed {
				if !due {
					rt.Fatalf("tripped with age %.0f s and new speech %.0f s (step %d)", age, newSpeech, step)
				}
				return // the rule fired exactly when due; recovery is covered elsewhere
			}
			if due {
				rt.Fatalf("not tripped although age %.0f s and new speech %.0f s (step %d)", age, newSpeech, step)
			}
		}
	})
}
