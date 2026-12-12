package startops

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type InteractiveStore interface {
	EnqueueAssistantTurn(context.Context, db.AssistantTurn) (*db.AssistantTurn, error)
	AssistantTurn(context.Context, string) (*db.AssistantTurn, error)
	ClaimAssistantTurn(context.Context) (*db.AssistantTurn, error)
	SettleAssistantTurn(context.Context, db.AssistantTurn, string, json.RawMessage, time.Duration) error
	RecoverAssistantTurns(context.Context, time.Time, time.Time) error
}

const (
	interactiveTurnStale     = 4 * time.Minute
	interactiveTurnRetention = 7 * 24 * time.Hour
)

func WakeInteractiveTurns(wake chan<- struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func RunInteractiveTurns(ctx context.Context, store func() InteractiveStore, wake <-chan struct{}, run func(context.Context, InteractiveStore, db.AssistantTurn), logf func(string, ...any)) {
	// Keep the number of simultaneous cold starts bounded without making one
	// slow launcher stop unrelated turns from reaching their computers.
	for range 2 {
		go interactiveTurnWorker(ctx, store, wake, run, logf)
	}
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for ctx.Err() == nil {
		if st := store(); st != nil {
			bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
			now := time.Now()
			if err := st.RecoverAssistantTurns(bounded, now.Add(-interactiveTurnStale), now.Add(-interactiveTurnRetention)); err != nil {
				logf("assistant turns: recover queue: %v", err)
			}
			cancel()
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}

func interactiveTurnWorker(ctx context.Context, store func() InteractiveStore, wake <-chan struct{}, run func(context.Context, InteractiveStore, db.AssistantTurn), logf func(string, ...any)) {
	// The timer also covers rows enqueued just before a manager restart and
	// wakes the second worker when both admission signals merged into one.
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		if st := store(); st != nil {
			claim, cancel := context.WithTimeout(ctx, 5*time.Second)
			row, err := st.ClaimAssistantTurn(claim)
			cancel()
			if err != nil {
				logf("assistant turns: claim: %v", err)
			} else if row != nil {
				run(ctx, st, *row)
				continue
			}
		}
		select {
		case <-ctx.Done():
		case <-wake:
		case <-tick.C:
		}
	}
}
