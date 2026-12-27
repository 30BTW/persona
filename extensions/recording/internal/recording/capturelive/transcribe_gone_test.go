package capturelive

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"pgregory.net/rapid"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona/sdk/go/wire"
)

// goneDocs is what the hub stores of one recording that is deleted, trimmed and uploaded again. The hooks run while the
// service is in the call; what a read answers is settled before its hook.
type goneDocs struct {
	*fakeDocs
	state                           string // there, deleted or trimmed
	unreadable                      bool
	afterPut, afterRead, atFallback func()
}

func (d *goneDocs) ReadSegments(context.Context, string) ([]docwriter.Segment, error) {
	return nil, nil
}

func (d *goneDocs) ReadRecordingState(context.Context, string) (*docwriter.RecordingState, error) {
	state, unreadable := d.state, d.unreadable
	d.afterRead()
	switch {
	case unreadable:
		return nil, errors.New("the hub does not answer")
	case state == "deleted":
		return nil, docwriter.ErrRecordingDeleted
	}
	return &docwriter.RecordingState{Meta: &docwriter.Meta{}, Trimmed: state == "trimmed"}, nil
}

func (d *goneDocs) StartLiveFallback(context.Context, string) (bool, error) {
	d.atFallback()
	return d.state == "there", nil
}

// heardJobs are the jobs of a speech service that says nothing; they count the frames of audio they were sent.
type heardJobs struct {
	mu     sync.Mutex
	frames int
}

func (h *heardJobs) sent() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.frames
}

func (h *heardJobs) Dial(context.Context) (TranscriptionSession, error) {
	return &heardJob{h, make(chan struct{}), sync.Once{}}, nil
}

type heardJob struct {
	*heardJobs
	over chan struct{}
	once sync.Once
}

func (j *heardJob) Send(context.Context, wire.TranscriptionFrame) error { return nil }

func (j *heardJob) SendAudio(context.Context, []byte) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.frames++
	return nil
}

func (j *heardJob) Read(ctx context.Context) (wire.TranscriptionFrame, error) {
	select {
	case <-j.over:
	case <-ctx.Done():
	}
	return wire.TranscriptionFrame{}, errors.New("closed")
}

func (j *heardJob) Close() error { j.once.Do(func() { close(j.over) }); return nil }

type goneRig struct {
	s    *Service
	docs *goneDocs
	jobs *heardJobs
	at   int64
}

const goneID = "rec-gone"

func newGoneRig(t *testing.T) *goneRig {
	nothing := func() {}
	r := &goneRig{jobs: &heardJobs{}, docs: &goneDocs{fakeDocs: newFakeDocs(), state: "there", afterPut: nothing, afterRead: nothing, atFallback: nothing}}
	r.docs.putHook = func(docwriter.PutRecordingRequest) (*docwriter.WriteOutcome, error) {
		r.docs.state = "there"
		r.docs.afterPut()
		return &docwriter.WriteOutcome{Status: docwriter.StatusStored, Transcription: docwriter.TranscriptionHub}, nil
	}
	r.s, _, _ = newTestService(t, WithDocWriter(r.docs), WithTranscriber(r.jobs))
	return r
}

// becomes has the recording deleted or trimmed, and the service told of it.
func (r *goneRig) becomes(state string) func() {
	return func() { r.docs.state = state; r.s.DropLiveTranscription(goneID) }
}

func (r *goneRig) put(t *testing.T) {
	req := httptest.NewRequest(http.MethodPut, "/capture/recordings/"+goneID, strings.NewReader(`{"revision":1,"duration":1,"transcription":"hub","kind":"meeting"}`))
	req.Header.Set("Authorization", "Bearer test-token-123")
	rec := httptest.NewRecorder()
	r.s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("PUT = %d %s", rec.Code, rec.Body)
	}
}

func (r *goneRig) hear() {
	at := r.at
	r.at += 160
	r.s.IngestPhoneAudio(context.Background(), goneID, at, make([]byte, 320))
}

// An upload is stored, the recording is deleted, and only then does the upload's end run: the frame that waits for the
// job all the while is not sent. Both ways an upload comes in.
func TestALateUploadDoesNotBringADeletedRecordingBack(t *testing.T) {
	for _, state := range []string{"deleted", "trimmed"} {
		for _, bot := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, bot %v", state, bot), func(t *testing.T) {
				r := newGoneRig(t)
				unlock := r.s.lockRecording(transcribeLock + goneID)
				heard := make(chan struct{})
				go func() { defer close(heard); r.hear() }()
				if bot {
					r.docs.afterPut = r.becomes(state)
					r.put(t)
				} else {
					r.becomes(state)()
					r.s.DeviceUploaded(t.Context(), goneID)
				}
				unlock()
				<-heard
				if n := r.jobs.sent(); n != 0 {
					t.Fatalf("%d frames of the %s recording were sent", n, state)
				}
				r.docs.afterPut = func() {}
				r.put(t) // it is uploaded again
				r.hear()
				if n := r.jobs.sent(); n != 1 {
					t.Fatalf("%d frames sent after it was uploaded again, want 1", n)
				}
			})
		}
	}
}

// A deletion that comes while the service looks whether the recording is there, or whether the phone's text is to stand
// in, is not lost over the answer to that.
func TestADeletionDuringALookStaysKnown(t *testing.T) {
	for name, look := range map[string]func(*goneRig){
		"at an upload": func(r *goneRig) {
			r.becomes("deleted")()
			r.docs.state = "there"
			r.docs.afterRead = r.becomes("deleted")
			r.s.DeviceUploaded(context.Background(), goneID)
		},
		"at the fallback": func(r *goneRig) {
			r.docs.state = "deleted" // the hub says so before the service is told
			r.docs.atFallback = r.becomes("deleted")
			r.s.fallBackNow(goneID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGoneRig(t)
			look(r)
			r.hear()
			if n := r.jobs.sent(); n != 0 {
				t.Fatalf("%d frames of the deleted recording were sent", n)
			}
		})
	}
}

// goneStep is one thing that happens to a recording, and what comes in the middle of it.
type goneStep struct {
	What, Meanwhile string
	Unreadable      bool
}

// Whatever happens in whatever order, audio is sent exactly while the recording is not known to be gone: from a
// deletion or a trim the service was told of, until an upload's end finds it stored, readable and not gone again.
func TestAudioIsSentOnlyWhileTheRecordingIsThere(t *testing.T) {
	outer := t
	rapid.Check(t, func(rt *rapid.T) {
		steps := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) goneStep {
			return goneStep{
				What:       rapid.SampledFrom([]string{"deleted", "trimmed", "put", "late upload", "fallback"}).Draw(t, "what"),
				Meanwhile:  rapid.SampledFrom([]string{"", "", "deleted", "trimmed"}).Draw(t, "meanwhile"),
				Unreadable: rapid.IntRange(0, 4).Draw(t, "unreadable") == 0,
			}
		}), 1, 8).Draw(rt, "steps")
		var wrong string
		synctest.Test(outer, func(t *testing.T) {
			r := newGoneRig(t)
			gone := false
			for i, step := range steps {
				during := func() {
					if step.Meanwhile != "" {
						r.becomes(step.Meanwhile)()
						gone = true
					}
				}
				r.docs.unreadable = step.Unreadable
				switch step.What {
				case "put", "late upload":
					// The end of the upload reads only when the recording is marked.
					r.docs.afterRead = func() {
						found := r.docs.state == "there" && !step.Unreadable
						gone = gone && !found
						during()
					}
					if step.What == "put" {
						r.put(t)
					} else {
						r.s.DeviceUploaded(t.Context(), goneID)
					}
				case "fallback":
					r.docs.atFallback = during
					r.s.fallBackNow(goneID)
				default:
					r.becomes(step.What)()
					gone = true
				}
				r.docs.afterRead, r.docs.atFallback = func() {}, func() {}
				synctest.Wait() // the dropped job is closed
				before := r.jobs.sent()
				r.hear()
				if sent := r.jobs.sent() > before; sent == gone {
					wrong = fmt.Sprintf("after step %d of %+v: sent %v, gone %v (%s)", i+1, steps, sent, gone, r.docs.state)
					break
				}
			}
			r.s.DropLiveTranscription(goneID)
			synctest.Wait()
		})
		if wrong != "" {
			rt.Fatal(wrong)
		}
	})
}
