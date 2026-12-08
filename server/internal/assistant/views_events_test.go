//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type viewEventHub struct {
	*fakeHub
	views chan wire.AssistantView
}

func (f *viewEventHub) Broadcast(ctx context.Context, b Broadcast) {
	f.fakeHub.Broadcast(ctx, b)
	var event struct {
		Type string             `json:"type"`
		View wire.AssistantView `json:"view"`
	}
	if json.Unmarshal(b.Message, &event) == nil && event.Type == "assistant_view" {
		select {
		case f.views <- event.View:
		default:
		}
	}
}

func TestViewNotificationsCoalesceLatestVersion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the second ViewChanged gathers changes for passes on the bubble's clock
		f := newFakeHub().withMachine()
		f.ownModels = true // no fake model, unlike newViewService's hub: its server's listener would hold the bubble's clock
		hub := &viewEventHub{fakeHub: f, views: make(chan wire.AssistantView, 4)}
		s := newServiceOnOpts(t, f, &fakeViewsStore{}, Options{Hub: hub})
		for _, version := range []int64{1, 3, 2} {
			s.viewsComp().ViewChanged(wire.AssistantView{ID: "view_example", Conversation: "conversation-a", Version: version})
		}
		select {
		case v := <-hub.views:
			if v.Version != 3 || v.Conversation != "conversation-a" {
				t.Fatalf("event %+v", v)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("coalesced event timed out")
		}
		if s.viewsComp().ViewEventsWaiting() != 0 {
			t.Fatal("event left queued")
		}
	})
}
