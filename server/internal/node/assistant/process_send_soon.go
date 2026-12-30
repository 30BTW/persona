package assistant

import (
	"context"
	"time"
)

// SendNowSoon asks Claude Code to take waiting urgent input at once, without marking StopUser. A failure is only
// logged: the input is already written.
func (p *Process) SendNowSoon() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := p.ControlAnswer(ctx, map[string]any{"subtype": "interrupt", "send_now": true})
		if on := p.Connection(); err != nil && on != nil {
			on.AssistantLog("assistant %s: urgent send_now interrupt: %v", shortID(p.ID()), err)
		}
	}()
}
