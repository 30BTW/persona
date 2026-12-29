package extmgr

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

type previewConnector struct {
	preview *proto.ApprovalMessagePreview
}

func (*previewConnector) ID() string   { return "prevext" }
func (*previewConnector) Name() string { return "PreviewExt" }
func (*previewConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions}}
}
func (*previewConnector) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (*previewConnector) Actions() []proto.Tool {
	return []proto.Tool{{Name: "prevext_send"}}
}
func (c *previewConnector) Describe(_ context.Context, name string, _ json.RawMessage) (connector.Action, string, error) {
	return connector.Action{Name: name, Preview: c.preview}, "Send preview", nil
}
func (*previewConnector) Do(context.Context, string, json.RawMessage) (string, error) {
	return "sent", nil
}

func TestConnectorCardCarriesMessagePreviewAndReviewFloor(t *testing.T) {
	ctx := context.Background()
	h := newTestManager(t)
	h.startConnectorGate(ctx)
	c := &previewConnector{preview: &proto.ApprovalMessagePreview{
		Channel: "larkx_send", Operation: "send", TargetName: "Release chat", TargetID: "oc_release",
		Body: "hello", OriginalRunes: 5,
	}}
	if err := h.addConnector(c); err != nil {
		t.Fatal(err)
	}
	var got proto.Interaction
	yes := true
	hubOf(h).answer = func(ix proto.Interaction) proto.Resolution {
		got = ix
		return proto.Resolution{Allow: &yes}
	}
	ownerCtx := connector.WithOwnerCaller(ctx)
	if res := h.callConnector(ownerCtx, asker{machine: "box", session: "conv-preview"}, "prevext_send", json.RawMessage(`{"text":"hello"}`)); res.IsError {
		t.Fatalf("callConnector failed: %+v", res)
	}
	if got.MessagePreview == nil || got.MessagePreview.Body != "hello" || got.MessagePreview.TargetName != "Release chat" {
		t.Fatalf("card preview = %+v", got.MessagePreview)
	}
	if got.RequiresReview {
		t.Fatal("full preview without editable text must not require review")
	}

	c.preview = nil
	if res := h.callConnector(ownerCtx, asker{machine: "box", session: "conv-preview"}, "prevext_send", json.RawMessage(`{"text":"hello"}`)); res.IsError {
		t.Fatalf("callConnector without preview failed: %+v", res)
	}
	if !got.RequiresReview {
		t.Fatal("outward card with absent preview and no editable text must require review")
	}
}
