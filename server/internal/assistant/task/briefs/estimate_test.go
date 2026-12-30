package briefs

import (
	"testing"
)

func TestAutomaticEstimateTracksPlanEdits(t *testing.T) {
	cases := []struct {
		name        string
		minutes     int
		source      string
		wantMinutes int
		wantSource  string
	}{
		{name: "default changed becomes override", minutes: 90, source: EstimateSystemDefault, wantMinutes: 90, wantSource: EstimateOverride},
		{name: "cleared override returns to default", minutes: 0, source: EstimateOverride, wantMinutes: DefaultEstimateMinutes, wantSource: EstimateSystemDefault},
		{name: "explicitly choosing default stays override", minutes: DefaultEstimateMinutes, source: EstimateOverride, wantMinutes: DefaultEstimateMinutes, wantSource: EstimateOverride},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			minutes, source := AutomaticEstimate(tc.minutes, tc.source)
			if minutes != tc.wantMinutes || source != tc.wantSource {
				t.Fatalf("AutomaticEstimate = %d/%q, want %d/%q", minutes, source, tc.wantMinutes, tc.wantSource)
			}
		})
	}
}
