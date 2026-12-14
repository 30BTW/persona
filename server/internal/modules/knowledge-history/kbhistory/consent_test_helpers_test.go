package kbhistory

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

func mustRegenerate(t *testing.T, p *Plan, chats []connectorwire.HistoryChat, now time.Time) {
	t.Helper()
	if err := p.Regenerate(chats, now); err != nil {
		t.Fatal(err)
	}
}
