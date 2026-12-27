package light

import "testing"

func TestValidPane(t *testing.T) {
	for _, p := range []string{"w4:p1", "@build:w4:p1"} {
		if !ValidPane(p) {
			t.Errorf("%q should be a valid pane", p)
		}
	}
	for _, p := range []string{"@build", "@a b:w4:p1", "@build:-x", "@:w4:p1"} {
		if ValidPane(p) {
			t.Errorf("%q should not be a valid pane", p)
		}
	}
}
