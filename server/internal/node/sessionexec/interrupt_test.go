package sessionexec

import (
	"encoding/json"
	"testing"
)

func TestInterruptReply(t *testing.T) {
	for _, c := range []struct {
		name                            string
		cancelling, settled, notRunning bool
		want                            string
	}{
		{"requested", false, false, false, `{"ok":true}`},
		{"cancelling", true, false, false, `{"ok":true,"state":"cancelling"}`},
		{"settled", false, true, false, `{"ok":true,"settled":true}`},
		{"not running", false, false, true, `{"not_running":true,"ok":true,"settled":true}`},
	} {
		if got, err := json.Marshal(InterruptReply(c.cancelling, c.settled, c.notRunning)); err != nil || string(got) != c.want {
			t.Errorf("%s: %s, %v; want %s", c.name, got, err, c.want)
		}
	}
}
