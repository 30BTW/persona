package jobrelay_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/extmgr/jobrelay"
	"github.com/nwverse/persona/server/internal/extwire"
)

// A meeting's live job follows the owner's choice of transcription service (docs/assistant/meeting-minutes.md "Which
// one transcribes"). The service here is the test itself: what it reads is what a service hears.

type rig struct {
	t                  *testing.T
	ctx                context.Context
	job                *jobrelay.Session
	extension, service *websocket.Conn // the far ends
	chosen             atomic.Bool
	over               chan struct{}
}

func newRig(t *testing.T, frameWait, endWait time.Duration) *rig {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	r := &rig{t: t, ctx: ctx, over: make(chan struct{})}
	r.chosen.Store(true)
	nearExtension, extension := pair(t, ctx)
	nearService, service := pair(t, ctx)
	r.extension, r.service = extension, service
	r.job = jobrelay.New(ctx, nearExtension, nearService, func(context.Context) bool { return r.chosen.Load() }, frameWait, endWait)
	go func() { defer close(r.over); r.job.Run() }()
	return r
}

// pair is both ends of one connection.
func pair(t *testing.T, ctx context.Context) (near, far *websocket.Conn) {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := websocket.Accept(w, r, nil); err == nil {
			accepted <- c
		}
	}))
	t.Cleanup(srv.Close)
	far, _, err := websocket.Dial(ctx, "ws"+srv.URL[len("http"):], nil)
	if err != nil {
		t.Fatal(err)
	}
	near = <-accepted
	near.SetReadLimit(1 << 20) // as the bridge does
	t.Cleanup(func() { _ = near.CloseNow(); _ = far.CloseNow() })
	return near, far
}

func (r *rig) write(c *websocket.Conn, typ websocket.MessageType, data string) {
	r.t.Helper()
	if err := c.Write(r.ctx, typ, []byte(data)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) start(mode string) {
	r.t.Helper()
	raw, _ := json.Marshal(extwire.TranscriptionFrame{Type: extwire.TFStart, Mode: mode})
	r.write(r.extension, websocket.MessageText, string(raw))
	r.want(r.service, extwire.TFStart)
}

// want reads the next frame of c: a control frame's type, or audio as it is.
func (r *rig) want(c *websocket.Conn, want string) {
	r.t.Helper()
	typ, raw, err := c.Read(r.ctx)
	if err != nil {
		r.t.Fatalf("no %q: %v", want, err)
	}
	if got := name(typ, raw); got != want {
		r.t.Fatalf("frame %q, want %q", got, want)
	}
}

func name(typ websocket.MessageType, raw []byte) string {
	var f extwire.TranscriptionFrame
	if typ == websocket.MessageText && json.Unmarshal(raw, &f) == nil {
		return f.Type
	}
	return string(raw)
}

func (r *rig) audio(data string) {
	r.t.Helper()
	r.write(r.extension, websocket.MessageBinary, data)
	r.want(r.service, data)
}

func (r *rig) wantOver() {
	r.t.Helper()
	select {
	case <-r.over:
	case <-r.ctx.Done():
		r.t.Fatal("the job is not over")
	}
}

func TestALiveJobEndsWhenItsServiceIsNoLongerChosen(t *testing.T) {
	r := newRig(t, time.Second, 10*time.Second)
	r.start(extwire.TranscriptionLive)
	r.audio("before")
	r.chosen.Store(false)
	r.job.EndIfUnchosen()
	r.want(r.service, extwire.TFEnd)
	r.want(r.extension, extwire.TFEnd)

	r.write(r.extension, websocket.MessageBinary, "after")
	r.write(r.extension, websocket.MessageText, `{"type":"flush"}`)
	r.write(r.service, websocket.MessageText, `{"type":"sentence","text":"the last one"}`)
	r.want(r.extension, extwire.TFSentence) // it still comes
	_ = r.extension.Close(websocket.StatusNormalClosure, "")
	var heard []string
	for {
		typ, raw, err := r.service.Read(r.ctx)
		if err != nil {
			break
		}
		heard = append(heard, name(typ, raw))
	}
	if !slices.Equal(heard, nil) {
		t.Fatalf("the service no longer chosen was sent %q after its end", heard)
	}
	r.wantOver()
}

// A service that never finishes does not keep the job.
func TestAnEndedJobIsClosedInTheEnd(t *testing.T) {
	r := newRig(t, time.Second, 50*time.Millisecond)
	r.start(extwire.TranscriptionLive)
	r.chosen.Store(false)
	r.job.EndIfUnchosen()
	r.wantOver()
}

// The choice may change while a job is being dialed: no audio reaches the service all the same.
func TestAJobDialedForAnEarlierChoiceGetsNoAudio(t *testing.T) {
	r := newRig(t, time.Second, 10*time.Second)
	r.chosen.Store(false)
	r.start(extwire.TranscriptionLive)
	r.write(r.extension, websocket.MessageBinary, "after")
	r.want(r.service, extwire.TFEnd)
}

// A job goes on while its service is chosen. So does the final pass, whatever is chosen: its service has the meeting's
// audio already, and its next try takes the one chosen then.
func TestAJobKeepsItsService(t *testing.T) {
	for mode, chosen := range map[string]bool{extwire.TranscriptionLive: true, extwire.TranscriptionReplay: false} {
		t.Run(mode, func(t *testing.T) {
			r := newRig(t, time.Second, 50*time.Millisecond)
			r.start(mode)
			r.audio("one")
			r.chosen.Store(chosen)
			r.job.EndIfUnchosen()
			r.audio("two")
		})
	}
}

// An extension that reads nothing is disconnected once a frame to it stalls, and the service with it.
func TestAStalledReaderEndsTheJob(t *testing.T) {
	r := newRig(t, 150*time.Millisecond, 10*time.Second)
	frame := bytes.Repeat([]byte("x"), 512<<10)
	for r.service.Write(r.ctx, websocket.MessageBinary, frame) == nil {
	}
	if r.ctx.Err() != nil {
		t.Fatal("the service was never cut off")
	}
	r.wantOver()
}
