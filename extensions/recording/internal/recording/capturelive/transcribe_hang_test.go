package capturelive

import (
	"context"
	"encoding/json"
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
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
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
	starts       int
	meetingReads int
	readHook     func()
}

func (d *countedDocs) StartLiveFallback(ctx context.Context, id string) (bool, error) {
	d.starts++
	return d.Service.StartLiveFallback(ctx, id)
}

func (d *countedDocs) MeetingSpeechSegments(ctx context.Context, id string, after float64) ([]docwriter.Segment, error) {
	d.meetingReads++
	if d.readHook != nil {
		d.readHook()
	}
	return d.Service.MeetingSpeechSegments(ctx, id, after)
}

// hangRig is a meeting whose audio comes at the speed it is said.
type hangRig struct {
	*liveRig
	docs    *countedDocs
	dials   []time.Time // when each job was opened
	phone   []segmentWire
	settled float64 // the last mark settle sent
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

// upload stores the phone's whole text so far, with segs appended.
func (r *hangRig) upload(t *testing.T, segs ...segmentWire) {
	t.Helper()
	r.uploadDevice(t, "listener", "", segs...)
}

// uploadDevice persists through the real document writer and invokes the
// exported DeviceUploaded path (the public PUT route's post-unlock check),
// instead of the internal /capture PUT handler.
func (r *hangRig) uploadDevice(t *testing.T, attendance, timeline string, segs ...segmentWire) {
	t.Helper()
	r.phone = append(r.phone, segs...)
	up := materialalgo.Upload{
		Revision: int64(len(r.phone) + 1), StartedAt: r.s.now(), Device: "phone", Kind: "meeting",
	}
	for _, sg := range r.phone {
		up.Segments = append(up.Segments, materialalgo.Segment{Start: sg.Start, End: sg.End, Text: sg.Text, Echo: sg.Echo})
	}
	room := &docwriter.RoomUpload{Attendance: attendance}
	req := docwriter.PutRecordingRequest{
		ID: docwriter.RecordID("rec"), Upload: up, Transcription: "hub",
		Attendance: attendance, Room: room,
	}
	if _, err := r.docs.PutRecording(context.Background(), req); err != nil {
		t.Fatalf("PutRecording: %v", err)
	}
	if timeline != "" {
		if tl, ok := docwriter.ParseTimeline(json.RawMessage(timeline)); ok {
			if err := r.docs.MergeTranscriptionTimeline(context.Background(), "rec", &tl); err != nil {
				t.Fatalf("MergeTranscriptionTimeline: %v", err)
			}
		}
	}
	r.s.DeviceUploaded(context.Background(), "rec")
}

// uploadTimeline stores the whole text with the given room attendance and
// timeline JSON (speaking spans / role changes).
func (r *hangRig) uploadTimeline(t *testing.T, attendance, timeline string, segs ...segmentWire) {
	t.Helper()
	r.phone = append(r.phone, segs...)
	req := putRequest{
		Revision: int64(len(r.phone) + 1), StartedAt: r.s.now(), Device: "phone", Kind: "meeting", Transcription: "hub",
		Room: &roomWire{Attendance: attendance}, Segments: r.phone,
	}
	if timeline != "" {
		req.Timeline = json.RawMessage(timeline)
	}
	rec := doJSON(t, r.s.Handler(), http.MethodPut, "/capture/recordings/rec", testToken, req)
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

type tickTB interface {
	Helper()
	Fatalf(format string, args ...any)
}

// liveTick feeds one second, waits for the job to acknowledge it (so the
// backpressure/hung rule is not reached by a fast test loop), and runs a sweep.
func liveTick(tb tickTB, r *liveRig) {
	tb.Helper()
	r.hear(1)
	lt := storedLiveRun(r.s, "rec")
	for {
		lt.mu.Lock()
		caughtUp := lt.ackedTo >= lt.sentTo || lt.closed || lt.degraded
		lt.mu.Unlock()
		if caughtUp {
			break
		}
		select {
		case <-time.After(time.Millisecond):
		case <-time.After(5 * time.Second):
			tb.Fatalf("the test job never caught up its acknowledgements")
		}
	}
	r.pass(time.Second)
}

// The silent-job check is upload-driven: a quiet sweep reads no upload, and each
// upload triggers at most one meeting-segment read.
func TestSilentCheckRunsOncePerUploadNotOnTheSweep(t *testing.T) {
	r := newLiveRig(t, &liveProvider{})
	r.hear(1)
	r.job(t, 0)
	docs := r.docs

	// 31 s of audio with no upload yet: no mark, and nothing is read.
	for range 31 {
		liveTick(t, r)
	}
	if docs.meetingReads != 0 {
		t.Fatalf("reads before the first upload = %d, want 0", docs.meetingReads)
	}

	docs.segments = []docwriter.Segment{{Start: 2, End: 4, Text: "short words"}}
	r.s.DeviceUploaded(context.Background(), "rec")
	if docs.meetingReads != 1 {
		t.Fatalf("reads after the first upload = %d, want 1", docs.meetingReads)
	}

	// Ten minutes of quiet room with audio still flowing and no new upload.
	for range 600 {
		liveTick(t, r)
	}
	if docs.meetingReads != 1 {
		t.Fatalf("reads after 10 minutes without uploads = %d, want 1", docs.meetingReads)
	}

	docs.segments = []docwriter.Segment{{Start: 2, End: 4, Text: "short words"}}
	r.s.DeviceUploaded(context.Background(), "rec")
	if docs.meetingReads != 2 {
		t.Fatalf("reads after the second upload = %d, want 2", docs.meetingReads)
	}
	r.pass(time.Second)
	r.pass(time.Second)
	if docs.meetingReads != 2 {
		t.Fatalf("sweeps read %d times after the upload, want no more than 2", docs.meetingReads)
	}
}

// Speech Persona says but the phone does not mark Echo is excluded through the
// speaking timeline, and speech while the role is off is excluded too.
func TestTimelineEchoAndOffRoleAreNotMeetingSpeech(t *testing.T) {
	spanText := "Persona speaks this answer now"
	t.Run("timeline echo", func(t *testing.T) {
		r := newHangRig(t)
		r.live(t, 10)
		sg := segmentWire{Start: 8, End: 10, Text: "hub sentence"}
		r.p.session(t, 0).frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: &sg.Start, End: &sg.End, Text: &sg.Text}
		r.w.waitEvent(t, "line")
		r.live(t, 30) // 40 s sent, content position at 10 s

		timeline := `{"speaking":[{"start":10,"end":50,"text":"` + spanText + `"}]}`
		r.uploadDevice(t, "listener", timeline, segmentWire{Start: 11, End: 51, Text: spanText})
		r.pass(time.Second)
		r.wantState(t, "timeline echo excluded", "", false, 1)
	})

	t.Run("role off", func(t *testing.T) {
		r := newHangRig(t)
		r.live(t, 10)
		sg := segmentWire{Start: 8, End: 10, Text: "hub sentence"}
		r.p.session(t, 0).frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: &sg.Start, End: &sg.End, Text: &sg.Text}
		r.w.waitEvent(t, "line")
		r.live(t, 30)

		r.uploadDevice(t, "off", "", segmentWire{Start: 11, End: 51, Text: "spoken while off"})
		r.pass(time.Second)
		r.wantState(t, "off role excluded", "", false, 1)
	})
}

// Lines whose times say nothing of how long they took neither fill the window of
// speech nor take from it, and join the live log like any other.
func TestLinesOfNoLengthAddNoSpeechButJoinTheLog(t *testing.T) {
	r := newHangRig(t)
	r.live(t, 10)
	sg := segmentWire{Start: 8, End: 10, Text: "hub sentence"}
	r.p.session(t, 0).frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: &sg.Start, End: &sg.End, Text: &sg.Text}
	r.w.waitEvent(t, "line")
	r.live(t, 40)

	r.upload(t,
		segmentWire{Start: 11, End: 40, Text: "29 s of speech"},
		segmentWire{Start: 41, End: 41, Text: "words of no length"},
		segmentWire{Start: 45, End: 42, Text: "words that end before they start"},
	)
	r.wantState(t, "29 s of speech", "", false, 1)
	r.upload(t, segmentWire{Start: 46, End: 47, Text: "the 30th second"})
	r.wantState(t, "30 s of speech", problemFailed, true, 1)
	r.wantLog(t,
		"hub: hub sentence",
		"device: 29 s of speech",
		"device: words of no length",
		"device: words that end before they start",
		"device: the 30th second",
	)
}

// silentModel is what the silent-job rule may go by, kept by the test itself. All
// positions are recording seconds.
type silentModel struct {
	sent    float64       // the end of the audio the job was given
	content float64       // where the audio stood at the job's last content, or where a seek went
	phone   []segmentWire // everything the phone uploaded
	roles   []roleChange  // in time order; the meeting begins as a listener's
	said    []segmentWire // what Persona said, in time order and never overlapping
}

type roleChange struct {
	at  float64
	off bool
}

// meetings reports whether sg is the meeting's own words: not marked as an echo
// by the phone, said while the role was not off, and not what Persona was saying
// within half a second of then.
func (m *silentModel) meetings(sg segmentWire) bool {
	off := false
	for _, c := range m.roles {
		if c.at <= sg.End {
			off = c.off
		}
	}
	echoed := slices.ContainsFunc(m.said, func(a segmentWire) bool {
		return a.Text == sg.Text && sg.End >= a.Start-0.5 && sg.Start <= a.End+0.5
	})
	return !sg.Echo && !off && !echoed
}

// judge applies the rule: 30 s of audio since the last content, and 30 s of the
// meeting's words that began after it. excluded reports that only whose words
// they are keeps the job.
func (m *silentModel) judge() (due, excluded bool) {
	var all, own float64
	for _, sg := range m.phone {
		if sg.Start <= m.content {
			continue
		}
		all += sg.End - sg.Start
		if m.meetings(sg) {
			own += sg.End - sg.Start
		}
	}
	full := m.sent-m.content >= 30
	return full && own >= 30, full && all >= 30 && own < 30
}

// settle waits until the job's reader is through with every frame sent so far.
func (r *hangRig) settle(t *testing.T) {
	t.Helper()
	r.settled++
	mark := r.settled
	r.p.session(t, 0).frames <- wire.TranscriptionFrame{Type: wire.TFFlushed, At: &mark}
	lt := storedLiveRun(r.s, "rec")
	for deadline := time.Now().Add(5 * time.Second); ; <-time.After(time.Millisecond) {
		lt.mu.Lock()
		done := lt.settled >= mark
		lt.mu.Unlock()
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the job's frames were not read")
		}
	}
}

// send gives the job n seconds of audio at once from second from on, and lets
// that time pass.
func (r *hangRig) send(t *testing.T, from float64, n int) {
	t.Helper()
	r.s.writeLiveAudio(context.Background(), "rec", int64(from*audioRate), make([]byte, n*audioRate*2))
	r.settle(t)
	r.pass(time.Duration(n) * time.Second)
}

// say has the service send a sentence or a caption.
func (r *hangRig) say(t *testing.T, typ string, start, end float64) {
	t.Helper()
	text := "the hub's words"
	f := wire.TranscriptionFrame{Type: typ, Start: &start, Text: &text}
	if typ == wire.TFSentence {
		f.End = &end
	}
	r.p.session(t, 0).frames <- f
	r.settle(t)
}

// Any order of audio, uploads, content, seeks, role changes and Persona's own
// answers: an upload ends the job exactly when the rule, applied by a model that
// asks nothing of the code under test, says so; nothing else ends it or reads the
// phone's text; and content that comes while that text is read keeps the job.
func TestSilentJobPropertyOnUpload(t *testing.T) {
	const (
		audio   = "audio"
		upload  = "upload"
		content = "content"
		seek    = "seek"
		role    = "role"
		answer  = "answer"
	)
	// How often each is drawn, so that 30 s without content are common, and so are
	// answers the phone heard.
	actions := []string{audio, upload, answer, audio, upload, audio, upload, role, answer, audio, upload, content, seek}
	answers := []string{"rain is likely tomorrow", "flight nine boards at gate six"}
	texts := append(slices.Clone(answers), "we should ship it on monday", "who has the budget")
	var triggered, excluded, raced int
	rapid.Check(t, func(rt *rapid.T) {
		// Quarter seconds add up exactly.
		seconds := func(most float64, what string) float64 {
			return float64(rapid.IntRange(0, int(most*4)).Draw(rt, what)) / 4
		}
		contentType := rapid.SampledFrom([]string{wire.TFSentence, wire.TFInterim})
		r := newHangRig(t)
		m := &silentModel{}
		r.hear(1)
		r.job(t, 0)
		r.say(t, wire.TFInterim, 0, 0) // the job's first content, once it has the first second
		m.sent, m.content = 1, 1
		job := r.p.session(t, 0)
		check := func(after string, due bool) {
			problem, fallback := r.standing()
			closed := false
			select {
			case <-job.closed:
				closed = true
			default:
			}
			if (problem == problemFailed) != due || (problem != "") != due || fallback != due || closed != due {
				rt.Fatalf("after %s: problem = %q, fallback = %v, closed = %v; want given up = %v\nmodel: %+v", after, problem, fallback, closed, due, *m)
			}
		}

		for range rapid.IntRange(15, 60).Draw(rt, "steps") {
			action := rapid.SampledFrom(actions).Draw(rt, "action")
			reads := r.docs.meetingReads
			switch action {
			case audio:
				n := 20 - rapid.IntRange(0, 19).Draw(rt, "audio short of 20 s")
				r.send(t, m.sent, n)
				m.sent += float64(n)
			case seek:
				m.content = m.sent + 0.25 + seconds(30, "skipped")
				r.send(t, m.content, 1)
				m.sent = m.content + 1
			case content:
				start := m.sent - seconds(m.sent, "content from")
				r.say(t, contentType.Draw(rt, "content"), start, m.sent)
				m.content = m.sent
			case role:
				word := rapid.SampledFrom([]string{"listener", "off", "listener"}).Draw(rt, "role")
				if err := r.docs.MergeTranscriptionTimeline(context.Background(), "rec", &docwriter.MeetingTimeline{
					Roles: []docwriter.TimelineRole{{At: m.sent, Attendance: word}}}); err != nil {
					t.Fatal(err)
				}
				m.roles = append(m.roles, roleChange{at: m.sent, off: word == "off"})
			case answer:
				free := 0.0 // Persona says one thing at a time
				if len(m.said) > 0 {
					free = m.said[len(m.said)-1].End + 0.25
				}
				if free >= m.sent {
					continue
				}
				longest := min(m.sent-free, 20)
				a := segmentWire{Start: m.sent - longest + seconds(longest, "answer short of the longest"), End: m.sent, Text: rapid.SampledFrom(answers).Draw(rt, "answer text")}
				if err := r.docs.MergeTranscriptionTimeline(context.Background(), "rec", &docwriter.MeetingTimeline{
					Speaking: []docwriter.SpokenSpan{{Start: a.Start, End: a.End, Text: a.Text}}}); err != nil {
					t.Fatal(err)
				}
				m.said = append(m.said, a)
			case upload:
				var segs []segmentWire
				for range rapid.IntRange(1, 3).Draw(rt, "segments") {
					start := m.sent - seconds(m.sent, "segment ago")
					segs = append(segs, segmentWire{Start: start, End: start + 20 - seconds(20, "segment short of 20 s"),
						Text: rapid.SampledFrom(texts).Draw(rt, "segment text"), Echo: rapid.IntRange(0, 5).Draw(rt, "marked echo") == 5})
				}
				came := false
				if rapid.Bool().Draw(rt, "content during the read") {
					typ := contentType.Draw(rt, "content")
					r.docs.readHook = func() {
						came = true
						r.say(t, typ, m.sent, m.sent)
					}
				}
				r.uploadDevice(t, "listener", "", segs...)
				r.docs.readHook = nil
				m.phone = append(m.phone, segs...)
				due, kept := m.judge()
				if kept {
					excluded++
				}
				check(action, due && !came)
				if due && !came {
					triggered++
					return
				}
				if due {
					raced++
				}
				if came {
					m.content = m.sent
				}
				continue
			}
			check(action, false)
			if r.docs.meetingReads != reads {
				rt.Fatalf("%s read the phone's text", action)
			}
		}
	})
	t.Logf("property counts: triggered=%d excluded=%d raced=%d", triggered, excluded, raced)
	if triggered == 0 || excluded == 0 || raced == 0 {
		t.Fatal("the property did not reach every outcome")
	}
}
