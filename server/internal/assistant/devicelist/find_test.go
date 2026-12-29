package devicelist

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestFindPreservesFetchErrorAndLocatesDevice(t *testing.T) {
	list := []assistantwire.Device{
		{ID: "node-a", Name: "Node A", Online: true},
		{ID: "node-b", Name: "Node B", Online: false},
	}

	if d, ok, err := Find(list, "node-a", nil); err != nil || !ok || !d.Online {
		t.Fatalf("Find(node-a) = (%+v, %v, %v), want online node-a", d, ok, err)
	}
	if d, ok, err := Find(list, "node-b", nil); err != nil || !ok || d.Online {
		t.Fatalf("Find(node-b) = (%+v, %v, %v), want offline node-b", d, ok, err)
	}
	if _, ok, err := Find(list, "node-missing", nil); err != nil || ok {
		t.Fatalf("Find(node-missing) = (ok=%v, err=%v), want (false, nil)", ok, err)
	}

	if _, ok, err := Find(nil, "node-a", context.DeadlineExceeded); !errors.Is(err, context.DeadlineExceeded) || ok {
		t.Fatalf("Find with deadline error = (ok=%v, err=%v), want (false, DeadlineExceeded)", ok, err)
	}
}

func TestReachabilityRequiresConnectionEvidence(t *testing.T) {
	list := []assistantwire.Device{
		{ID: "connected", Reachable: true},
		{ID: "slow", StatusTimedOut: true},
		{ID: "reconnecting", Online: true},
		{ID: "disconnected"},
	}
	if got := Reachability(list, context.DeadlineExceeded); len(got) != 0 {
		t.Fatalf("failed inventory supplied evidence: %v", got)
	}
	got := Reachability(list, nil)
	if up, ok := got["disconnected"]; !ok || up || !got["connected"] || len(got) != 2 {
		t.Fatalf("only a confirmed disconnect may be offline: %v", got)
	}
}
