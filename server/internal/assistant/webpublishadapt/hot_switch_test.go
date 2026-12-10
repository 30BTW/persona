package webpublishadapt_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/modruntime"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type blockingDraftHub struct {
	*fakeHubClient
	submitted, release chan struct{}
}

func (h blockingDraftHub) ArtifactsDraftSubmit(ctx context.Context, req assistantwire.ArtifactDraftSubmitParams) (assistantwire.ArtifactDraftSubmitResult, error) {
	close(h.submitted)
	select {
	case <-h.release:
		return h.fakeHubClient.ArtifactsDraftSubmit(ctx, req)
	case <-ctx.Done():
		return assistantwire.ArtifactDraftSubmitResult{}, ctx.Err()
	}
}

type publishingSwitchHost struct {
	*fakeHost
	hub webpublishadapt.HubClient
}

func (h publishingSwitchHost) HubClient() webpublishadapt.HubClient { return h.hub }

func TestHotWebPublishingSettlesTheOriginalCall(t *testing.T) {
	const moduleID = "web-publishing"
	mods := kernel.Builtin()
	idx := slices.IndexFunc(mods, func(m modapi.Module) bool { return m.Info().ID == moduleID })
	if idx < 0 {
		t.Skip("web publishing is excluded from this build")
	}
	for _, early := range []bool{true, false} {
		timing := "registered waiter"
		if early {
			timing = "early settlement"
		}
		t.Run(timing, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			const published = "https://pages.example.com/shared/"
			hub := blockingDraftHub{newFakeHubClient(), make(chan struct{}), make(chan struct{})}
			hub.submitRes = assistantwire.ArtifactDraftSubmitResult{
				DraftID: "draft_fixture", Revision: 1, Status: assistantwire.ArtifactSubmitPendingConfirmation,
				PreviewURL: "https://pages.example.com/preview/", FileCount: 1,
			}
			host := newFakeHost(hub.fakeHubClient)
			card, dismissEarly := make(chan proto.Interaction, 1), make(chan struct{})
			host.askFn = func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
				card <- ix
				select {
				case <-dismissEarly:
				case <-host.dismissedCh:
				case <-ctx.Done():
					return proto.Resolution{}, ctx.Err()
				}
				return proto.Resolution{Dismiss: true}, nil
			}
			port := webpublishadapt.NewPort(publishingSwitchHost{host, hub})
			var runtime modruntime.Runtime
			runtime.Load(mods[idx:idx+1], nil, modapi.Ports{WebPublish: port}, nil,
				func(_ string, handler http.HandlerFunc) http.HandlerFunc { return handler }, t.Logf)
			assertTools := func(on bool) {
				t.Helper()
				for _, name := range mods[idx].Info().MCPTools {
					if _, ok := runtime.Current().Kernel().MCPTool(name); ok != on {
						t.Fatalf("tool %s registered = %v, want %v", name, ok, on)
					}
				}
				if runtime.Current().Kernel().WebPublish() != port {
					t.Fatal("switch replaced the manager's web publishing port")
				}
			}
			set := func(off []string) {
				t.Helper()
				if err := runtime.Publish(settings.ModuleSwitch{Disabled: off}, func(bool) {}); err != nil {
					t.Fatal(err)
				}
			}
			assertTools(true)
			tool, _ := runtime.Current().Kernel().MCPTool(modapi.WebPublishToolName)
			type toolReply struct {
				result modapi.ToolResult
				err    error
			}
			reply := make(chan toolReply, 1)
			go func() {
				res, err := tool.Run(ctx, modapi.ToolCall{Machine: "mac-1", Session: "conv-1",
					Args: modapi.ToolArgs(`{"title":"Example","html":"<p>Example</p>"}`)})
				reply <- toolReply{res, err}
			}()
			select {
			case <-hub.submitted:
			case res := <-reply:
				t.Fatalf("publish ended before the draft: %+v", res)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			waitCard := func() proto.Interaction {
				t.Helper()
				select {
				case ix := <-card:
					return ix
				case <-ctx.Done():
					t.Fatal("the publishing call did not reach confirmation")
					return proto.Interaction{}
				}
			}
			ev := assistantwire.ArtifactDraftSettledEvent{
				DraftID: "draft_fixture", ArtifactID: "page_fixture", Status: assistantwire.ArtifactDraftPublished, URL: published, Version: 1,
			}
			if !early {
				close(hub.release)
				ev.InteractionID = wireids.InteractionID(waitCard().ID)
			}
			set([]string{moduleID})
			assertTools(false)
			raw, err := json.Marshal(ev)
			if err != nil || !runtime.Current().Kernel().WebPublish().OnHubEvent(assistantwire.EventArtifactDraftSettled, raw) {
				t.Fatalf("hub settlement did not reach the port: %v", err)
			}
			if early {
				set(nil)
				close(hub.release)
				waitCard()
				close(dismissEarly)
			}
			select {
			case res := <-reply:
				var out modapi.WebPublishResult
				if res.err != nil || json.Unmarshal([]byte(res.result.Text), &out) != nil ||
					out.Status != modapi.WebPublishOutcomePublished || out.URL != published {
					t.Fatalf("original publish = %+v", res)
				}
			case <-ctx.Done():
				t.Fatal("the original publishing waiter did not finish")
			}
			set(nil)
			assertTools(true)
		})
	}
}
