package models

import (
	"strings"
	"testing"
)

// A tier's model goes to the agent as --model and its description is in every snapshot: both are checked on save.
func TestCheckModelTiers(t *testing.T) {
	if CheckTierModel("review", ModelTier{Launcher: "claude", Model: "x;rm"}, nil) == nil || CheckTierModel("review", ModelTier{Launcher: "claude", Model: "gw/model-x[1m]"}, nil) != nil {
		t.Error("checkTierModel")
	}
	for name, tier := range map[string]ModelTier{
		"long description":     {Launcher: "claude", Description: strings.Repeat("长", ModelTierAbout+1)},
		"two-line description": {Launcher: "claude", Description: "one\ntwo"},
	} {
		if err := CheckModelTiers(map[string]ModelTier{"review": tier}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	tiers := map[string]ModelTier{"review": {Launcher: "claude", Model: "gw/model-x[1m]", Description: "  Code review  "}}
	if err := CheckModelTiers(tiers); err != nil || tiers["review"].Description != "Code review" {
		t.Fatalf("a good tier: %v %+v", err, tiers)
	}
}
