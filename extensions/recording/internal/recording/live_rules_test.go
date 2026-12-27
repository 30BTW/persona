package recordingext

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/sdk/go/wire"
)

// phoneMeeting is a meeting a phone records with the hub transcribing it, over its real audio socket.
type phoneMeeting struct {
	t      *testing.T
	app    *runtimeApp
	socket *audioWSClient
	frames chan map[string]any
	at     int // seconds of audio sent
}

func recordOnAPhone(t *testing.T, app *runtimeApp, start string) *phoneMeeting {
	t.Helper()
	p := &phoneMeeting{t: t, app: app, socket: dialAudioWS(t, startAudioServer(t, app), botMeeting), frames: make(chan map[string]any, 256)}
	p.socket.writeText(start)
	go func() {
		defer close(p.frames)
		for {
			_, raw, err := p.socket.c.Read(context.Background())
			if err != nil {
				return
			}
			var f map[string]any
			_ = json.Unmarshal(raw, &f)
			p.frames <- f
		}
	}()
	p.next("ready")
	return p
}

// next is the next frame of type typ; no other kind of news may come before it than acks and captions.
func (p *phoneMeeting) next(typ string) map[string]any {
	p.t.Helper()
	for deadline := time.After(10 * time.Second); ; {
		select {
		case f, ok := <-p.frames:
			if !ok {
				p.t.Fatalf("the socket closed before a %s frame", typ)
			}
			if f["type"] == typ {
				return f
			}
			if f["type"] != "ack" && f["type"] != "interim" {
				p.t.Fatalf("frame %v, want %s", f, typ)
			}
		case <-deadline:
			p.t.Fatalf("no %s frame", typ)
		}
	}
}

func (p *phoneMeeting) line(want string) {
	p.t.Helper()
	if f := p.next("line"); f["text"] != want {
		p.t.Fatalf("line %q, want %q", f["text"], want)
	}
}

func (p *phoneMeeting) audio(seconds int) {
	p.t.Helper()
	for range seconds {
		p.socket.writeBinary(make([]byte, maxAudioFrame/2))
		p.at++
		p.next("ack")
	}
}

func phoneUploads(t *testing.T, app *runtimeApp, revision int, more map[string]any) {
	t.Helper()
	u := botUpload(revision, "listener", more)
	delete(u, "capture")
	u["device"] = "phone"
	send(t, app.api, http.MethodPut, recordingAPIPrefix+"/"+botMeeting, u)
}

// echoes are the echo marks of the hub's own text.
func (h *captureHost) echoes(t *testing.T) []bool {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	var doc struct{ Segments []struct{ Echo bool } }
	if err := json.Unmarshal(h.recs[botMeeting].files["hub_segments.json"], &doc); err != nil {
		t.Fatal(err)
	}
	var out []bool
	for _, sg := range doc.Segments {
		out = append(out, sg.Echo)
	}
	return out
}

// What is said while the role is off, and Persona's own voice, stay in the hub's own text: no line, nothing in the
// live log, also when the extension started again in between.
func TestThePhonesMeetingKeepsWhatIsNotToBeSharedInTheHubsText(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := host.start(t)
	phoneUploads(t, app, 1, nil)
	p := recordOnAPhone(t, app, `{"type":"start","timeline":{"roles":[{"at":0,"attendance":"listener"}]}}`)
	p.audio(1)
	job := speech.job(t)
	job.say(0, 1, "for everybody")
	p.line("for everybody")
	p.socket.writeText(`{"type":"role","at":1.5,"attendance":"off"}`)
	p.audio(1) // its ack says that the role was taken
	job.say(1, 2, "for the hub only")
	job.say(2, 2.5, "this too")

	waitText(t, host, "hub_segments.json", 3)
	_ = p.socket.c.CloseNow()
	app = host.start(t)
	p = recordOnAPhone(t, app, `{"type":"start"}`)
	p.audio(1)
	job = speech.job(t)
	job.say(2.5, 3, "still for the hub only")
	waitText(t, host, "hub_segments.json", 4)
	p.socket.writeText(`{"type":"role","at":3,"attendance":"listener"}`)
	p.socket.writeText(`{"type":"speaking","on":true,"at":3.5,"text":"The cap stays at four megabytes."}`)
	p.audio(1)
	job.say(3.6, 5, "the cap stays at four megabytes")
	job.say(5, 6, "thanks, and the date?")
	p.audio(1)
	p.socket.writeText(`{"type":"speaking","on":false,"at":5}`)
	p.line("thanks, and the date?")

	wantStored(t, host, "live.json", "for everybody", "thanks, and the date?")
	wantStored(t, host, "hub_segments.json", "for everybody", "for the hub only", "this too", "still for the hub only",
		"the cap stays at four megabytes", "thanks, and the date?")
	if got := host.echoes(t); !slices.Equal(got, []bool{false, false, false, false, true, false}) {
		t.Errorf("echo marks = %v", got)
	}
}

// A sentence said while Persona speaks comes out when the meeting ends in the middle of the answer.
func TestTheEndOfTheMeetingEndsTheAnswer(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := host.start(t)
	phoneUploads(t, app, 1, nil)
	p := recordOnAPhone(t, app, `{"type":"start"}`)
	p.audio(1)
	job := speech.job(t)
	p.socket.writeText(`{"type":"speaking","on":true,"at":0.5,"text":"See you all on Monday."}`)
	p.audio(3)
	job.say(1, 2, "see you all on Monday")
	job.say(2, 3, "bye everyone")
	p.socket.writeText(`{"type":"end","at":4}`)
	p.line("bye everyone")
	wantStored(t, host, "live.json", "bye everyone")
}

// A sentence of the hub's is in the live log and in the hub's own text: it is one thing said, not two.
func TestTheGuardCountsASentenceOnce(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := host.start(t)
	upload(t, app, botMeeting, botUpload(1, "listener", nil))
	events := listen(t, app)
	hear(app, 0)
	speech.job(t).say(20, 30, "the plan")
	events.next(t, "line")
	state, err := app.recordingState(t.Context(), botMeeting)
	if err != nil {
		t.Fatal(err)
	}
	in, err := app.guardInput(t.Context(), botMeeting, state)
	if err != nil || in.SpeechSeq != 1 || in.SpeechTo != 30 {
		t.Fatalf("guard input = %+v, %v; want one sentence to second 30", in, err)
	}
}

func waitText(t *testing.T, host *captureHost, file string, n int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); len(host.stored(t, file)) < n; {
		if time.Now().After(deadline) {
			t.Fatalf("%s = %q, want %d sentences", file, host.stored(t, file), n)
		}
		<-time.After(5 * time.Millisecond)
	}
}

// People who go on talking once Persona is told not to listen are heard all the same by the reminder that a meeting
// went quiet, and by the end nobody answering it leads to. Persona's own voice is not somebody talking.
func TestTheGuardHearsWhatIsSaidWhileTheRoleIsOff(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string // the hub hears it in the last half hour
		ends bool
	}{
		{"others talk", "so what do we do about the date", false},
		{"only Persona's own voice", "we ship on Friday", true},
	} {
		for _, restart := range []bool{false, true} {
			name := tc.name
			if restart {
				name += ", after a restart"
			}
			t.Run(name, func(t *testing.T) {
				host, speech := newCaptureHost(t), newSpeechHost(t)
				app := host.start(t)
				upload(t, app, botMeeting, botUpload(1, "listener", map[string]any{"timeline": map[string]any{
					"roles":    []any{map[string]any{"at": 10, "attendance": "off"}},
					"speaking": []any{map[string]any{"start": 3500, "end": 3550, "text": "We ship on Friday."}},
				}}))
				hear(app, 0)
				job := speech.job(t)
				job.say(3540, 3545, tc.text)
				waitText(t, host, "hub_segments.json", 1)
				host.mu.Lock()
				host.audio[botMeeting] = 3600
				host.mu.Unlock()
				if restart {
					job.frame(wire.TranscriptionFrame{Type: wire.TFDone})
					app = host.start(t)
				}

				app.maintenance.run(t.Context())
				<-time.After(2 * app.guardAutoEnd)
				app.maintenance.run(t.Context())
				told, ended := host.told(), host.doc(t, botMeeting, kbdoc.DocMeta)["stopped_at"] != nil
				if ended != tc.ends || (len(told) > 0) != tc.ends {
					t.Errorf("reminders %q, ended %v; want both or neither: %v", told, ended, tc.ends)
				}
				if tc.ends && !strings.Contains(told[0], ":quiet:") {
					t.Errorf("reminder %q, want quiet", told[0])
				}
				if got := host.stored(t, "live.json"); len(got) != 0 {
					t.Errorf("live log = %q, want nothing", got)
				}
			})
		}
	}
}

// The service chosen in the middle of a meeting is out of reach, and the one before still has sentences to say. They
// are kept, and the phone's text fills in as soon, and as long, as without them.
func TestLateSentencesOfTheServiceBeforeDoNotHoldUpThePhonesText(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := host.start(t)
	upload(t, app, botMeeting, phoneSays(1))
	events := listen(t, app)
	hear(app, 0)
	old := speech.job(t)
	speech.set(true, "")
	old.frame(wire.TranscriptionFrame{Type: wire.TFEnd}) // the host's word that another one is chosen
	for at, told := 1, false; !told; at++ {
		if at > 1000 {
			t.Fatal("the service out of reach is no problem")
		}
		hear(app, at)
		select {
		case ev := <-events.ch:
			told = ev.Type == "problem" && ev.Code == "upstream_unavailable"
		case <-time.After(5 * time.Millisecond):
		}
	}
	standing := func(when string, fallback any) {
		t.Helper()
		tr := host.doc(t, botMeeting, kbdoc.DocMeeting)["transcription"].(map[string]any)
		if tr["problem"] != "upstream_unavailable" || tr["fallback"] != fallback {
			t.Fatalf("%s: problem %v, fallback %v; want upstream_unavailable and %v", when, tr["problem"], tr["fallback"], fallback)
		}
	}
	after := func(d time.Duration) {
		app.capture.SweepIdleLiveTranscriptions(t.Context(), time.Now().Add(d), func(string) bool { return true }, time.Hour, time.Hour)
	}

	old.say(0, 1, "the last but one")
	events.next(t, "line")
	standing("after a late sentence", nil)
	heard := []any{seg(0, 1, "the last but one, on the phone"), seg(2, 4, "said after the change")}
	upload(t, app, botMeeting, phoneSays(2, heard...))
	after(29 * time.Second)
	wantStored(t, host, "live.json", "the last but one")
	after(31 * time.Second)
	wantStored(t, host, "live.json", "the last but one", "said after the change")

	old.say(1, 2, "the last one")
	events.next(t, "line")
	standing("after one during the fallback", true)
	upload(t, app, botMeeting, phoneSays(3, append(heard, seg(4, 6, "and later"))...))
	wantStored(t, host, "live.json", "the last but one", "said after the change", "the last one", "and later")
	wantStored(t, host, "hub_segments.json", "the last but one", "the last one")
}
