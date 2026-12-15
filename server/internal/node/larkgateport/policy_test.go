package larkgateport

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRouteDecisions(t *testing.T) {
	deny := proto.LarkRule{Method: "post", Path: "items/*", Body: map[string]any{"private": true}, Action: "deny"}
	confirm := proto.LarkRule{Method: "POST", Path: "/items/**", Body: deny.Body, Action: "confirm"}
	allow := proto.LarkRule{Method: "POST", Path: "/items/**", Action: "allow"}
	matches := func(body map[string]any) bool { return body["private"] == true }
	miss := func(map[string]any) bool { return false }
	for _, test := range []struct {
		rules                          []proto.LarkRule
		bound, other, opaque, snapshot string
		bypassOpaque                   bool
	}{
		{[]proto.LarkRule{deny, allow}, "deny", "allow", "deny", "confirm", false},
		{[]proto.LarkRule{confirm, allow}, "confirm", "allow", "confirm", "confirm", false},
		{[]proto.LarkRule{allow, deny}, "allow", "allow", "allow", "allow", true},
		{nil, "confirm", "confirm", "confirm", "confirm", true},
	} {
		route := ForRoute("POST", "/items/42/", test.rules)
		if route.Decide(false, false, matches) != test.bound || route.Decide(false, false, miss) != test.other ||
			route.Decide(false, false, nil) != test.opaque || route.DecideSnapshot(miss, miss) != test.snapshot ||
			route.CanBypass(nil) != test.bypassOpaque {
			t.Errorf("unexpected decisions for %v", test.rules)
		}
	}
	route := ForRoute("POST", "/items/42", []proto.LarkRule{deny, allow})
	if route.DecideSnapshot(miss, matches) != "deny" || route.CanBypass(matches) || !route.CanBypass(miss) {
		t.Fatal("a matching restriction was lost or applied to a different body")
	}
	if rule, found := route.First(nil); !found || rule.Action != "allow" {
		t.Fatal("opaque attribution must ignore body-scoped rules")
	}
	if rule, found := ForRoute("POST", "/items/42/sub", []proto.LarkRule{deny, allow}).First(matches); !found || rule.Action != "allow" {
		t.Fatal("a one-segment wildcard matched a nested path")
	}
}

func TestRouteReadDefaults(t *testing.T) {
	for _, pattern := range []string{"**", "/**", "**/", "/**/"} {
		for _, match := range []func(map[string]any) bool{nil, func(map[string]any) bool { return true }} {
			route := ForRoute("GET", "/items/42", []proto.LarkRule{{Method: "*", Path: pattern, Action: "confirm"}})
			if route.Decide(true, false, match) != "allow" || route.Decide(true, true, match) != "confirm" {
				t.Errorf("read or deletion default changed for %q", pattern)
			}
			write := ForRoute("GET", "/items/42", []proto.LarkRule{{Method: "GET", Path: pattern, Action: "allow"}})
			if write.Decide(false, false, match) != "confirm" {
				t.Errorf("blanket GET allowed a write for %q", pattern)
			}
		}
	}
}

func TestMixedAccess(t *testing.T) {
	for _, test := range []struct {
		access                  Access
		bypass, full, inboxRead bool
	}{
		{AccessFor(proto.ModeBypass, true, false, false), true, true, false},
		{AccessFor(proto.ModeBypass, true, false, true), true, false, false},
		{AccessFor(proto.ModeBypass, true, true, false), false, false, false},
		{AccessFor(proto.ModeBypass, false, false, false), false, false, false},
		{AccessFor(proto.ModeDefault, true, false, true), false, false, true},
		{AccessFor(proto.ModePlan, true, false, true), false, false, false},
	} {
		access := test.access
		if access.Bypass() != test.bypass || access.FullAccess() != test.full || access.InboxReadOnly() != test.inboxRead {
			t.Errorf("unexpected access for %+v", access)
		}
		want := proto.CommandGateActionConfirm
		if test.full {
			want = proto.CommandGateActionAllow
		}
		if action, grant := access.Mixed(false, true, false, false); action != want || grant != test.full {
			t.Errorf("opaque command: %q grant=%t for %+v", action, grant, access)
		}
		if action, grant := access.Mixed(false, false, false, true); action != proto.CommandGateActionConfirm || grant {
			t.Errorf("suspected outbound: %q grant=%t for %+v", action, grant, access)
		}
		if action, grant := access.Mixed(false, true, true, false); action != proto.CommandGateActionConfirm || grant || access.BypassConfirmation(true, true, true) {
			t.Errorf("owner send: %q grant=%t for %+v", action, grant, access)
		}
		if action, grant := access.Mixed(false, false, false, false); action != "" || grant {
			t.Errorf("unrelated command: %q grant=%t for %+v", action, grant, access)
		}
		if action, grant := access.Mixed(true, true, false, false); (action == proto.CommandGateActionAllow) != test.bypass || grant {
			t.Errorf("classified command: %q grant=%t for %+v", action, grant, access)
		}
		if access.BypassConfirmation(false, false, false) != test.full || access.BypassConfirmation(false, true, false) != test.bypass {
			t.Errorf("unexpected per-call bypass for %+v", access)
		}
	}
	shortcut := AccessFor(proto.ModeBypass, false, false, false)
	if !shortcut.BypassConfirmation(true, true, false) || shortcut.BypassConfirmation(true, false, false) {
		t.Fatal("only a classified safe shortcut can use the non-Assistant bypass")
	}
}

func TestLarkGateLiteralQuery(t *testing.T) {
	literal := func(i int) bool { return true }
	for _, args := range [][]string{{"status"}, {"events", "list"}, {"--version"}} {
		if !LocalQuery("ol", args, nil, literal) || LocalQuery("other", args, nil, literal) || LocalQuery("ol", args, []string{"A=B"}, literal) || LocalQuery("ol", args, nil, func(i int) bool { return i < len(args)-1 }) {
			t.Error(args)
		}
	}
	for _, args := range [][]string{nil, {"events", "delete"}, {"events", "list", "--exec"}, {"POST", "/messages"}} {
		if LocalQuery("ol", args, nil, literal) {
			t.Error(args)
		}
	}
}
