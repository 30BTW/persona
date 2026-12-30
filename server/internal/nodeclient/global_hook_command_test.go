package nodeclient

import "testing"

func TestIsGlobalHookCommand(t *testing.T) {
	for cmd, want := range map[string]bool{
		"/p/personad hook --persona-global":        true,
		"'/my dir/personad' hook --persona-global": true,
		"/p/personad hook":                         false, // Persona's own plugin hook, which may block
		"other-tool hook --global":                 false,
		"other-tool --persona-global":              false,
		"":                                         false,
	} {
		if got := IsGlobalHookCommand(cmd); got != want {
			t.Errorf("IsGlobalHookCommand(%q) = %v", cmd, got)
		}
	}
}
