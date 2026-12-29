package settings

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings/featurechoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// PatchLabs writes the feature edit after the Labs patch; a stale expected channel is ErrLabsConflict and changes
// nothing.
func TestPatchLabsWritesTheFeatureEdit(t *testing.T) {
	beta, stable := "beta", "stable"
	var features featurechoice.Settings
	if err := PatchLabs(&features, assistantwire.UILabs{}, nil, nil, assistantwire.FeatureEdit{FeatureChannel: &beta,
		ExpectedFeatureChannel: &stable}); err != nil || features.Channel() != "beta" {
		t.Fatalf("first write: err %v, channel %q", err, features.Channel())
	}
	err := PatchLabs(&features, assistantwire.UILabs{}, nil, nil, assistantwire.FeatureEdit{FeatureChannel: &stable,
		ExpectedFeatureChannel: &stable})
	if !errors.Is(err, ErrLabsConflict) || features.Channel() != "beta" {
		t.Fatalf("stale write: err %v, channel %q", err, features.Channel())
	}
}
