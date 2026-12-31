package meetingbook

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
)

// pluginRecapHost is the delivery-side host for plugin-owned Feishu tests: the native sender is skipped with the
// sentinel error, while the generic channels fan-out is controlled by the test.
type pluginRecapHost struct {
	C5c2Assistant
	channelCalls int
	per          map[string]error
	channelErr   error
}

func (h *pluginRecapHost) MainSession(context.Context) (string, string) { return "m1", "main" }
func (h *pluginRecapHost) WebBase(context.Context) string               { return "" }
func (h *pluginRecapHost) FeishuPushKeyed(context.Context, string, string, string, string, string) error {
	return ErrFeishuPluginOwned
}
func (h *pluginRecapHost) ChannelPushTo(_ context.Context, _, _, _, _, _ string, _ func(string) bool) (map[string]error, error) {
	h.channelCalls++
	return h.per, h.channelErr
}

func newPluginRecapBackend(h *pluginRecapHost) *c5c2Backend {
	return &c5c2Backend{ports: (&Ports{}).WithC5c2Assistant(NewC5c2Assistant(h, C5c2Deps{}))}
}

// When the first [feishu, channels] push's channels fan-out returns (nil, err) (ChannelsNow failed), the held Feishu
// result must reconcile to unknown against the requested channels destination exactly once. The channelsPer != nil
// guard would otherwise fall into the Feishu-only retry branch and call ChannelPushTo a second time.
func TestPluginOwnedFeishuChannelsErrorReconcilesOnce(t *testing.T) {
	h := &pluginRecapHost{channelErr: errors.New("channels now unavailable")}
	backend := newPluginRecapBackend(h)

	out, err := backend.Deliver(t.Context(), DeliverRequest{
		Kind:          DeliverDayRecap,
		OccurrenceKey: "day_recap_channels_error",
		Title:         "Day recap",
		Body:          "Done today.",
		Destinations:  []string{DestinationFeishu, DestinationChannels},
	})
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if h.channelCalls != 1 {
		t.Fatalf("ChannelPushTo called %d times, want exactly 1", h.channelCalls)
	}
	var feishu, channels *DestinationResult
	for i := range out.Results {
		switch out.Results[i].Destination {
		case DestinationFeishu:
			feishu = &out.Results[i]
		case DestinationChannels:
			channels = &out.Results[i]
		}
	}
	if feishu == nil || feishu.State != "unknown" {
		t.Fatalf("Feishu = %+v, want unknown: %+v", feishu, out.Results)
	}
	if channels == nil || channels.State != "unknown" {
		t.Fatalf("channels = %+v, want unknown: %+v", channels, out.Results)
	}
	if !out.Unknown {
		t.Fatalf("a channels fan-out error must mark the aggregate unknown: %+v", out.Results)
	}
}

// A successful first push reconciles the held Feishu result to sent after one channels fan-out.
func TestPluginOwnedFeishuFirstPushReconcilesSent(t *testing.T) {
	h := &pluginRecapHost{per: map[string]error{channel.Feishu: nil}}
	backend := newPluginRecapBackend(h)

	out, err := backend.Deliver(t.Context(), DeliverRequest{
		Kind:          DeliverDayRecap,
		OccurrenceKey: "day_recap_ok",
		Title:         "Day recap",
		Body:          "Done today.",
		Destinations:  []string{DestinationFeishu, DestinationChannels},
	})
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if h.channelCalls != 1 {
		t.Fatalf("ChannelPushTo called %d times, want exactly 1", h.channelCalls)
	}
	if got := resultState(out, DestinationFeishu); got != "sent" {
		t.Fatalf("Feishu = %q, want sent: %+v", got, out.Results)
	}
}

func resultState(out DeliverResult, destination string) string {
	for _, r := range out.Results {
		if r.Destination == destination {
			return r.State
		}
	}
	return ""
}
