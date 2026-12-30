//go:build persona_core_only || persona_without_lark

package integration_test

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/proto"
)

// coreLarkStub is the chat layer used by the stop/fence tests when the Lark module is compiled out. It embeds the
// absent-channel layer and forwards posts through the core's real larkHost transport, whose appCall runs the
// roundbind send fence.
type coreLarkStub struct {
	larkhost.None

	host larkhost.Host
}

func newCoreLarkStub(h larkhost.Host) *coreLarkStub {
	return &coreLarkStub{host: h}
}

func init() {
	larkhost.Provide(larkhost.ModuleID, func(h larkhost.Host, _ larkhost.Start) larkhost.Layer {
		coreLarkSpyMu.Lock()
		spy := coreLarkLayerSpy
		coreLarkSpyMu.Unlock()
		if spy != nil {
			return spy(h)
		}
		return larkhost.None{}
	})

	activateCoreLarkLayer = func(t *testing.T) {
		if realLarkInBuild() {
			return
		}
		coreLarkSpyMu.Lock()
		coreLarkLayerSpy = func(h larkhost.Host) larkhost.Layer { return newCoreLarkStub(h) }
		coreLarkSpyMu.Unlock()
		t.Cleanup(func() {
			coreLarkSpyMu.Lock()
			coreLarkLayerSpy = nil
			coreLarkBeforeAskPost = nil
			coreLarkSpyMu.Unlock()
		})
	}
}

func (s *coreLarkStub) Status(ctx context.Context) (assistantwire.FeishuStatus, error) {
	var status assistantwire.FeishuStatus
	err := s.host.Call(ctx, assistantwire.FeishuStatusGet, map[string]any{}, &status)
	return status, err
}

func (s *coreLarkStub) Features(ctx context.Context) (assistantwire.FeishuFeatures, bool) {
	status, err := s.Status(ctx)
	return status.Features, err == nil && status.Ready
}

func (s *coreLarkStub) Post(ctx context.Context, to larkhost.Target, replyTo string, card *botcard.Card, fallback, key string) (string, error) {
	return s.host.Post(ctx, to, replyTo, card, fallback, key)
}

func (s *coreLarkStub) AskAnnounced(ix proto.Interaction) {
	status, err := s.Status(context.Background())
	if err != nil || !status.Ready || !status.Features.Cards || ix.Private || !ix.OwnerProposal {
		return
	}
	_ = s.AskPost(context.Background(), ix)
}

func (s *coreLarkStub) AskPost(ctx context.Context, ix proto.Interaction) error {
	invokeCoreLarkBeforeAskPost(ix)
	card := botcard.NewCard("Question", "blue", "").
		Markdown(ix.ID).
		Buttons(botcard.Btn("Yes", botcard.Primary, map[string]any{"a": "ix", "id": ix.ID}))
	_, err := s.host.Post(ctx, larkhost.Target{}, "", card, "", "")
	return err
}
