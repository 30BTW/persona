package sessionexec

import (
	"encoding/json"
	"testing"
)

func TestInterruptReply(t *testing.T) {
	for _, c := range []struct {
		name                string
		cancelling, settled bool
		want                string
	}{
		{"requested", false, false, `{"ok":true}`},
		{"cancelling", true, false, `{"ok":true,"state":"cancelling"}`},
		{"settled", false, true, `{"ok":true,"settled":true}`},
	} {
		if got, err := json.Marshal(InterruptReply(c.cancelling, c.settled)); err != nil || string(got) != c.want {
			t.Errorf("%s: %s, %v; want %s", c.name, got, err, c.want)
		}
	}
}
