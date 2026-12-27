package runtimeextras

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSanitizeAskInteractionClearsReviewFlag(t *testing.T) {
	got := SanitizeAskInteraction(proto.Interaction{Kind: proto.IxPermission, RequiresReview: true}, false, "", "")
	if got.RequiresReview {
		t.Fatalf("node-supplied review flag survived: %+v", got)
	}
}
