package recording

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// speakerFeatures is what a contribution that labels speakers lists, in /info and in a replay job's ready.
var speakerFeatures = []string{extwire.TranscriptionLive, extwire.TranscriptionReplay, extwire.TranscriptionInterim,
	extwire.TranscriptionExactTimes, extwire.TranscriptionSpeakers}

// exactFeatures is what a contribution with exact times and no speaker labels lists.
var exactFeatures = []string{extwire.TranscriptionLive, extwire.TranscriptionReplay, extwire.TranscriptionInterim, extwire.TranscriptionExactTimes}

// finalTries runs recording id's final pass, as many tries as it takes, until its state is final.
func (h *hubFixture) finalTries(id string) {
	h.t.Helper()
	waitFor(h.t, "final", func() bool {
		h.s.finalLook(context.Background(), transcriptionOf(h.engine()), id, time.Now().Add(2*h.s.tmNow().finalGapWait))
		return h.transcription(id)["state"] == "final"
	})
}

// speakersOf is recording id's speaker detail (nil: no speaker block).
func (h *hubFixture) speakersOf(id string) *recordingwire.DetailSpeakers {
	h.t.Helper()
	d, err := h.engine().SpeakerDetail(id)
	if err != nil {
		h.t.Fatal(err)
	}
	return d
}

// asked is whether each replay job's start asked for speakers.
func (h *hubFixture) asked() []bool {
	var out []bool
	for _, j := range h.tr.jobsOf(extwire.TranscriptionReplay) {
		out = append(out, j.start.Speakers)
	}
	return out
}

// A meeting's final pass asks for speaker labels where the contribution gives them with exact times, and stores the
// labels of an exact final transcript as its speaker timeline before the state says final: one turn per labelled
// sentence, covered where the job told speakers apart, within the audio held ([0, 2] and [4, 6]). Nothing is stored
// for a spread transcript, a job whose ready did not take speakers, or a meeting whose speakers were cleared.
func TestFinalPassSpeakers(t *testing.T) {
	both := []fakeWindow{{0, 3, false, []fakeLine{{0.5, 1.5, "Replay one."}}}, {3, 6, false, []fakeLine{{4.2, 5.0, "Replay two."}}}}
	keptSecond := []fakeWindow{{0, 3, false, []fakeLine{{0.5, 1.5, "Replay one."}}}, {3, 6, true, nil}}
	twoVoices := map[string]string{"Replay one.": "0:1", "Replay two.": "0:2"}
	type want struct {
		asked   bool
		spans   []recordingwire.SpeakerTurn
		covered []recordingwire.SpeakerSpan
	}
	for _, c := range []struct {
		name          string
		info, ready   []string
		liveExact     bool
		windows       []fakeWindow
		voices        map[string]string
		cleared       bool
		want          want
		wantNoSpeaker bool
	}{
		{name: "labelled", info: speakerFeatures, ready: speakerFeatures, liveExact: true, windows: both, voices: twoVoices,
			want: want{true, []recordingwire.SpeakerTurn{{Start: 0.5, End: 1.5, Speaker: "s1"}, {Start: 4.2, End: 5.0, Speaker: "s2"}},
				[]recordingwire.SpeakerSpan{{0, 2}, {4, 6}}}},
		{name: "labels stop", info: speakerFeatures, ready: speakerFeatures, liveExact: true, windows: both,
			voices: map[string]string{"Replay one.": "0:1"},
			want:   want{true, []recordingwire.SpeakerTurn{{Start: 0.5, End: 1.5, Speaker: "s1"}}, []recordingwire.SpeakerSpan{{0, 2}}}},
		{name: "no speakers in info", info: exactFeatures, ready: speakerFeatures, liveExact: true, windows: both, voices: twoVoices,
			wantNoSpeaker: true},
		{name: "ready without speakers", info: speakerFeatures, ready: exactFeatures, liveExact: true, windows: both, voices: twoVoices,
			want: want{asked: true}, wantNoSpeaker: true},
		{name: "spread", info: speakerFeatures, ready: speakerFeatures, windows: keptSecond, voices: twoVoices,
			want: want{asked: true}, wantNoSpeaker: true},
		{name: "cleared", info: speakerFeatures, ready: speakerFeatures, liveExact: true, windows: both, voices: twoVoices, cleared: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHubFixture(t)
			live := jobScript{lines: liveTwo}
			if c.liveExact {
				live.features = exactFeatures
			}
			h.meetingAudioWith(meetingRec, live)
			if c.cleared {
				if _, err := writersOf(h.engine()).MeetingUpdate(meetingRec, func(m *recordingwire.Meeting, _ recordingwire.Recording) error {
					m.Speakers = &recordingwire.MeetingSpeakers{State: recordingwire.SpeakerStateCleared, Since: time.Now().UTC()}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			h.tr.set(func(f *fakeTranscriber) {
				f.info.Features = c.info
				f.replay = jobScript{features: c.ready, windows: c.windows, voices: c.voices}
			})
			h.finalTries(meetingRec)
			if got := h.asked(); !slices.Equal(got, []bool{c.want.asked}) {
				t.Fatalf("asked for speakers %v, want [%v]", got, c.want.asked)
			}
			d := h.speakersOf(meetingRec)
			switch {
			case c.cleared:
				if d == nil || d.State != recordingwire.SpeakerStateCleared || len(d.Spans) != 0 {
					t.Fatalf("cleared speakers became %+v", d)
				}
			case c.wantNoSpeaker:
				if d != nil {
					t.Fatalf("speakers stored: %+v", d)
				}
			default:
				if d == nil || d.State != recordingwire.SpeakerStateReady || d.Source != recordingwire.SpeakerSourceHub {
					t.Fatalf("speakers %+v", d)
				}
				if !slices.Equal(d.Spans, c.want.spans) || !slices.Equal(d.Covered, c.want.covered) {
					t.Fatalf("spans %v covered %v, want %v %v", d.Spans, d.Covered, c.want.spans, c.want.covered)
				}
			}
			if got := h.hubTexts(meetingRec); len(got) != 2 {
				t.Fatalf("the final transcript %q", got)
			}
		})
	}
}

// A try that fails keeps the windows it finished with their labels; the next try's labels are its own, so the same
// label from two tries (two sessions) is two speakers, never merged. The last try left asks for the text alone, and
// a label it gets anyway is not used: the transcript is complete, the speakers cover what the earlier tries labelled.
func TestFinalPassSpeakersAcrossTries(t *testing.T) {
	first := jobScript{features: speakerFeatures, failAt: 4.5, voices: map[string]string{"Replay one.": "0:1"},
		windows: []fakeWindow{{0, 2, false, []fakeLine{{0.5, 1.5, "Replay one."}}}}}
	rest := jobScript{features: speakerFeatures, voices: map[string]string{"Replay two.": "0:1"},
		windows: []fakeWindow{{2, 6, false, []fakeLine{{4.2, 5.0, "Replay two."}}}}}
	for _, c := range []struct {
		name    string
		replays []jobScript
		asked   []bool
		spans   []recordingwire.SpeakerTurn
		covered []recordingwire.SpeakerSpan
	}{
		{"two tries", []jobScript{first, rest}, []bool{true, true},
			[]recordingwire.SpeakerTurn{{Start: 0.5, End: 1.5, Speaker: "s1"}, {Start: 4.2, End: 5.0, Speaker: "s2"}},
			[]recordingwire.SpeakerSpan{{0, 2}, {4, 6}}},
		{"the last try", []jobScript{first, {refuse: extwire.TEUpstreamFailed}, rest}, []bool{true, true, false},
			[]recordingwire.SpeakerTurn{{Start: 0.5, End: 1.5, Speaker: "s1"}},
			[]recordingwire.SpeakerSpan{{0, 2}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHubFixture(t)
			h.meetingAudioWith(meetingRec, jobScript{lines: liveTwo, features: exactFeatures})
			h.tr.set(func(f *fakeTranscriber) {
				f.info.Features = speakerFeatures
				f.replays = c.replays
			})
			h.finalTries(meetingRec)
			if got := h.asked(); !slices.Equal(got, c.asked) {
				t.Fatalf("asked for speakers %v, want %v", got, c.asked)
			}
			if got := h.hubTexts(meetingRec); !slices.Equal(got, []string{"Replay one.", "Replay two."}) {
				t.Fatalf("the final transcript %q", got)
			}
			d := h.speakersOf(meetingRec)
			if d == nil || d.State != recordingwire.SpeakerStateReady || !slices.Equal(d.Spans, c.spans) || !slices.Equal(d.Covered, c.covered) {
				t.Fatalf("speakers %+v, want spans %v covered %v", d, c.spans, c.covered)
			}
		})
	}
}

// coveredHeld keeps the parts of the windows within the audio held, joining what touches.
func TestCoveredHeld(t *testing.T) {
	got := coveredHeld([][2]float64{{0, 3}, {3, 6}, {6, 9}}, [][2]float64{{0, 2}, {4, 7.5}, {8, 20}})
	want := []recordingwire.SpeakerSpan{{0, 2}, {4, 7.5}, {8, 9}}
	if !slices.Equal(got, want) {
		t.Fatalf("covered %v, want %v", got, want)
	}
	if got := coveredHeld(nil, [][2]float64{{0, 2}}); got != nil {
		t.Fatalf("no window: %v", got)
	}
}

// Persona's echo is no speaker: its labelled sentence makes no turn, and the others are numbered without it.
func TestFinalPassSpeakersLeaveOutTheEcho(t *testing.T) {
	h := newHubFixture(t)
	h.meetingAudio(meetingRec)
	h.hubUpload(meetingRec, 3, map[string]any{"complete": true, "duration": 6.0, "ended_at": time.Now().UTC().Format(time.RFC3339),
		"timeline": map[string]any{"speaking": []map[string]any{{"start": 4.0, "end": 5.2, "text": "Bo owns the regression test."}}}})
	h.tr.set(func(f *fakeTranscriber) {
		f.info.Features = speakerFeatures
		f.replay = jobScript{features: speakerFeatures,
			windows: []fakeWindow{{0, 6, false, []fakeLine{{0.5, 1.5, "Replay one."}, {4.2, 5.0, "Bo owns the regression test."},
				{4.4, 4.9, "Wait, who owns the docs?"}}}},
			voices: map[string]string{"Replay one.": "0:1", "Bo owns the regression test.": "0:2", "Wait, who owns the docs?": "0:3"}}
	})
	h.finalTries(meetingRec)
	if echo := h.hubEcho(meetingRec); !slices.Equal(echo, []bool{false, true, false}) {
		t.Fatalf("echo %v", echo)
	}
	d := h.speakersOf(meetingRec)
	want := []recordingwire.SpeakerTurn{{Start: 0.5, End: 1.5, Speaker: "s1"}, {Start: 4.4, End: 4.9, Speaker: "s2"}}
	if d == nil || !slices.Equal(d.Spans, want) {
		t.Fatalf("speakers %+v, want spans %v", d, want)
	}
}

// Speakers the owner clears while the pass runs stay cleared: the timeline is refused, and the transcript and its
// state are as without speakers.
func TestFinalPassSpeakersClearedDuringThePass(t *testing.T) {
	h := newHubFixture(t)
	h.meetingAudioWith(meetingRec, jobScript{lines: liveTwo, features: exactFeatures})
	gate := make(chan struct{})
	h.tr.set(func(f *fakeTranscriber) {
		f.info.Features = speakerFeatures
		f.replay = jobScript{features: speakerFeatures, endGate: gate, voices: map[string]string{"Replay one.": "0:1"},
			windows: []fakeWindow{{0, 6, false, []fakeLine{{0.5, 1.5, "Replay one."}}}}}
	})
	h.s.finalLook(context.Background(), transcriptionOf(h.engine()), meetingRec, time.Now().Add(2*h.s.tmNow().finalGapWait))
	waitFor(t, "the replay's end", func() bool {
		jobs := h.tr.jobsOf(extwire.TranscriptionReplay)
		if len(jobs) != 1 {
			return false
		}
		_, _, _, ended := jobs[0].snapshot()
		return ended
	})
	if _, err := writersOf(h.engine()).MeetingUpdate(meetingRec, func(m *recordingwire.Meeting, _ recordingwire.Recording) error {
		m.Speakers = &recordingwire.MeetingSpeakers{State: recordingwire.SpeakerStateCleared, Since: time.Now().UTC()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	close(gate)
	waitFor(t, "final", func() bool { return h.transcription(meetingRec)["state"] == "final" })
	if got := h.asked(); !slices.Equal(got, []bool{true}) {
		t.Fatalf("asked %v", got)
	}
	if got := h.hubTexts(meetingRec); !slices.Equal(got, []string{"Replay one."}) {
		t.Fatalf("the final transcript %q", got)
	}
	if d := h.speakersOf(meetingRec); d == nil || d.State != recordingwire.SpeakerStateCleared || len(d.Spans) != 0 {
		t.Fatalf("speakers %+v", d)
	}
}
