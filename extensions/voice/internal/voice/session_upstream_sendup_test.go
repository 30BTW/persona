package voice

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/coder/websocket"
)

type gatedUpLink struct {
	mu       sync.Mutex
	types    []string
	failErr  error
	failType string
	onWrite  func(typ string)
}

func (g *gatedUpLink) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	<-ctx.Done()
	return 0, nil, ctx.Err()
}

func (g *gatedUpLink) Write(_ context.Context, _ websocket.MessageType, p []byte) error {
	var f struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(p, &f)
	g.mu.Lock()
	hook := g.onWrite
	fail, failTyp := g.failErr, g.failType
	g.mu.Unlock()
	if hook != nil {
		hook(f.Type)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if fail != nil && (failTyp == "" || failTyp == f.Type) {
		return fail
	}
	g.types = append(g.types, f.Type)
	return nil
}

func (g *gatedUpLink) Close(websocket.StatusCode, string) error { return nil }
func (g *gatedUpLink) CloseNow() error                          { return nil }

func (g *gatedUpLink) written() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.types)
}

func newSendUpConv(ctx context.Context, cancel context.CancelFunc, up upLink) *conversation {
	return &conversation{
		pl:      &Plugin{logger: log.New(io.Discard, "", 0)},
		ctx:     ctx,
		cancel:  cancel,
		version: 2,
		lang:    "en",
		w:       realtimeWire{},
		up:      up,
		ready:   true,
		out:     make(chan outFrame, 64),
	}
}

func TestSendUpDefersCreateOwedUntilPrecedingFramesWritten(t *testing.T) {
	t.Run("evTurnEnd during item write keeps response.create after item", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			defer releaseOnce.Do(func() { close(release) })
			up := &gatedUpLink{}
			up.onWrite = func(typ string) {
				if typ == "conversation.item.create" {
					close(entered)
					<-release
				}
			}
			c := newSendUpConv(ctx, cancel, up)
			c.replying = true

			done := make(chan bool, 1)
			go func() {
				done <- c.sendUp(c.gen, realtimeWire{}.say("hello", "")...)
			}()
			<-entered
			// The current reply finishes while conversation.item.create is still being written.
			c.handle(c.gen, event{kind: evTurnEnd})
			synctest.Wait()

			if got := up.written(); len(got) != 0 {
				t.Fatalf("response.create overtook in-flight item write: %v", got)
			}
			releaseOnce.Do(func() { close(release) })
			if !<-done {
				t.Fatal("sendUp returned false")
			}
			synctest.Wait()

			want := []string{"conversation.item.create", "response.create"}
			if got := up.written(); !slices.Equal(got, want) {
				t.Fatalf("frames = %v, want %v", got, want)
			}
		})
	})

	t.Run("failed item write does not leave phantom createOwed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			up := &gatedUpLink{failErr: errors.New("write failed")}
			c := newSendUpConv(ctx, cancel, up)
			c.replying = true

			if c.sendUp(c.gen, realtimeWire{}.say("hello", "")...) {
				t.Fatal("sendUp succeeded despite write failure")
			}
			c.mu.Lock()
			owed := c.createOwed
			c.mu.Unlock()
			if owed {
				t.Fatal("createOwed was set despite preceding item write failing")
			}
			up.mu.Lock()
			up.failErr = nil
			up.mu.Unlock()
			c.handle(c.gen, event{kind: evTurnEnd})
			synctest.Wait()

			if got := up.written(); len(got) != 0 {
				t.Fatalf("phantom response.create written after failed item write: %v", got)
			}
		})
	})

	t.Run("evReply during item write defers response.create until evTurnEnd", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			entered := make(chan struct{})
			release := make(chan struct{})
			up := &gatedUpLink{}
			up.onWrite = func(typ string) {
				if typ == "conversation.item.create" {
					close(entered)
					<-release
				}
			}
			c := newSendUpConv(ctx, cancel, up)
			c.replying = false

			done := make(chan bool, 1)
			go func() {
				done <- c.sendUp(c.gen, realtimeWire{}.say("hello", "")...)
			}()
			<-entered
			// A reply begins while conversation.item.create is in flight.
			c.handle(c.gen, event{kind: evReply})
			close(release)
			if !<-done {
				t.Fatal("sendUp returned false")
			}
			synctest.Wait()

			if got := up.written(); !slices.Equal(got, []string{"conversation.item.create"}) {
				t.Fatalf("frames while replying = %v, want only [conversation.item.create]", got)
			}
			c.mu.Lock()
			owed := c.createOwed
			c.mu.Unlock()
			if !owed {
				t.Fatal("createOwed was not set when evReply started during item write")
			}
			c.handle(c.gen, event{kind: evTurnEnd})
			synctest.Wait()

			want := []string{"conversation.item.create", "response.create"}
			if got := up.written(); !slices.Equal(got, want) {
				t.Fatalf("frames after evTurnEnd = %v, want %v", got, want)
			}
		})
	})
}
