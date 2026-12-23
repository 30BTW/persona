package host

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/hostpressure"
	"github.com/nwverse/persona/server/internal/extension/hostpressure/pressurewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// host.pressure is the host's own answer: an extension with no scope at all gets it, and the spec's Handle (where
// extmgr checks scopes) never sees the call.
func TestHostPressureNeedsNoScope(t *testing.T) {
	s := spec(t, "rpc")
	s.Startup = true
	reached := make(chan string, 4)
	s.Handle = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		reached <- method
		return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: "no scope"}
	}
	p := running(t, s)

	var got pressurewire.Snapshot
	if err := p.Call(context.Background(), "demo.pressure", nil, &got); err != nil {
		t.Fatal(err)
	}
	if got.Tier != pressurewire.TierL0 || len(got.Reasons) != 1 || got.Reasons[0] != pressurewire.ReasonSamplerUnavailable {
		t.Fatalf("without a sampler: %+v", got)
	}

	defer hostpressure.ProvideForeground(func() pressurewire.Foreground { return pressurewire.Foreground{DBWaiting: 1} })()
	sampler := hostpressure.NewSampler()
	want := sampler.Sample(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	defer hostpressure.Install(sampler)()
	got = pressurewire.Snapshot{}
	if err := p.Call(context.Background(), "demo.pressure", nil, &got); err != nil {
		t.Fatal(err)
	}
	if got.Tier != pressurewire.TierL2 || got.SampledAtUnixMS != want.SampledAtUnixMS || got.Reasons[0] != pressurewire.ReasonDBForegroundWait ||
		got.DBFgWaiting != 1 || !got.ForegroundKnown {
		t.Fatalf("installed sampler: got %+v, want %+v", got, want)
	}
	select {
	case m := <-reached:
		t.Fatalf("host.pressure reached the spec's Handle (%s)", m)
	default:
	}
}

// A spec with no Handle still answers host.pressure; any other call it is asked gets the peer's own "no handler".
func TestHostPressureWithoutHandle(t *testing.T) {
	s := spec(t, "rpc")
	s.Startup = true
	s.Handle = nil
	p := running(t, s)

	var got pressurewire.Snapshot
	if err := p.Call(context.Background(), "demo.pressure", nil, &got); err != nil {
		t.Fatal(err)
	}
	if got.Tier != pressurewire.TierL0 || len(got.Reasons) != 1 || got.Reasons[0] != pressurewire.ReasonSamplerUnavailable {
		t.Fatalf("without a sampler: %+v", got)
	}
	var out string
	if err := p.Call(context.Background(), "demo.ask", nil, &out); err == nil || !strings.Contains(err.Error(), "no handler for demo.secret") {
		t.Fatalf("a call with no Handle: %q, %v", out, err)
	}
}
