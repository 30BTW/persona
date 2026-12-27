package docwriter_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/capturelive"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona/sdk/go/wire"
)

// What reaches the live log, and who is told of it, over the real documents: the role at a sentence's end and
// Persona's echo (docs/assistant/meeting-minutes.md "Whatever the role", "No echo goes out first").

// speech is a transcription service that says what the test has it say. say returns once all that follows from a
// frame is done.
type speech struct {
	frames chan wire.TranscriptionFrame
	asked  chan struct{}
}

func (s *speech) SendAudio(context.Context, []byte) error { return nil }
func (s *speech) Close() error                            { return nil }
func (s *speech) Send(_ context.Context, f wire.TranscriptionFrame) error {
	if f.Type == wire.TFEnd {
		go func() { s.frames <- wire.TranscriptionFrame{Type: wire.TFDone} }()
	}
	return nil
}

func (s *speech) Read(ctx context.Context) (wire.TranscriptionFrame, error) {
	select {
	case s.asked <- struct{}{}:
	case <-ctx.Done():
		return wire.TranscriptionFrame{}, ctx.Err()
	}
	select {
	case f := <-s.frames:
		return f, nil
	case <-ctx.Done():
		return wire.TranscriptionFrame{}, errors.New("closed")
	}
}

func (s *speech) say(typ string, start, end float64, text string) {
	s.frames <- wire.TranscriptionFrame{Type: typ, Start: &start, End: &end, Text: &text}
	<-s.asked
}

func newSpeech() *speech {
	return &speech{frames: make(chan wire.TranscriptionFrame), asked: make(chan struct{})}
}

// begin answers the job's start.
func (s *speech) begin() {
	<-s.asked
	s.say(wire.TFReady, 0, 0, "")
}

// chosenSpeech dials the service the owner chose, nil when that is out of reach.
type chosenSpeech struct {
	mu  sync.Mutex
	now *speech
}

func (c *chosenSpeech) choose(s *speech) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = s
}

func (c *chosenSpeech) Dial(context.Context) (capturelive.TranscriptionSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now == nil {
		return nil, errors.New("out of reach")
	}
	return c.now, nil
}

// liveMeeting is testDomain transcribed live by the hub, with minutes of audio heard.
type liveMeeting struct {
	docs    *docwriter.Service
	capture *capturelive.Service
	speech  *speech
	chosen  *chosenSpeech
	samples int64 // of audio heard

	mu            sync.Mutex
	phone, others []capturelive.FeedEvent
}

func newLiveMeeting(t interface {
	Helper()
	Fatal(...any)
}, docs *docwriter.Service, minutes int) *liveMeeting {
	t.Helper()
	u := meetingUpload()
	u.Segments = nil
	if _, err := docs.PutRecording(context.Background(), docwriter.PutRecordingRequest{ID: testDomain, Upload: u, Transcription: "hub",
		Room: &docwriter.RoomUpload{Attendance: "listener"}}); err != nil {
		t.Fatal(err)
	}
	m := &liveMeeting{docs: docs, speech: newSpeech()}
	m.chosen = &chosenSpeech{now: m.speech}
	var err error
	if m.capture, err = capturelive.New(capturelive.WithToken("t"), capturelive.WithDocWriter(docs), capturelive.WithTranscriber(m.chosen),
		capturelive.WithLiveEventSink(func(_ string, ev capturelive.FeedEvent) { m.note(&m.others, ev) })); err != nil {
		t.Fatal(err)
	}
	m.capture.Subscribe(testDomain, func(ev capturelive.FeedEvent) { m.note(&m.phone, ev) })
	m.hear(minutes * 60)
	m.speech.begin()
	return m
}

func (m *liveMeeting) hear(seconds int) {
	from := m.samples
	m.samples += int64(seconds) * 16000
	m.capture.IngestPhoneAudio(context.Background(), testDomain, from, make([]byte, seconds*16000*2))
}

func (m *liveMeeting) note(to *[]capturelive.FeedEvent, ev capturelive.FeedEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	*to = append(*to, ev)
}

func (m *liveMeeting) told(from *[]capturelive.FeedEvent, typ string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []string{}
	for _, ev := range *from {
		if ev.Type == typ {
			out = append(out, ev.Text)
		}
	}
	return out
}

func (m *liveMeeting) speaking(on bool, at float64, text string) {
	m.capture.Speaking(context.Background(), testDomain, m, on, at, text)
}

func (m *liveMeeting) spans(t interface{ Fatal(...any) }) []docwriter.SpokenSpan {
	st, err := m.docs.ReadRecordingState(context.Background(), testDomain)
	if err != nil {
		t.Fatal(err)
	}
	if st.Transcription.Timeline == nil {
		return nil
	}
	return st.Transcription.Timeline.Speaking
}

func same[T comparable](t interface {
	Helper()
	Fatalf(string, ...any)
}, what string, got []T, want ...T) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %+v, want %+v", what, got, want)
	}
}

// A meeting in quarter seconds, Persona's spans an eighth off so that no sentence is at the very edge of one. Every
// span has its own words, and a sentence either repeats those of one span or has none of any.
type spokenPart struct {
	from, to int // eighths
	text     string
	lost     bool // nobody tells its end
}

type saidPart struct {
	start, end, comes int // eighths
	text              string
	repeats           int // the span it repeats, -1: none
}

func TestOnlyWhatOthersSayWhileAttendedReachesTheLiveLogProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var spans []spokenPart
		for at := 1; len(spans) < rapid.IntRange(1, 4).Draw(rt, "spans"); {
			from := at + 2*rapid.IntRange(1, 12).Draw(rt, "gap")
			to := from + 2*rapid.IntRange(1, 12).Draw(rt, "length")
			i := rune(len(spans))
			spans = append(spans, spokenPart{from, to, string([]rune{'a' + 3*i, 'b' + 3*i, 'c' + 3*i}), rapid.IntRange(0, 3).Draw(rt, "lost") == 0})
			at = to
		}
		var said []saidPart
		n := rapid.IntRange(1, 8).Draw(rt, "sentences")
		for start, comes := 0, 0; len(said) < n; {
			start += 2 * rapid.IntRange(0, 10).Draw(rt, "pause")
			end := start + 2*rapid.IntRange(1, 12).Draw(rt, "words")
			comes = max(comes, end) + 2*rapid.IntRange(0, 6).Draw(rt, "delay")
			p := saidPart{start, end, comes, fmt.Sprintf("%02d %02d", 10+len(said), 50+len(said)), rapid.IntRange(-1, len(spans)-1).Draw(rt, "repeats")}
			if p.repeats >= 0 {
				p.text = spans[p.repeats].text
			}
			said = append(said, p)
			start = end
		}
		roles := []docwriter.TimelineRole{}
		for i := range rapid.IntRange(0, 3).Draw(rt, "roles") {
			roles = append(roles, docwriter.TimelineRole{At: float64(i*8 + rapid.IntRange(0, 7).Draw(rt, "role at")),
				Attendance: rapid.SampledFrom([]string{"off", "listener", "participant"}).Draw(rt, "role")})
		}

		_, docs := newMemService(t)
		m := newLiveMeeting(rt, docs, 2)
		if err := docs.MergeTranscriptionTimeline(context.Background(), testDomain, &docwriter.MeetingTimeline{Roles: roles}); err != nil {
			rt.Fatal(err)
		}

		type event struct {
			at int
			do func()
		}
		var events []event
		var came []saidPart // so far
		open := -1
		for i, sp := range spans {
			events = append(events, event{sp.from, func() { open = i; m.speaking(true, sec(sp.from), sp.text) }})
			if !sp.lost {
				events = append(events, event{sp.to, func() { open = -1; m.speaking(false, sec(sp.to), "") }})
			}
		}
		for _, p := range said {
			events = append(events, event{p.comes, func() { came = append(came, p); m.speech.say(wire.TFSentence, sec(p.start), sec(p.end), p.text) }})
		}
		slices.SortStableFunc(events, func(a, b event) int { return cmp.Compare(a.at, b.at) })

		// echoOf: p overlaps the span it repeats, half a second to each side, and came once Persona was speaking. A span
		// whose end nobody told is known only until the next one begins, where it is taken to end.
		echoed := func(p saidPart) bool {
			if p.repeats < 0 {
				return false
			}
			sp, to := spans[p.repeats], 0
			if to = sp.to; sp.lost {
				if to = 2 * 60 * 8; p.repeats+1 < len(spans) {
					to = spans[p.repeats+1].from
				}
				if p.comes > to {
					return false
				}
			}
			return p.comes > sp.from && p.end >= sp.from-4 && p.start <= to+4
		}
		off := func(p saidPart) bool {
			role, at := "listener", -1.0
			for _, r := range roles {
				if r.At <= sec(p.end) && r.At >= at {
					role, at = r.Attendance, r.At
				}
			}
			return role == "off"
		}
		goesOut := func(ps []saidPart) (out []string) {
			for _, p := range ps {
				if !echoed(p) && !off(p) {
					out = append(out, p.text)
				}
			}
			return out
		}
		for _, ev := range events {
			ev.do()
			lines := m.told(&m.phone, "line")
			all := goesOut(came)
			if len(lines) > len(all) || !slices.Equal(lines, all[:len(lines)]) {
				rt.Fatalf("lines %q went out, of %q to go", lines, all)
			}
			if open < 0 {
				same(rt, "lines with nobody speaking", lines, all...)
				continue
			}
			for i, p := range came { // none that may be the echo of what Persona is saying went out
				if p.comes > spans[open].from && p.end > spans[open].from-4 && len(lines) > len(goesOut(came[:i])) {
					rt.Fatalf("lines %q went out while Persona speaks; %q waits", lines, p.text)
				}
			}
		}
		if err := m.capture.CloseLiveTranscription(context.Background(), testDomain); err != nil {
			rt.Fatal(err)
		}

		want := goesOut(said)
		same(rt, "the phone's lines", m.told(&m.phone, "line"), want...)
		same(rt, "everybody's lines", m.told(&m.others, "line"), want...)
		l, err := docs.ReadLiveDoc(context.Background(), testDomain)
		if err != nil {
			rt.Fatal(err)
		}
		var logged []string
		for _, sg := range l.Segments {
			logged = append(logged, sg.Text)
		}
		same(rt, "the live log", logged, want...)

		doc, err := docs.ReadHubTranscript(context.Background(), testDomain)
		if err != nil {
			rt.Fatal(err)
		}
		type kept struct {
			text string
			echo bool
		}
		var got, all []kept
		for _, sg := range doc.Segments {
			got = append(got, kept{sg.Text, sg.Echo})
		}
		for _, p := range said {
			all = append(all, kept{p.text, echoed(p)})
		}
		same(rt, "the hub's own text", got, all...)

		var toldSpans []docwriter.SpokenSpan
		for _, sp := range spans {
			if !sp.lost {
				toldSpans = append(toldSpans, docwriter.SpokenSpan{Start: sec(sp.from), End: sec(sp.to), Text: sp.text})
			}
		}
		same(rt, "the timeline", m.spans(rt), toldSpans...)
	})
}

func sec(eighths int) float64 { return float64(eighths) / 8 }

func TestThereAreNoCaptionsWhilePersonaSpeaks(t *testing.T) {
	_, docs := newMemService(t)
	m := newLiveMeeting(t, docs, 1)
	m.speech.say(wire.TFInterim, 0, 0, "before")
	m.speaking(true, 1, "the answer")
	if in := m.capture.Interim(testDomain); in != nil {
		t.Fatalf("the caption %q stands while Persona speaks", in.Text)
	}
	m.speech.say(wire.TFInterim, 1, 1, "the ans")
	m.speaking(false, 2, "")
	m.speech.say(wire.TFInterim, 3, 3, "after")
	same(t, "captions", m.told(&m.phone, "interim"), "before", "after")
}

// Only the device that brings the audio gets captions while the role is off.
func TestCaptionsWhileTheRoleIsOffGoToThePhoneOnly(t *testing.T) {
	_, docs := newMemService(t)
	m := newLiveMeeting(t, docs, 1)
	if err := docs.MergeTranscriptionTimeline(t.Context(), testDomain, &docwriter.MeetingTimeline{Roles: []docwriter.TimelineRole{{At: 30, Attendance: "off"}}}); err != nil {
		t.Fatal(err)
	}
	m.speech.say(wire.TFInterim, 58, 58, "private")
	same(t, "the phone's captions", m.told(&m.phone, "interim"), "private")
	same(t, "everybody's captions", m.told(&m.others, "interim"))
	if in := m.capture.Interim(testDomain); in != nil {
		t.Fatalf("GET …/live shows %q", in.Text)
	}
}

// An answer nobody tells the end of holds the sentences for three minutes, no longer; it is still what they, and the
// ones after them, are judged against.
func TestAnAnswerWithoutAnEndHoldsSentencesForThreeMinutes(t *testing.T) {
	_, docs := newMemService(t)
	m := newLiveMeeting(t, docs, 1)
	pass := func(d time.Duration) {
		m.capture.SweepIdleLiveTranscriptions(t.Context(), time.Now().Add(d), func(string) bool { return true }, time.Hour, time.Hour)
	}
	m.speaking(true, 10, "we ship on Friday and tell them on Monday")
	m.speech.say(wire.TFSentence, 11, 12, "we ship on Friday")
	m.speech.say(wire.TFSentence, 12, 13, "who is in")
	pass(3*time.Minute - time.Second)
	same(t, "lines within three minutes", m.told(&m.phone, "line"))
	pass(3*time.Minute + time.Second)
	same(t, "lines after them", m.told(&m.phone, "line"), "who is in")
	m.speech.say(wire.TFSentence, 14, 15, "tell them on Monday")
	m.speech.say(wire.TFSentence, 15, 16, "I am")
	same(t, "lines", m.told(&m.phone, "line"), "who is in", "I am")
	if got := m.spans(t); got != nil {
		t.Fatalf("a span nobody told the end of is stored: %+v", got)
	}
	m.speaking(false, 16, "") // late
	same(t, "the timeline", m.spans(t), docwriter.SpokenSpan{Start: 10, End: 16, Text: "we ship on Friday and tell them on Monday"})
}

// A sentence that comes after a waiting one waits too, whenever it was said.
func TestSentencesKeepTheirOrderBehindAWaitingOne(t *testing.T) {
	_, docs := newMemService(t)
	m := newLiveMeeting(t, docs, 1)
	m.speaking(true, 10, "noted")
	m.speech.say(wire.TFSentence, 11, 12, "what else")
	m.speech.say(wire.TFSentence, 5, 6, "said earlier")
	same(t, "lines while Persona speaks", m.told(&m.phone, "line"))
	m.speaking(false, 10.5, "")
	same(t, "lines", m.told(&m.phone, "line"), "what else", "said earlier")
}

// The end of an answer lost with the connection comes back with the next one's timeline, or an upload's. An upload
// does not end an answer whose connection is still there.
func TestATimelineEndsAnAnswerWhoseConnectionIsGone(t *testing.T) {
	for _, tc := range []struct {
		name         string
		upload, gone bool
		waits        bool
	}{
		{"the next connection", false, false, false},
		{"an upload once it is gone", true, true, false},
		{"an upload while it is there", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, docs := newMemService(t)
			m := newLiveMeeting(t, docs, 1)
			m.speaking(true, 10, "noted")
			m.speech.say(wire.TFSentence, 11, 12, "what else")
			if tc.gone {
				m.capture.SpeakerGone(testDomain, m)
			}
			tl := docwriter.MeetingTimeline{Speaking: []docwriter.SpokenSpan{{Start: 10, End: 10.5, Text: "noted"}}}
			m.capture.TimelineTold(t.Context(), testDomain, tl, tc.upload)
			want := []string{"what else"}
			if tc.waits {
				want = nil
			}
			same(t, "lines", m.told(&m.phone, "line"), want...)
		})
	}
}
