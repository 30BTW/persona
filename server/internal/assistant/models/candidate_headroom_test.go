package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestUsageWindowMinutes(t *testing.T) {
	for _, c := range []struct {
		w    proto.UsageWindow
		want int
	}{
		{proto.UsageWindow{Label: "5h"}, 300},
		{proto.UsageWindow{Label: "7d", WindowMinutes: 1}, 10080},
		{proto.UsageWindow{Label: "45m"}, 45},
		{proto.UsageWindow{Label: "weekly", WindowMinutes: 10080}, 10080},
		{proto.UsageWindow{}, 0},
	} {
		if got := usageWindowMinutes(c.w); got != c.want {
			t.Errorf("%+v: %d, want %d", c.w, got, c.want)
		}
	}
	if paceFor(300) != paceShort || paceFor(10080) != paceLong || paceFor(60) != paceShort {
		t.Fatal("pace parameters by window length")
	}
}
