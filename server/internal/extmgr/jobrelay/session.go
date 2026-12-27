// Package jobrelay passes one transcription job between the extension that asked for it and the service that does it,
// and ends a live one whose service the owner no longer chooses. The bridge that opens the two connections decides who
// may have a job, and which service is chosen (server/internal/extmgr/transcription_bridge.go).
//
//persona:layer application
package jobrelay

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/extwire"
)

const (
	// FrameWait bounds one frame to the extension: a reader that stalls is disconnected, so nothing piles up here.
	FrameWait = 10 * time.Second
	// EndWait is how long a live job of a service no longer chosen has for its last sentences.
	EndWait = 15 * time.Second
)

// Session is one job: the extension's connection and the service's. Make it with New; Run passes its frames on.
type Session struct {
	ctx                context.Context
	cancel             context.CancelFunc
	extension          *websocket.Conn
	service            *websocket.Conn
	chosen             func(context.Context) bool
	frameWait, endWait time.Duration

	// live: a live job that was not told to end yet. A replay job stays with its service, which has the audio already.
	live atomic.Bool
	// ended: the job was ended here, so nothing more of the extension's reaches the service. sendMu keeps the end
	// frame the last one.
	ended  atomic.Bool
	sendMu sync.Mutex
	once   sync.Once
}

// New is the job between the two connections, over at the latest with ctx. chosen says whether its service is the one
// chosen now. frameWait and endWait are FrameWait and EndWait, shorter in tests.
func New(ctx context.Context, extension, service *websocket.Conn, chosen func(context.Context) bool, frameWait, endWait time.Duration) *Session {
	ctx, cancel := context.WithCancel(ctx)
	return &Session{ctx: ctx, cancel: cancel, extension: extension, service: service, chosen: chosen, frameWait: frameWait, endWait: endWait}
}

// Run passes the frames on, both ways, until one side ends; both connections are closed then.
func (s *Session) Run() {
	defer s.Close()
	var wg sync.WaitGroup
	wg.Go(func() { // audio and control frames
		defer s.Close()
		for {
			typ, data, err := s.extension.Read(s.ctx)
			if err != nil || s.send(typ, data) != nil {
				return
			}
			if typ == websocket.MessageText {
				s.noteControl(data)
			}
		}
	})
	wg.Go(func() { // results; no more than the one frame in flight is held here
		defer s.Close()
		for {
			typ, data, err := s.service.Read(s.ctx)
			if err != nil || s.answer(typ, data) != nil {
				return
			}
		}
	})
	wg.Wait()
}

// Close ends the job at once. It may be called again, and from anywhere.
func (s *Session) Close() {
	s.once.Do(func() {
		s.cancel()
		_ = s.extension.CloseNow()
		_ = s.service.CloseNow()
	})
}

func (s *Session) answer(typ websocket.MessageType, data []byte) error {
	ctx, cancel := context.WithTimeout(s.ctx, s.frameWait)
	defer cancel()
	return s.extension.Write(ctx, typ, data)
}

// send passes one of the extension's frames on. What comes after the job was ended here is dropped.
func (s *Session) send(typ websocket.MessageType, data []byte) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.ended.Load() {
		return nil
	}
	return s.service.Write(s.ctx, typ, data)
}

// noteControl follows the job by the extension's own frames, once they were passed on. The choice may have changed
// while the job was dialed, so it is looked at again before any audio.
func (s *Session) noteControl(data []byte) {
	var f extwire.TranscriptionFrame
	if json.Unmarshal(data, &f) != nil {
		return
	}
	switch {
	case f.Type == extwire.TFStart && f.Mode == extwire.TranscriptionLive:
		s.live.Store(true)
		s.EndIfUnchosen()
	case f.Type == extwire.TFEnd:
		s.live.Store(false)
	}
}

// EndIfUnchosen ends a live job whose service is not the one chosen now, as the extension would end it: the service is
// told there is no more audio and its last sentences still come, within endWait. The extension is passed the same end
// frame, so its next audio opens a job of the service chosen now.
func (s *Session) EndIfUnchosen() {
	if !s.live.Load() || s.chosen(s.ctx) || !s.live.CompareAndSwap(true, false) {
		return
	}
	s.ended.Store(true)
	time.AfterFunc(s.endWait, s.Close)
	end, _ := json.Marshal(extwire.TranscriptionFrame{Type: extwire.TFEnd})
	s.sendMu.Lock()
	err := s.service.Write(s.ctx, websocket.MessageText, end)
	s.sendMu.Unlock()
	if err != nil || s.answer(websocket.MessageText, end) != nil {
		s.Close()
	}
}
