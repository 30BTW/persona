package memoryapp

import "testing"

func TestDecisionListWordBoundaries(t *testing.T) {
	if !DecisionRelevant("Atlas supports Export、Import、Validate", "Atlas Import") {
		t.Fatal("joined separate command names")
	} // i18n-ignore
}
