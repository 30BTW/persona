package larkgate

import (
	"testing"
)

// A command the gate cannot follow that runs lark-cli is confirmed whole, unless every lark-cli call in it reads.
func TestLarkCLIInComplexCommands(t *testing.T) {
	for cmd, write := range map[string]bool{
		`for c in a b; do lark-cli im +messages-send --chat-id "$c" --text hi; done`:                                                                 true,
		`for c in a b; do lark-cli "$CMD" --chat-id "$c"; done`:                                                                                      true,
		`for c in a b; do lark-cli im +chat-list; done`:                                                                                              false,
		`for id in a b c; do lark-cli calendar events get --params "{\"calendar_id\":\"primary\",\"event_id\":\"$id\"}" | jq -r '.' | head -3; done`: false,
		`lark-cli im +messages-send --chat-id oc_x --text hi | python3 -c 'print(1)'`:                                                                true,
		`lark-cli im +chat-list | python3 -c 'print(1)'`:                                                                                             false,
		`for m in om_a om_b; do lark-cli im messages get --params "{\"message_id\":\"$m\"}"; done`:                                                   false,
		`lark-cli im messages get --params '{"message_id":"om_x"}' | python3 -c 'print(1)'`:                                                          false,
	} {
		v := classifyLark(cmd, nil, "", fakeRisk)
		if !v.Other {
			t.Fatalf("%s: the gate should not decide it alone: %+v", cmd, v)
		}
		got := v.CliWrite || v.Unparsed && larkCLIRe.MatchString(cmd)
		if got != write {
			t.Errorf("%s: confirm whole = %v, want %v", cmd, got, write)
		}
	}
}
