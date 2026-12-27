package knowledge

import (
	"context"
	"errors"
	"sync"

	"github.com/nwverse/persona/server/internal/kb"
)

// kbModel is the knowledge base's model for one purpose (kb.compress, kb.project, kb.items, kb.dedupe, kb.moments, kb.topics):
// the assistant's model configuration (models.go), resolved at every call. A paused model comes back as one
// (ai.IsPaused).
func (c *Component) kbModel(purpose string) kb.Model { return c.host.PurposeModel(purpose) }

type chatCompressionWriter struct {
	compressor kb.ChatCompressor
	builtin    bool
}

// Each selection has its own identity. A scan captured before a handoff
// cannot admit another chat, including when the builtin writer is restored.
type chatCompressionSlot struct {
	mu       sync.Mutex
	writer   *chatCompressionWriter
	inFlight chan struct{}
	draining bool
	closed   bool
}

func (s *chatCompressionSlot) selected() *chatCompressionWriter {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writer
}

// begin reserves the writer through publication of its result. Release must
// run even when the writer fails.
func (s *chatCompressionSlot) begin(writer *chatCompressionWriter) (func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if writer == nil || writer != s.writer || s.draining || s.inFlight != nil {
		return nil, false
	}
	s.inFlight = make(chan struct{})
	return func() {
		s.mu.Lock()
		close(s.inFlight)
		s.inFlight = nil
		s.mu.Unlock()
	}, true
}

func (s *chatCompressionSlot) switchTo(ctx context.Context, writer *chatCompressionWriter) error {
	s.mu.Lock()
	if s.closed || s.draining {
		s.mu.Unlock()
		return errors.New("chat compression writer is closed or already draining")
	}
	s.draining = true
	done := s.inFlight
	s.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.draining = false
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.closed {
		return errors.New("chat compression writer is closed")
	}
	s.writer = writer
	return nil
}

func (s *chatCompressionSlot) stop() {
	s.mu.Lock()
	s.closed, s.writer = true, nil
	done := s.inFlight
	s.mu.Unlock()
	if done != nil {
		<-done
	}
}

// SetChatCompressor switches the in-process chat compression implementation
// after draining the current job. A nil compressor disables the port.
func (c *Component) SetChatCompressor(ctx context.Context, compressor kb.ChatCompressor) error {
	var writer *chatCompressionWriter
	if compressor != nil {
		writer = &chatCompressionWriter{compressor: compressor}
	}
	return c.switchChatCompressor(ctx, writer)
}

// RestoreBuiltinChatCompressor drains the current job and resumes from the
// same on-disk checkpoint using the original purpose model.
func (c *Component) RestoreBuiltinChatCompressor(ctx context.Context) error {
	return c.switchChatCompressor(ctx, &chatCompressionWriter{builtin: true})
}

func (c *Component) switchChatCompressor(ctx context.Context, writer *chatCompressionWriter) error {
	if err := c.kb.chatCompression.switchTo(ctx, writer); err != nil {
		return err
	}
	c.Wake()
	return nil
}
