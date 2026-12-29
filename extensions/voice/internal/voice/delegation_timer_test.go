package voice

import (
	"context"
	"io"
	"log"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Reusing a delegation id within toolCallWait replaces its pending timer: the
// old timer must not later fire the old delegation's text over the new one.
func TestDelegationTimerReplacementDoesNotFireOldText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c := &conversation{
			pl:          &Plugin{logger: log.New(io.Discard, "", 0)},
			ctx:         ctx,
			cancel:      cancel,
			version:     1,
			lang:        "en",
			p:           &Provider{ID: "rt", Dialect: DialectLive, Tools: new(true)},
			w:           liveWire{},
			out:         make(chan outFrame, 64),
			wake:        make(chan struct{}, 1),
			delegations: map[string]int{},
			pending:     map[string]*time.Timer{},
			unacked:     map[string]*sentWords{},
		}
		c.mu.Lock()
		c.handleLocked(c.gen, event{kind: evDelegation, id: "dlg-dup", text: "old task"})
		c.handleLocked(c.gen, event{kind: evDelegation, id: "dlg-dup", text: "new task"})
		pending := len(c.pending)
		c.mu.Unlock()
		if pending != 1 {
			t.Fatalf("pending delegation timers = %d, want 1", pending)
		}

		<-time.After(toolCallWait + gateWait + time.Second)
		synctest.Wait()

		c.mu.Lock()
		var texts []string
		for _, s := range c.queue {
			texts = append(texts, s.text)
		}
		c.mu.Unlock()
		joined := strings.Join(texts, "\n")
		if !strings.Contains(joined, "new task") || strings.Contains(joined, "old task") {
			t.Fatalf("timer handed over the wrong delegation text: %q", joined)
		}
	})
}
