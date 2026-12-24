package httpauth_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// agents.op_guard (#25340): get reads each machine's switch from its manager and says where the guard is missing or
// partial; set writes only when the change it returned is applied (after the phone card).
func TestOpGuardSetting(t *testing.T) {
	on := map[string]bool{"mac": true, "box": true}
	var puts []string
	call := func(_ context.Context, mid, method, path string, body, out any) error {
		if path != "/api/v1/machines/"+mid+"/op-guard" || mid == "away" {
			return errors.New("offline")
		}
		if method == "PUT" {
			b, _ := json.Marshal(body)
			puts = append(puts, mid+" "+string(b))
			on[mid] = body.(map[string]any)["on"].(bool)
			return nil
		}
		b, _ := json.Marshal(map[string]bool{"on": on[mid]})
		return json.Unmarshal(b, out)
	}
	machines := func() []proto.Machine {
		return []proto.Machine{{ID: "mac", Name: "Mac", OS: "darwin"}, {ID: "box", Name: "Box", OS: "linux"},
			{ID: "win", Name: "PC", OS: "windows"}, {ID: "away", Name: "Away", OS: "darwin"}}
	}
	canonical := func(id string) string {
		if id == "old-mac" { // absorbed by mac
			return "mac"
		}
		return id
	}
	var get func(context.Context) (string, error)
	var set func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error)
	httpauth.OpGuardSetting(func() i18n.Lang { return i18n.En }, machines, canonical, call, func(key, title, _, _ string,
		g func(context.Context) (string, error), s func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error)) {
		if key != "agents.op_guard" || title == "" {
			t.Fatalf("setting %q, title %q", key, title)
		}
		get, set = g, s
	})
	listed := func(want ...string) {
		t.Helper()
		out, err := get(t.Context())
		for _, w := range want {
			if err != nil || !strings.Contains(out, w) {
				t.Errorf("get misses %q: %q, %v", w, out, err)
			}
		}
	}
	listed("mac (Mac): on (op is refused", "box (Box): on (the environment and the op shim", "is only on macOS",
		"win (PC): not available on Windows", "away (Away): unknown")

	for _, bad := range []string{`{"machine":"mac"}`, `{"machine":"nope","on":false}`, `{"machine":"win","on":false}`, `{"machine":"away","on":false}`} {
		if _, apply, err := set(t.Context(), json.RawMessage(bad)); err == nil || apply != nil {
			t.Errorf("set %s was accepted", bad)
		}
	}
	if out, apply, err := set(t.Context(), json.RawMessage(`{"machine":"mac","on":true}`)); err != nil || apply != nil || !strings.Contains(out, "already on") {
		t.Fatalf("set to what it is: %q, %v", out, err)
	}
	summary, apply, err := set(t.Context(), json.RawMessage(`{"machine":"mac","on":false}`))
	if err != nil || apply == nil || !strings.Contains(summary, "Mac") || len(puts) != 0 {
		t.Fatalf("set: %q, %v, written before approval: %v", summary, err, puts)
	}
	if out, err := apply(t.Context()); err != nil || !strings.Contains(out, "off on mac") || len(puts) != 1 || puts[0] != `mac {"on":false}` {
		t.Fatalf("apply: %q, %v, %v", out, err, puts)
	}
	listed("mac (Mac): off", "box (Box): on")

	// An id mac absorbed: the read and the write both go to mac.
	summary, apply, err = set(t.Context(), json.RawMessage(`{"machine":" old-mac ","on":true}`))
	if err != nil || apply == nil || !strings.Contains(summary, "Mac") {
		t.Fatalf("set by an absorbed id: %q, %v", summary, err)
	}
	if out, err := apply(t.Context()); err != nil || !strings.Contains(out, "on on mac") || len(puts) != 2 || puts[1] != `mac {"on":true}` {
		t.Fatalf("apply by an absorbed id: %q, %v, %v", out, err, puts)
	}
}
