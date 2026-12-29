//go:build !windows

package planstarttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// appAnswer is the hub's answer to an app that reads lang.
type appAnswer struct {
	*httptest.ResponseRecorder
	lang i18n.Lang
}

func (a appAnswer) Lang() i18n.Lang { return a.lang }

// keptModes is what the manager stored of a session's permission mode and model.
type keptModes struct {
	AppMode string `json:"app_mode"`
	Model   string `json:"model"`
}

// storedModesNode is a node whose manager already stores these sessions, and a look at what it stores of one now.
func storedModesNode(t *testing.T, stored map[string]json.RawMessage) (*planTestHarness, func(id string) keptModes) {
	t.Helper()
	var mu sync.Mutex
	manager := func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if method == "state.load" {
			return map[string]any{"sessions": maps.Clone(stored)}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	h := newPlanTestHarnessWithEvents(t, "2.1.332", "", manager, func(event string, raw json.RawMessage) {
		var put struct {
			ID    string          `json:"session_id"`
			State json.RawMessage `json:"state"`
		}
		if event == "state.put" && json.Unmarshal(raw, &put) == nil {
			mu.Lock()
			defer mu.Unlock()
			stored[put.ID] = put.State
		}
	})
	return h, func(id string) (now keptModes) {
		mu.Lock()
		defer mu.Unlock()
		_ = json.Unmarshal(stored[id], &now)
		return now
	}
}

// Picking Full access for a read-only dispatch is refused before anything restarts or a model picked with it is applied,
// also once the session stopped, when the pick would only be kept for its next start. The person reads why, and how the
// task gets write access, also in an app, where the hub words the refusal by its data (#46122).
func TestReadonlyModeSwitchNamesTheNextStep(t *testing.T) {
	const id = "14141414-1414-4141-8141-141414141414"
	h, keep := storedModesNode(t, map[string]json.RawMessage{})
	h.call(t, "session.start", map[string]any{"session_id": id, "cwd": h.herdr.cwd, "launcher": "claude",
		"permission_mode": proto.ModeBypass, "enforce_readonly": true})
	h.herdr.waitResumeArgv(t)
	started, was := h.herdr.lastTypedCommand(), keep(id)
	if was.AppMode != proto.ModePlan {
		t.Fatalf("stored mode = %q, want the plan value older nodes read", was.AppMode)
	}
	for _, state := range []string{"running", "stopped"} {
		if state == "stopped" {
			h.call(t, "session.close", map[string]any{"session_id": id})
		}
		for _, pick := range []map[string]any{
			{"session_id": id, "permission_mode": proto.ModeBypass},
			{"session_id": id, "permission_mode": proto.ModeBypass, "model": "opus"},
		} {
			err := h.callError(t, "session.modes", pick)
			refused, ok := errors.AsType[*rpc.Error](err)
			if !ok || refused.Code != proto.CodeModesUnsupported {
				t.Fatalf("%s, %v: %v, want %s", state, pick, err, proto.CodeModesUnsupported)
			}
			assertReadonlyRefusalTold(t, refused)
			if now := keep(id); now != was {
				t.Errorf("%s, %v: stored mode and model = %v, want %v as before", state, pick, now, was)
			}
		}
	}
	if now := h.herdr.lastTypedCommand(); now != started {
		t.Errorf("a refused pick typed %q", now)
	}
}

// A stopped session answers for its own dispatch when a model and a permission mode are picked together: one that may
// write keeps both picks although its parent was dispatched read-only.
func TestStoppedSessionOfAReadonlyParentKeepsItsPick(t *testing.T) {
	const parent, child = "15151515-1515-4151-8151-151515151515", "16161616-1616-4161-8161-161616161616"
	h, keep := storedModesNode(t, map[string]json.RawMessage{
		parent: json.RawMessage(`{"launcher":"claude","app_mode":"plan","dispatch_readonly":true}`),
		child:  json.RawMessage(`{"launcher":"claude","app_mode":"acceptEdits","parent_session_id":"` + parent + `"}`),
	})
	pick := func(id string) map[string]any {
		return map[string]any{"session_id": id, "permission_mode": proto.ModeBypass, "model": "opus"}
	}
	h.call(t, "session.modes", pick(child))
	if now := keep(child); now.AppMode != proto.ModeBypass || now.Model == "" {
		t.Errorf("child: stored mode and model = %v, want both picks", now)
	}
	refused, ok := errors.AsType[*rpc.Error](h.callError(t, "session.modes", pick(parent)))
	if !ok {
		t.Fatal("the read-only parent took the pick")
	}
	assertReadonlyRefusalTold(t, refused)
	if now := keep(parent); now != (keptModes{AppMode: proto.ModePlan}) {
		t.Errorf("parent: stored mode and model = %v, want them as before", now)
	}
}

// A runtime that holds a read-only session in plan may change its model or effort and answer with plan again (#49037).
// A request that names a permission mode is refused as a whole and never reaches the runtime, also when it names the mode
// the session has. So are a message with another mode and an answer in one. The person reads the same text each time.
func TestReadonlyRuntimeRefusalsReadTheSame(t *testing.T) {
	const id, launcher = "held-in-plan", "pi-review"
	for route, assistant := range map[string]bool{"direct": false, "assistant": true} {
		t.Run(route, func(t *testing.T) {
			state, _ := json.Marshal(map[string]any{"launcher": launcher, "runtime_assistant": assistant, "origin": "user", "origin_known": true,
				"dispatch_readonly": true, "enforce_readonly_runtime": "review-runtime", "app_mode": proto.ModePlan})
			h := newVisitorNodeHarness(t, "", map[string]json.RawMessage{id: state})
			caps := roCaps(true, true, true, true, true)
			caps["model"], caps["assistant"] = true, true
			rt := connectRORuntime(t, h, "review-runtime", "pi", "", caps, map[string]any{
				"name": launcher, "agent": "pi", "permission_modes": []string{proto.ModeDefault, proto.ModePlan, proto.ModeBypass}})
			rt.notifySession(id, proto.StatusIdle, map[string]any{"permission_mode": proto.ModePlan, "assistant": assistant, "launcher": launcher})
			waitROSessionOwnedBy(t, h, id, rt.id)
			refused := func(method string, params map[string]any, reached int) {
				t.Helper()
				params["session_id"] = id
				before := rt.callCount(method)
				_, err := h.call(method, params)
				why, ok := errors.AsType[*rpc.Error](err)
				if !ok || why.Code != proto.CodeModesUnsupported {
					t.Fatalf("%s %v: %v, want %s", method, params, err, proto.CodeModesUnsupported)
				}
				assertReadonlyRefusalTold(t, why)
				if got := rt.callCount(method) - before; got != reached {
					t.Errorf("%s %v reached the runtime %d times, want %d", method, params, got, reached)
				}
			}
			for _, mode := range []string{proto.ModePlan, proto.ModeBypass} {
				for _, with := range []map[string]any{{}, {"model": "example/alternate"}, {"effort": "high"}} {
					with["permission_mode"] = mode
					refused("session.modes", with, 0)
				}
			}
			refused("session.send", map[string]any{"text": "continue", "client_msg_id": "m1", "permission_mode": proto.ModeBypass}, 0)
			rt.setModesPermMode(proto.ModeBypass)
			refused("session.modes", map[string]any{"effort": "high"}, 1)
			rt.setModesPermMode(proto.ModePlan)
			if raw, err := h.call("session.modes", map[string]any{"session_id": id, "effort": "high"}); err != nil {
				t.Errorf("an effort alone: %v %s, want it taken", err, raw)
			}
		})
	}
}

// assertReadonlyRefusalTold checks the node's refusal and what the hub makes of it: the phone apps show user_message
// and drop the rest.
func assertReadonlyRefusalTold(t *testing.T, refused *rpc.Error) {
	t.Helper()
	if want := i18n.T(i18n.From(t.Context()), "rpc-errors.session_modes_readonly"); refused.Message != want {
		t.Errorf("message = %q, want %q", refused.Message, want)
	}
	for _, part := range []string{`"delivered":"none"`, `"reason":"session_modes_unavailable"`} {
		if !strings.Contains(string(refused.Data), part) {
			t.Errorf("data = %s, want it to keep %s", refused.Data, part)
		}
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		answer := appAnswer{httptest.NewRecorder(), lang}
		apierr.Call(answer, refused)
		var body struct {
			Error       string `json:"error"`
			UserMessage string `json:"user_message"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if want := i18n.T(lang, "rpc-errors.session_modes_readonly"); body.Error != want || body.UserMessage != want {
			t.Errorf("the hub answers %q and user_message %q in %s, want %q in both", body.Error, body.UserMessage, lang, want)
		}
	}
}
