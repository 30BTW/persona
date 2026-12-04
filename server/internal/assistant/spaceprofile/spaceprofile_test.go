package spaceprofile

import "testing"

func TestSupervisorReadsTheTrackOverride(t *testing.T) {
	for _, c := range []struct {
		name, supervision, override, want string
	}{
		{"named", "leaders", `{"supervisor":"conv-lead","tag_focus":[]}`, "conv-lead"},
		{"routine names one too", "routine", `{"supervisor":"conv-lead"}`, "conv-lead"},
		{"none switches it off", "none", `{"supervisor":"conv-lead"}`, ""},
		{"no override", "leaders", ``, ""},
		{"none named", "leaders", `{"tag_focus":[]}`, ""},
		{"not a string", "leaders", `{"supervisor":3}`, ""},
		{"spaces", "leaders", `{"supervisor":"a b"}`, ""},
		{"broken", "leaders", `{`, ""},
	} {
		if got := Supervisor(c.supervision, []byte(c.override)); got != c.want {
			t.Errorf("%s: Supervisor = %q, want %q", c.name, got, c.want)
		}
	}
	if CheckSupervisor([]byte(`""`)) != nil || CheckSupervisor([]byte(`"x"`)) != nil || CheckSupervisor([]byte(`["x"]`)) == nil {
		t.Fatal("CheckSupervisor: an id or \"\" is fine, anything else is not")
	}
}
