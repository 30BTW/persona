package pushburst_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func reviewedPermission() proto.Interaction {
	return proto.Interaction{
		ID: "ix_review", Kind: proto.IxPermission, MachineID: "m1", SessionID: "s1",
		Summary: "Approve the tone proposal", RequiresReview: true,
	}
}

// A manager-owned approval that requires opening the full card must not carry the permission category's
// one-tap Allow action: the notification opens the card instead. The flag reaches both the top-level payload
// field and its card mirror, which clients read independently.
func TestRequiresReviewPermissionPushOpensCard(t *testing.T) {
	ix := reviewedPermission()
	p := pushburst.InteractionPayloadIn(i18n.En, ix, "box")
	aps := p["aps"].(map[string]any)
	if aps["category"] != "INTERACTION_INPUT" {
		t.Fatalf("category = %v, want INTERACTION_INPUT", aps["category"])
	}
	if p["requires_review"] != true {
		t.Fatalf("top-level requires_review = %v, want true", p["requires_review"])
	}
	card, ok := p["card"].(map[string]any)
	if !ok {
		t.Fatalf("payload has no card mirror: %#v", p["card"])
	}
	if card["requires_review"] != true {
		t.Fatalf("card.requires_review = %v, want true", card["requires_review"])
	}
}

// The manager sends the flag both on the interaction and in its generated card mirror. Decoding that wire shape
// must still drive the same push projection.
func TestRequiresReviewCardMirrorWirePush(t *testing.T) {
	raw := `{
		"id": "ix_review",
		"kind": "permission",
		"machine_id": "m1",
		"session_id": "s1",
		"requires_review": true,
		"card": {"card_class": "approve", "requires_review": true}
	}`
	var ix proto.Interaction
	if err := json.Unmarshal([]byte(raw), &ix); err != nil {
		t.Fatal(err)
	}
	if !ix.RequiresReview {
		t.Fatal("top-level requires_review did not decode")
	}
	p := pushburst.InteractionPayloadIn(i18n.En, ix, "box")
	if p["aps"].(map[string]any)["category"] != "INTERACTION_INPUT" {
		t.Fatalf("category = %v, want INTERACTION_INPUT", p["aps"].(map[string]any)["category"])
	}
	if p["requires_review"] != true {
		t.Fatalf("requires_review = %v, want true", p["requires_review"])
	}
}

// Ordinary permission cards keep the Allow action and carry no review fields.
func TestOrdinaryPermissionPushUnchanged(t *testing.T) {
	ix := proto.Interaction{ID: "ix_ok", Kind: proto.IxPermission, MachineID: "m1", SessionID: "s1", Summary: "Run tests"}
	p := pushburst.InteractionPayloadIn(i18n.En, ix, "box")
	aps := p["aps"].(map[string]any)
	if aps["category"] != "INTERACTION_PERMISSION" {
		t.Fatalf("category = %v, want INTERACTION_PERMISSION", aps["category"])
	}
	if _, ok := p["requires_review"]; ok {
		t.Fatalf("ordinary card carries requires_review: %#v", p["requires_review"])
	}
	if _, ok := p["card"]; ok {
		t.Fatalf("ordinary card carries a card mirror: %#v", p["card"])
	}
}
