package agentwait

import "testing"

func TestReplyWakeSettingFallsBackToImmediate(t *testing.T) {
	for raw, want := range map[string]string{
		"": "immediate", "immediate": "immediate", "deferred": "deferred", "none": "none", "junk": "immediate",
	} {
		var s Settings
		s.SetMode(raw)
		if s.Mode() != want || (s.Check() == nil) != (raw != "junk") {
			t.Errorf("%q = %q, check %v; want %q", raw, s.Mode(), s.Check(), want)
		}
	}
}
