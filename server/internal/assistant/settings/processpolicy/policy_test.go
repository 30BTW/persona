package processpolicy

import "testing"

func with(interactive, confirm bool) (s Settings) {
	s.Turn(InteractiveKey, interactive)
	s.Turn(SubmitConfirmKey, confirm)
	return s
}

func TestUnsetSwitches(t *testing.T) {
	var s Settings
	if !s.On(SubmitConfirmKey) || s.On(InteractiveKey) || s.On(InterjectKey) {
		t.Fatal("unset must confirm submissions and leave the two opt-in switches off")
	}
	if with(true, false).On(SubmitConfirmKey) {
		t.Fatal("explicit false must turn the confirmation off")
	}
}

func TestPutInteractivePolicies(t *testing.T) {
	p := map[string]any{}
	with(true, true).putInteractive(p)
	if p["claude_interactive"] != true || p["tui_submit_confirm"] != true {
		t.Fatalf("on values not attached: %#v", p)
	}

	p = map[string]any{}
	with(false, false).putInteractive(p)
	if _, set := p["claude_interactive"]; set {
		t.Fatal("interactive off must not set claude_interactive")
	}
	if p["tui_submit_confirm"] != false {
		t.Fatalf("explicit false confirm must be attached: %#v", p)
	}

	// A caller-set claude_interactive wins.
	p = map[string]any{"claude_interactive": false}
	with(true, true).putInteractive(p)
	if p["claude_interactive"] != false {
		t.Fatal("caller value must not be overwritten")
	}
}

func TestPutSessionProcessPolicies(t *testing.T) {
	p := map[string]any{}
	with(true, true).PutSession(true, p)
	if p["follows_setting"] != true {
		t.Fatal("supervisor marker missing")
	}
	if p["tui_submit_confirm"] != true {
		t.Fatal("confirm policy missing")
	}
}

// follows_setting keys the node's process: every send into an existing conversation attests it, true or false, as does
// a supervisor's first start; any other start keeps what it put.
func TestPutSendProcessPolicies(t *testing.T) {
	for _, c := range []struct {
		name       string
		id         string
		supervisor bool
		given      map[string]any
		want       any // follows_setting; nil: not set
	}{
		{"lead relay", "lead", true, map[string]any{}, true},
		{"side relay overrides a caller", "side", false, map[string]any{"follows_setting": true}, false},
		{"lead start", "", true, map[string]any{}, true},
		{"ordinary start keeps its own", "", false, map[string]any{"follows_setting": true}, true},
		{"ordinary start", "", false, map[string]any{}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			with(true, false).PutSend(c.id, c.supervisor, c.given)
			if got := c.given["follows_setting"]; got != c.want {
				t.Fatalf("follows_setting = %v, want %v (%v)", got, c.want, c.given)
			}
			if c.given["claude_interactive"] != true || c.given["tui_submit_confirm"] != false {
				t.Fatalf("interactive policies not attached: %v", c.given)
			}
		})
	}
}
