package claude

import "testing"

func TestHeldEpisodeFromProcStatus(t *testing.T) {
	for status, want := range map[string]HeldEpisode{
		"waiting": {waiting: true},
		"busy":    {terminal: true},
		"idle":    {terminal: true},
		"shell":   {terminal: true},
		"":        {},
		"spare":   {},
	} {
		if got := HeldEpisodeFromStatus(status); got != want {
			t.Errorf("status %q -> %+v, want %+v", status, got, want)
		}
	}
}
