//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// liveHub is the fake hub that keeps the live_calls messages it was handed.
type liveHub struct {
	*ringHub
	lmu  sync.Mutex
	msgs []assistantwire.LiveCallsChanged
}

func (h *liveHub) Broadcast(ctx context.Context, b Broadcast) {
	var m assistantwire.LiveCallsChanged
	if json.Unmarshal(b.Message, &m) == nil && m.Type == assistantwire.LiveCallsMessageTypeLiveCalls {
		h.lmu.Lock()
		h.msgs = append(h.msgs, m)
		h.lmu.Unlock()
	}
	h.ringHub.Broadcast(ctx, b)
}

func (h *liveHub) told() []assistantwire.LiveCallsChanged {
	h.lmu.Lock()
	defer h.lmu.Unlock()
	return slices.Clone(h.msgs)
}

// newLiveTest is a manager whose hub names device dev_phone "iPhone" (a phone) and knows no other.
func newLiveTest(t *testing.T) (*callTest, *liveHub) {
	t.Helper()
	ct := newCallTest(t, true, nil)
	h := &liveHub{ringHub: ct.hub}
	setHub(ct.s, h)
	ct.f.answerApp(assistantwire.AppDevices, assistantwire.DevicesDescribeMethod, func(params json.RawMessage) (any, error) {
		var req assistantwire.DevicesDescribe
		_ = json.Unmarshal(params, &req)
		out := assistantwire.DevicesDescribed{Devices: []assistantwire.OwnerDevice{}}
		if slices.Contains(req.Ids, "dev_phone") {
			out.Devices = append(out.Devices, assistantwire.OwnerDevice{ID: "dev_phone", Name: "iPhone", Kind: assistantwire.OwnerDeviceKindPhone})
		}
		return out, nil
	})
	t.Cleanup(func() {
		ct.s.calls.mu.Lock()
		if ct.s.calls.sweep != nil {
			ct.s.calls.sweep.Stop()
		}
		ct.s.calls.mu.Unlock()
	})
	return ct, h
}

// liveRequest is a request as the hub relays it: headers by name (X-Persona-*).
func liveRequest(s *Service, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

var (
	voiceExtension = map[string]string{RoleHeader: roleFull} // the hub's own token: the built-in voice extension
	phoneDevice    = map[string]string{RoleHeader: roleFull, extwire.HeaderDevice: "dev_phone"}
	webDevice      = map[string]string{RoleHeader: roleFull, extwire.HeaderDevice: "dev_web"}
)

func liveList(t *testing.T, s *Service) []assistantwire.LiveCall {
	t.Helper()
	w := liveRequest(s, "GET", "/api/v1/assistant/live-calls", "", webDevice)
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	var out assistantwire.LiveCalls
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Calls == nil {
		t.Fatalf("list: %v %s", err, w.Body)
	}
	return out.Calls
}

func reportVoice(t *testing.T, s *Service, id, device, session string, who map[string]string) assistantwire.LiveCallReported {
	t.Helper()
	body, _ := json.Marshal(assistantwire.LiveCallReport{DeviceID: wireids.DeviceID(device), MachineID: "mac", SessionID: wireids.SessionID(session),
		StartedAt: time.Now().Add(-time.Minute)})
	w := liveRequest(s, "PUT", "/api/v1/assistant/live-calls/"+id, string(body), who)
	if w.Code != http.StatusOK {
		t.Fatalf("report %s: %d %s", id, w.Code, w.Body)
	}
	var out assistantwire.LiveCallReported
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out
}

// TestLiveVoiceCall: the voice extension's first report puts the call, named as the hub names its device, and tells
// the apps once; its heartbeat tells nobody; another device ends it (the message names it, the next report says so);
// the extension's end takes it out.
func TestLiveVoiceCall(t *testing.T) {
	ct, h := newLiveTest(t)
	s := ct.s
	if got := liveList(t, s); len(got) != 0 {
		t.Fatalf("calls before any: %+v", got)
	}
	reportVoice(t, s, "voice-a1", "dev_phone", "conv", voiceExtension)
	calls := liveList(t, s)
	if len(calls) != 1 || calls[0].ID != "voice-a1" || calls[0].Kind != assistantwire.LiveCallKindVoice || calls[0].SessionID != "conv" ||
		calls[0].Device != (assistantwire.OwnerDevice{ID: "dev_phone", Name: "iPhone", Kind: assistantwire.OwnerDeviceKindPhone}) {
		t.Fatalf("calls = %+v", calls)
	}
	if n := len(h.told()); n != 1 {
		t.Fatalf("live_calls told %d times after the first report, want 1", n)
	}
	if out := reportVoice(t, s, "voice-a1", "dev_phone", "conv", voiceExtension); out.Ending {
		t.Fatal("a heartbeat says ending with nobody asking")
	}
	if n := len(h.told()); n != 1 {
		t.Fatalf("a heartbeat told the apps (%d messages)", n)
	}

	// A device the hub does not name goes by its id.
	reportVoice(t, s, "voice-b2", "dev_gone", "conv2", voiceExtension)
	if calls := liveList(t, s); len(calls) != 2 || calls[1].Device != (assistantwire.OwnerDevice{ID: "dev_gone"}) || calls[0].Here || calls[1].Here {
		t.Fatalf("calls = %+v", calls)
	}
	// The device a call is on reads it as here; another device does not (liveList asks as dev_web).
	w := liveRequest(s, "GET", "/api/v1/assistant/live-calls", "", phoneDevice)
	var mine assistantwire.LiveCalls
	if json.Unmarshal(w.Body.Bytes(), &mine) != nil || len(mine.Calls) != 2 || !mine.Calls[0].Here || mine.Calls[1].Here {
		t.Fatalf("the phone's list = %s", w.Body)
	}

	if w := liveRequest(s, "POST", "/api/v1/assistant/live-calls/voice-a1/end", "", webDevice); w.Code != http.StatusNoContent {
		t.Fatalf("end: %d %s", w.Code, w.Body)
	}
	told := h.told()
	if last := told[len(told)-1]; !slices.Equal(last.End, []assistantwire.LiveCallID{"voice-a1"}) {
		t.Fatalf("the end's message = %+v", last)
	}
	if calls := liveList(t, s); !calls[0].Ending || calls[1].Ending {
		t.Fatalf("calls after the end = %+v", calls)
	}
	if out := reportVoice(t, s, "voice-a1", "dev_phone", "conv", voiceExtension); !out.Ending {
		t.Fatal("the next report does not say ending")
	}

	if w := liveRequest(s, "DELETE", "/api/v1/assistant/live-calls/voice-a1", "", voiceExtension); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if calls := liveList(t, s); len(calls) != 1 || calls[0].ID != "voice-b2" {
		t.Fatalf("calls after the delete = %+v", calls)
	}
	if w := liveRequest(s, "POST", "/api/v1/assistant/live-calls/voice-a1/end", "", webDevice); w.Code != http.StatusNotFound {
		t.Fatalf("ending a call that ended: %d", w.Code)
	}
}

// TestLiveCallsCallers: only the hub's own token (the built-in voice extension) reports calls, not an extension token
// (even the voice extension's, on a relayed manager) or a device; and only one of the owner's own signed-in devices
// ends one: not a pairing token, an extension or the master token.
func TestLiveCallsCallers(t *testing.T) {
	ct, _ := newLiveTest(t)
	s := ct.s
	body := `{"device_id":"dev_phone","machine_id":"mac","session_id":"conv","started_at":"2026-12-03T09:00:00Z"}`
	for name, who := range map[string]map[string]string{
		"a device":                  phoneDevice,
		"another extension":         {RoleHeader: roleExtension, extwire.HeaderExtension: "notes"},
		"a relayed voice extension": {RoleHeader: roleExtension, extwire.HeaderExtension: "voice"},
		"a read-only one":           {RoleHeader: "answer"},
	} {
		if w := liveRequest(s, "PUT", "/api/v1/assistant/live-calls/voice-x", body, who); w.Code != http.StatusForbidden {
			t.Errorf("%s reported a call: %d", name, w.Code)
		}
		if w := liveRequest(s, "DELETE", "/api/v1/assistant/live-calls/voice-x", "", who); w.Code != http.StatusForbidden {
			t.Errorf("%s ended a report: %d", name, w.Code)
		}
	}
	for name, b := range map[string]string{
		"no device":  `{"machine_id":"mac","session_id":"conv","started_at":"2026-12-03T09:00:00Z"}`,
		"no session": `{"device_id":"dev_phone","machine_id":"mac","started_at":"2026-12-03T09:00:00Z"}`,
		"no start":   `{"device_id":"dev_phone","machine_id":"mac","session_id":"conv"}`,
	} {
		if w := liveRequest(s, "PUT", "/api/v1/assistant/live-calls/voice-x", b, voiceExtension); w.Code != http.StatusBadRequest {
			t.Errorf("a report with %s: %d", name, w.Code)
		}
	}
	if w := liveRequest(s, "PUT", "/api/v1/assistant/live-calls/"+strings.Repeat("x", 65), body, voiceExtension); w.Code != http.StatusBadRequest {
		t.Errorf("a long id: %d", w.Code)
	}
	reportVoice(t, s, "voice-x", "dev_phone", "conv", voiceExtension)
	for name, who := range map[string]map[string]string{
		"a pairing token":  {RoleHeader: roleFull, extwire.HeaderDevice: "pair_abc", extwire.HeaderPaired: "1"},
		"an extension":     {RoleHeader: roleExtension, extwire.HeaderExtension: "voice"},
		"the master token": voiceExtension,
		"a read-only one":  {RoleHeader: "answer", extwire.HeaderDevice: "dev_watch"},
	} {
		if w := liveRequest(s, "POST", "/api/v1/assistant/live-calls/voice-x/end", "", who); w.Code != http.StatusForbidden {
			t.Errorf("%s ended a call: %d", name, w.Code)
		}
	}
	if calls := liveList(t, s); len(calls) != 1 || calls[0].Ending {
		t.Fatalf("calls = %+v", calls)
	}
}

// TestLiveCallsOver: a voice call not reported for a minute is over, and the apps hear of it; a full registry takes no
// more.
func TestLiveCallsOver(t *testing.T) {
	var l liveCalls
	now := time.Now()
	call := func(id string) assistantwire.LiveCall {
		return assistantwire.LiveCall{ID: assistantwire.LiveCallID(id), Kind: assistantwire.LiveCallKindVoice, Device: assistantwire.OwnerDevice{ID: "dev_phone"},
			MachineID: "mac", SessionID: "conv", StartedAt: now}
	}
	if changed, _, _ := l.put(call("a"), now.Add(liveVoiceStale), now); !changed {
		t.Fatal("a new call is no change")
	}
	if changed, _, _ := l.put(call("a"), now.Add(20*time.Second+liveVoiceStale), now.Add(20*time.Second)); changed {
		t.Fatal("a heartbeat is a change")
	}
	moved := call("a")
	moved.SessionID = "conv2"
	if changed, _, _ := l.put(moved, now.Add(25*time.Second+liveVoiceStale), now.Add(25*time.Second)); !changed {
		t.Fatal("a call that moved to another conversation is no change")
	}
	if got := l.nextOver(); !got.Equal(now.Add(25*time.Second + liveVoiceStale)) {
		t.Fatalf("next over = %v", got)
	}
	if calls, dropped := l.list(now.Add(80 * time.Second)); dropped || len(calls) != 1 {
		t.Fatalf("at 80 s: %+v %v", calls, dropped)
	}
	if calls, dropped := l.list(now.Add(86 * time.Second)); !dropped || len(calls) != 0 {
		t.Fatalf("at 86 s: %+v %v", calls, dropped)
	}
	for i := range liveCallsMost {
		if _, _, full := l.put(call(strings.Repeat("c", i+1)), now.Add(time.Hour), now); full {
			t.Fatalf("full at %d", i)
		}
	}
	if _, _, full := l.put(call("one-more"), now.Add(time.Hour), now); !full {
		t.Fatal("a full registry took one more")
	}
}

// TestLiveReviewCall: a review meeting's call is on the device that answered it until it ends (or for the call's
// longest and a minute), and an urgent call answered is not registered this way (its voice call is).
func TestLiveReviewCall(t *testing.T) {
	ct, h := newLiveTest(t)
	s := ct.s
	now := time.Now()
	for _, c := range []db.UrgentCall{
		{ID: "call_review", MachineID: "mac", Conversation: "review-conv", Matter: urgentcall.ReviewMatterPrefix + "2026-W49", Why: urgentcall.WhyReview,
			State: urgentcall.CallRinging, Attempt: 1, CreatedAt: now, RangAt: &now},
		{ID: "call_urgent", MachineID: "mac", Conversation: "conv", Matter: "card:x", Why: "rule", State: urgentcall.CallRinging, Attempt: 1, CreatedAt: now, RangAt: &now},
	} {
		if err := ct.st.InsertUrgentCall(context.Background(), c); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"call_review", "call_urgent"} {
		if w := liveRequest(s, "POST", "/api/v1/assistant/calls/"+id+"/state", `{"state":"answered"}`, phoneDevice); w.Code != http.StatusOK {
			t.Fatalf("answered %s: %d %s", id, w.Code, w.Body)
		}
	}
	calls := liveList(t, s)
	if len(calls) != 1 || calls[0].ID != "call_review" || calls[0].Kind != assistantwire.LiveCallKindReview || calls[0].SessionID != "review-conv" ||
		calls[0].Device.Name != "iPhone" {
		t.Fatalf("calls = %+v", calls)
	}
	if over := s.calls.nextOver(); over.Sub(calls[0].StartedAt) != liveReviewMost {
		t.Fatalf("a review call is over %v after it was answered", over.Sub(calls[0].StartedAt))
	}
	if w := liveRequest(s, "POST", "/api/v1/assistant/calls/call_review/state", `{"state":"ended","seconds":120}`, phoneDevice); w.Code != http.StatusOK {
		t.Fatalf("ended: %d %s", w.Code, w.Body)
	}
	if calls := liveList(t, s); len(calls) != 0 {
		t.Fatalf("calls after the end = %+v", calls)
	}
	if n := len(h.told()); n != 2 {
		t.Fatalf("live_calls told %d times, want 2 (answered, ended)", n)
	}
}
