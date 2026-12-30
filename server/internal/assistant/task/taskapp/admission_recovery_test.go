package taskapp

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestAdmissionSettlementStopsAtShutdownOrOwnershipChange(t *testing.T) {
	for _, stop := range []error{context.Canceled, db.ErrStartAttemptSuperseded, db.ErrTodoCompleted, db.ErrTodoRunChanged} {
		t.Run(stop.Error(), func(t *testing.T) {
			running, cancel := context.WithCancel(t.Context())
			defer cancel()
			if stop == context.Canceled {
				cancel()
			}
			calls := 0
			err := SettleAdmission(running, running, true, time.Second, db.ErrTaskPlanNotFound, t.Logf, func(write context.Context) error {
				calls++
				if write.Err() != nil {
					t.Fatal(write.Err())
				}
				if stop == context.Canceled {
					return errors.New("store unavailable")
				}
				return stop
			})
			if calls != 1 || !errors.Is(err, stop) {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}
