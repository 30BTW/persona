package hub

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Clipboard tools (#4192) and Health permission requests need Persona on screen. When the phone is offline,
// the hub answers "open Persona" immediately and reserves silent pushes for background-capable tools.
func TestPhoneOnScreenToolsAnswerWithoutWaking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, pushes, _ := phoneWakeTestHub(t, true)
		setDefaultManagerFeatures(h, []string{"modules", "module.health"})
		h.setPhoneTools(db.PhoneToolRegistration{DeviceID: "phone", Platform: "ios", Tools: []proto.Tool{
			{Name: "phone_clipboard_get"}, {Name: "phone_clipboard_set"}, {Name: "phone_health_request_access"},
			{Name: "phone_device_info"},
		}})
		for _, call := range []struct{ name, args string }{
			{"phone_clipboard_get", `{}`},
			{"phone_clipboard_set", `{"text":"hello"}`},
			{"phone_health_request_access", `{"types":["heart_rate"]}`},
		} {
			start := time.Now()
			got := h.callPhone(context.Background(), call.name, json.RawMessage(call.args))
			if !got.IsError || !strings.Contains(textOf(got), "open Persona") {
				t.Fatalf("%s = %+v", call.name, got)
			}
			if waited := time.Since(start); waited != 0 {
				t.Fatalf("%s waited %v for the phone", call.name, waited)
			}
		}
		synctest.Wait()
		if got := pushes.count("phone", "background", ""); got != 0 || len(h.wokeAt) != 0 {
			t.Fatalf("an on-screen call woke the phone: pushes=%d, attempts=%v", got, h.wokeAt)
		}

		// The same setup does wake the phone for a tool that works in the background.
		if got := h.callPhone(context.Background(), "phone_device_info", json.RawMessage(`{}`)); !got.IsError ||
			!strings.Contains(textOf(got), "did not wake up") {
			t.Fatalf("phone_device_info = %+v", got)
		}
		synctest.Wait()
		if got := pushes.count("phone", "background", ""); got != 1 {
			t.Fatalf("phone_device_info sent %d wake pushes, want 1", got)
		}
	})
}

// A phone connected while Persona is in the background (left open by an earlier wake) still gets a clipboard call:
// it tells by itself whether Persona is on screen, and its refusal reaches the agent as it is.
func TestPhoneOnScreenToolsReachAConnectedPhone(t *testing.T) {
	h := newTestHub(t)
	phone := connectPhone(t, h, "ios", "", "ios", "phone_clipboard_set")
	done := callPhoneAsync(h, "phone_clipboard_set", `{"text":"hello"}`)
	call := nextQueuedPhoneCall(t, phone)
	if call.Name != "phone_clipboard_set" {
		t.Fatalf("sent %+v", call)
	}
	const refusal = "Persona is not open on the iPhone, so it cannot use the clipboard."
	answerQueuedPhoneCall(h, phone, call, refusal, true)
	if r := <-done; !r.IsError || textOf(r) != refusal {
		t.Fatalf("result = %+v", r)
	}
}
