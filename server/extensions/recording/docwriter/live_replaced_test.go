package docwriter_test

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/wire"
)

// The last sentences of a service the owner no longer chooses are kept, and say nothing of the one chosen now: they
// never clear its problem or the phone's text filling in (docs/assistant/meeting-minutes.md "Which one transcribes",
// "When the hub has no sentences").

const outOfReach = "upstream_unavailable"

// switchedMeeting is a live meeting whose service may be replaced in the middle of a write.
type switchedMeeting struct {
	*liveMeeting
	old []*speech // replaced, with sentences still to say

	mu     sync.Mutex
	at     string // the write the change comes just before, "" for none
	logged bool   // the sentence is in the live log: a commit now is about the problem and the fallback
	then   func()
}

func newSwitchedMeeting(t *testing.T, rt interface {
	Helper()
	Fatal(...any)
}) *switchedMeeting {
	store, docs := newMemService(t)
	m := &switchedMeeting{}
	store.beforeWrite = m.beforeWrite
	m.liveMeeting = newLiveMeeting(rt, docs, 1)
	return m
}

func (m *switchedMeeting) beforeWrite(what string) {
	m.mu.Lock()
	then := m.then
	if m.at == "" || what != m.at || what == "commit" && !m.logged {
		then = nil
	} else {
		m.at = ""
	}
	m.logged = m.logged || what == "live.json"
	m.mu.Unlock()
	if then != nil {
		then()
	}
}

// replace has the owner choose next, nil for one out of reach: the host ends the job, and the next audio is for next.
func (m *switchedMeeting) replace(next *speech) {
	m.chosen.choose(next)
	m.speech.say(wire.TFEnd, 0, 0, "")
	m.old = append(m.old, m.speech)
	m.hear(1)
	if next != nil {
		next.begin()
	}
	m.speech = next
}

// endAnswer ends the answer that sentences wait for, which stores them. next is chosen just before the write at (or
// after them all, when there is none such); whether it came in the middle is reported.
func (m *switchedMeeting) endAnswer(end float64, at string, next *speech) (inTheMiddle bool) {
	replaced := make(chan struct{})
	m.mu.Lock()
	m.at, m.logged = at, false
	m.then = func() {
		inTheMiddle = true
		go func() { defer close(replaced); m.replace(next) }()
		select {
		case <-replaced:
		case <-time.After(20 * time.Millisecond): // it waits for the write
		}
	}
	m.mu.Unlock()
	m.speaking(false, end, "")
	m.mu.Lock()
	m.at = ""
	m.mu.Unlock()
	if at == "" {
		return false
	}
	if !inTheMiddle {
		m.replace(next)
		return false
	}
	<-replaced
	return true
}

// withoutAudio has nobody bring audio for the 30 seconds after which the phone's text fills in.
func (m *switchedMeeting) withoutAudio() {
	for _, d := range []time.Duration{0, 31 * time.Second} {
		m.capture.SweepIdleLiveTranscriptions(context.Background(), time.Now().Add(d), nil, time.Hour, time.Hour)
	}
}

type standing struct {
	problem  string
	fallback bool
	told     string // the problem as the phone was told it last
}

func (m *switchedMeeting) standing(t interface{ Fatal(...any) }) standing {
	st, err := m.docs.ReadRecordingState(context.Background(), testDomain)
	if err != nil {
		t.Fatal(err)
	}
	out := standing{problem: st.Transcription.Problem, fallback: st.Transcription.Fallback}
	m.liveMeeting.mu.Lock()
	defer m.liveMeeting.mu.Unlock()
	for _, ev := range m.phone {
		if ev.Type == "problem" {
			out.told = ev.Code
		}
	}
	return out
}

func (m *switchedMeeting) texts(t interface{ Fatal(...any) }) (log, own []string) {
	l, err := m.docs.ReadLiveDoc(context.Background(), testDomain)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := m.docs.ReadHubTranscript(context.Background(), testDomain)
	if err != nil {
		t.Fatal(err)
	}
	for _, sg := range l.Segments {
		log = append(log, sg.Text)
	}
	for _, sg := range doc.Segments {
		own = append(own, sg.Text)
	}
	return log, own
}

// The owner chooses a service out of reach while a sentence that waited for the end of an answer is being written.
func TestAServiceReplacedInTheMiddleOfAWriteClearsNothing(t *testing.T) {
	for _, tc := range []struct {
		name, at, before string
		fallback         bool // the phone's text fills in already
		want             standing
	}{
		{name: "nothing stands", at: "live.json", want: standing{outOfReach, false, outOfReach}},
		{name: "the phone's text fills in", at: "live.json", fallback: true, want: standing{outOfReach, true, outOfReach}},
		{name: "the same problem is being cleared", at: "commit", before: outOfReach, want: standing{outOfReach, false, outOfReach}},
		{name: "another problem is being cleared", at: "commit", before: "upstream_busy", want: standing{outOfReach, false, outOfReach}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newSwitchedMeeting(t, t)
			if tc.before != "" { // as a restart leaves it
				if err := m.docs.SetLiveProblem(t.Context(), testDomain, tc.before); err != nil {
					t.Fatal(err)
				}
			}
			if tc.fallback {
				m.withoutAudio()
			}
			m.speaking(true, 1, "noted")
			m.speech.say(wire.TFSentence, 2, 3, "42")
			if !m.endAnswer(4, tc.at, nil) {
				t.Fatalf("no write at %s", tc.at)
			}
			if got := m.standing(t); got != tc.want {
				t.Fatalf("stands %+v, want %+v", got, tc.want)
			}
			log, own := m.texts(t)
			same(t, "the live log", log, "42")
			same(t, "the hub's own text", own, "42")
			m.capture.SweepIdleLiveTranscriptions(t.Context(), time.Now().Add(31*time.Second), func(string) bool { return true }, time.Hour, time.Hour)
			if got := m.standing(t); !got.fallback {
				t.Fatal("the phone's text does not fill in for the service out of reach")
			}
		})
	}
}

func TestOnlyTheChosenServicesSentencesEndAProblemProperty(t *testing.T) {
	type sentence struct {
		by   *speech
		text string
	}
	rapid.Check(t, func(rt *rapid.T) {
		m := newSwitchedMeeting(t, rt)
		var (
			want   standing
			stored []string
			held   []sentence
			open   bool
			chosen = m.speech // nil: out of reach
			at     = 0.0
			n      = 10
		)
		store := func(s sentence) {
			stored = append(stored, s.text)
			if s.by == chosen && (want.problem != "" || want.fallback) {
				want = standing{}
			}
		}
		replaced := func(next *speech) {
			if chosen = next; next == nil {
				want.problem, want.told = outOfReach, outOfReach
			}
		}
		next := func() *speech {
			if rapid.Bool().Draw(rt, "out of reach") {
				return nil
			}
			return newSpeech()
		}

		for range rapid.IntRange(1, 14).Draw(rt, "steps") {
			at++
			acts := []string{"fallback", "speak"}
			if len(m.old) > 0 || chosen != nil {
				acts = append(acts, "say", "say", "say")
			}
			if chosen != nil {
				acts = append(acts, "problem", "replace")
			}
			switch act := rapid.SampledFrom(acts).Draw(rt, "act"); act {
			case "say":
				who := append([]*speech{}, m.old...)
				if chosen != nil {
					who = append(who, chosen)
				}
				n++
				s := sentence{rapid.SampledFrom(who).Draw(rt, "by"), strconv.Itoa(n)}
				s.by.say(wire.TFSentence, at, at+0.5, s.text)
				if open {
					held = append(held, s)
				} else {
					store(s)
				}
			case "fallback":
				m.withoutAudio()
				want.fallback = true
			case "problem": // one stored before a restart
				want.problem = rapid.SampledFrom([]string{outOfReach, "upstream_busy"}).Draw(rt, "problem")
				if err := m.docs.SetLiveProblem(context.Background(), testDomain, want.problem); err != nil {
					rt.Fatal(err)
				}
			case "replace":
				to := next()
				m.replace(to)
				replaced(to)
			case "speak":
				if !open {
					m.speaking(true, at, "noted")
					open = true
					continue
				}
				during, to := "", (*speech)(nil)
				if chosen != nil {
					during = rapid.SampledFrom([]string{"", "hub_segments.json", "live.json", "commit"}).Draw(rt, "replaced at")
				}
				if during != "" {
					to = next()
				}
				middle := m.endAnswer(at, during, to)
				for _, s := range held {
					// Before the sentence is kept, or once its service was still the chosen one and it clears what stands.
					clears := s.by == chosen && (want.problem != "" || want.fallback)
					if middle && during != "commit" {
						replaced(to)
						middle = false
					}
					store(s)
					if middle && clears {
						replaced(to)
						middle = false
					}
				}
				if middle {
					rt.Fatal("replaced at a write that was not to come")
				}
				if during != "" && chosen != to {
					replaced(to)
				}
				held, open = nil, false
			}
			if got := m.standing(rt); got != want {
				rt.Fatalf("stands %+v, want %+v", got, want)
			}
			log, own := m.texts(rt)
			same(rt, "the live log", log, stored...)
			same(rt, "the hub's own text", own, stored...)
		}

		for _, s := range m.old {
			s.frames <- wire.TranscriptionFrame{Type: wire.TFDone}
		}
		if err := m.capture.CloseLiveTranscription(context.Background(), testDomain); err != nil {
			rt.Fatal(err)
		}
	})
}
