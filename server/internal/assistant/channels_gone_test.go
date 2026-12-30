//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/channel"
)

// The owner is told why the machine is gone. Clear OnIt without claiming success.
func TestChannelRunOnAMachineGoneIsAnswered(t *testing.T) {
	needsLarkLayer(t)
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	f.devices = []Device{{ID: "server", Name: "server", Online: true, Reachable: true}} // "box" is not configured any more
	f.devicesFull = true
	var reacts []string
	f.answerApp(AppFeishu, FeishuReact, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		reacts = append(reacts, m["emoji"].(string))
		return map[string]any{"reaction_id": "r2"}, nil
	})
	unreacted := 0
	f.answerApp(AppFeishu, FeishuUnreact, func(json.RawMessage) (any, error) { unreacted++; return map[string]any{}, nil })
	s := newTestService(t, f)
	r := &channel.Run{ID: "fb_om_m1", Channel: channel.Feishu, MachineID: "box", SessionID: "a1", ReplyTo: "om_m1", Label: "Claude",
		Started: time.Now(), Ext: map[string]string{"reaction": "r1"}}
	s.watchChannelRun(lostRun(t, s, r))

	if len(*posts) != 1 {
		t.Fatalf("posts %v", *posts)
	}
	if card, _ := (*posts)[0]["card"].(string); !strings.Contains(card, "不在 Persona 里") {
		t.Fatalf("card %s", card)
	}
	if unreacted != 1 || len(reacts) != 0 {
		t.Fatalf("reactions: off %d, on %v", unreacted, reacts)
	}
	if runWaits(s, "fb_om_m1") {
		t.Fatal("the run is still waiting")
	}
}

// goneRun is a Feishu run on machine "box", waiting in the channels' state.
func goneRun(t *testing.T, s *Service) *channelbook.Turn {
	t.Helper()
	r := &channel.Run{ID: "fb_om_m1", Channel: channel.Feishu, MachineID: "box", SessionID: "a1", ReplyTo: "om_m1", Label: "Claude",
		Started: time.Now(), Ext: map[string]string{"reaction": "r1"}}
	return lostRun(t, s, r)
}

// lostRun is r as s finds it in the store: nothing follows it yet.
func lostRun(t *testing.T, s *Service, r *channel.Run) *channelbook.Turn {
	t.Helper()
	if err := s.store().PutSetting(t.Context(), channelbook.StateKey, storedChannels{Runs: []*channel.Run{r}}); err != nil {
		t.Fatal(err)
	}
	s.channelBook.Store(nil)
	return s.channels().Lost()[0]
}

// The note of a run whose machine was removed that does not get out the first time is tried again until it does.
func TestChannelRunOnAMachineGoneTriesAgain(t *testing.T) {
	needsLarkLayer(t)
	old := channelGoneRetry
	channelGoneRetry = 10 * time.Millisecond
	t.Cleanup(func() { channelGoneRetry = old })
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	f.devices, f.devicesFull = []Device{{ID: "server", Name: "server", Online: true, Reachable: true}}, true
	f.answerApp(AppFeishu, FeishuReact, func(json.RawMessage) (any, error) { return map[string]any{"reaction_id": "r2"}, nil })
	f.answerApp(AppFeishu, FeishuUnreact, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	tries := 0
	f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		tries++
		if tries == 1 {
			return nil, bus.ErrOffline // the hub's connection dropped: nothing went out
		}
		return map[string]any{"message_id": "om_card"}, nil
	})
	s := newTestService(t, f)
	r := goneRun(t, s)
	done := make(chan struct{})
	go func() { s.watchChannelRun(r); close(done) }()
	recvWithin(t, done, 5*time.Second, "the run was left waiting")
	if tries != 2 {
		t.Fatalf("tries %d", tries)
	}
	if runWaits(s, "fb_om_m1") {
		t.Fatal("the run is still waiting")
	}
}

// Not confirmed removed (the hub's list is not complete yet, the machine is one it keeps out of the list for now, or
// it is listed but offline): the run is watched as before, not ended as gone.
func TestChannelRunMachineNotConfirmedGone(t *testing.T) {
	for _, c := range []struct {
		name    string
		devices []Device
		full    bool
		others  []string
	}{
		{"list not complete", []Device{{ID: "server", Online: true}}, false, nil},
		{"kept out (pending, absorbed)", []Device{{ID: "server", Online: true}}, true, []string{"box"}},
		{"listed but offline", []Device{{ID: "server", Online: true}, {ID: "box", Online: false}}, true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, posts := feishuHub("ou_a", time.Unix(100, 0))
			f.devices, f.devicesFull, f.devicesOther = c.devices, c.full, c.others
			s := newTestService(t, f)
			if s.machineRemoved(t.Context(), "box") {
				t.Fatal("judged removed")
			}
			r := goneRun(t, s)
			watched := make(chan struct{})
			go func() { defer close(watched); s.watchChannelRun(r) }()
			// The watcher's first decision: gone, it answers the run and never follows it; not gone, it follows it.
			waitFor(t, "the run followed", func() bool {
				return slices.Contains(s.channels().Following(), [2]string{"box", "a1"})
			})
			if len(*posts) != 0 {
				t.Fatalf("answered: %v", *posts)
			}
			if !runWaits(s, "fb_om_m1") {
				t.Fatal("the run was dropped")
			}
			if err := s.channels().StopRuns(channelpace.NewBinding(channel.Feishu, "", 0, 0, 0), "a1"); err != nil {
				t.Fatal(err)
			}
			recvWithin(t, watched, 5*time.Second, "the watcher did not end with its run")
		})
	}
}
