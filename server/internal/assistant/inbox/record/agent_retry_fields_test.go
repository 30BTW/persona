// The retry bookkeeping survives an item's JSON round-trip (stored inbox rows): a restarted manager keeps the
// attempts and the backoff.
package record

import (
	"encoding/json"
	"testing"
	"time"
)

func TestInboxAgentRetryFieldsPersist(t *testing.T) {
	retryAfter := time.Now().UTC().Add(5 * time.Minute)
	a := InboxAgent{State: AgentQueued, Attempts: 2, RetryAfter: &retryAfter}
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	var got InboxAgent
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.State != AgentQueued || got.Attempts != 2 || got.RetryAfter == nil ||
		!got.RetryAfter.Equal(retryAfter) {
		t.Fatalf("round-trip lost the retry fields: %+v from %s", got, raw)
	}
}
