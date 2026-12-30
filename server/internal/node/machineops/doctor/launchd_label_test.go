package doctor

import "testing"

func TestIsNodeLaunchdLabel(t *testing.T) {
	for name, want := range map[string]bool{
		SMAppServiceNodeLaunchdLabel:         true,
		SMAppServiceConnectorLaunchdLabel:    false,
		NodeLaunchdLabel:                     true,
		LegacyNodeLaunchdLabel:               true,
		"":                                   false,
		"0":                                  false,
		"application.com.apple.Terminal.123": false,
		"com.persona.hub":                    false,
	} {
		if IsNodeLaunchdLabel(name) != want {
			t.Errorf("%q: %v", name, !want)
		}
	}
	for name, want := range map[string]bool{
		SMAppServiceNodeLaunchdLabel:      true,
		SMAppServiceConnectorLaunchdLabel: true,
		NodeLaunchdLabel:                  false,
		LegacyNodeLaunchdLabel:            false,
	} {
		if IsSMAppServiceLaunchdLabel(name) != want {
			t.Errorf("IsSMAppServiceLaunchdLabel(%q) = %v, want %v", name, !want, want)
		}
	}
}
