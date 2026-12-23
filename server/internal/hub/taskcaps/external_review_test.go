package taskcaps

import "testing"

func TestExternalReviewModuleAllowedStrictOptIn(t *testing.T) {
	cases := []struct {
		name      string
		connected bool
		mgr       []string
		effective []string
		want      bool
	}{
		{"live both present", true, []string{"modules", "module.external-review"}, []string{"modules", "module.external-review"}, true},
		{"disconnected even with stale features", false, []string{"modules", "module.external-review"}, []string{"modules", "module.external-review"}, false},
		{"legacy manager without modules marker", true, []string{"module.external-review"}, []string{"module.external-review"}, false},
		{"legacy manager empty features", true, nil, nil, false},
		{"modules marker without external-review", true, []string{"modules", "module.mail"}, []string{"modules", "module.mail"}, false},
		{"manager has marker but effective lacks external-review", true, []string{"modules"}, []string{"modules", "module.mail"}, false},
		{"unrelated review modules do not unlock external-review", true, []string{"modules", "module.weekly-review", "module.second-opinion", "module.web-publishing"}, []string{"modules", "module.weekly-review", "module.second-opinion", "module.web-publishing"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExternalReviewModuleAllowed(tc.connected, tc.mgr, tc.effective); got != tc.want {
				t.Fatalf("ExternalReviewModuleAllowed(%v, %v, %v) = %v, want %v", tc.connected, tc.mgr, tc.effective, got, tc.want)
			}
		})
	}
}
