package assistant

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The calls going on now on the owner's devices (#21320, docs/assistant/voice.md "Calls going on now"): which device
// a call is on, the conversation it talks in and since when, so another device shows it ("On a call on iPhone") and
// asks before calling too, and can end it. Kept in memory: a restarted manager starts empty, and the voice
// extension's next report (at most 20 s later) brings each voice call back.
//
//   - A voice call is the voice extension's to report with the hub's own token (PUT …/live-calls/{id} when it starts
//     and every 20 s, DELETE when it ends); one not reported for liveVoiceStale is over. An urgent call answered on a phone is a voice call.
//   - A review meeting's call (#19127) is spoken on the device, with no voice socket: its answered report registers
//     it and its end removes it, or liveReviewMost after it was answered at the latest.
//   - The apps are told the list changed (live_calls) only when it does, never on a heartbeat: the hub's event log
//     keeps a bounded number of messages. Ending a call from another device marks it ending and names it in the
//     message, so the voice extension or the device on it hangs up.

const (
	liveVoiceStale   = 60 * time.Second // a voice call not reported for this long is over (it reports every 20 s)
	liveReviewMost   = (urgentcall.ReviewCallMaxSeconds + 60) * time.Second
	liveCallsMost    = 32 // calls kept at once
	liveDescribeWait = 3 * time.Second
)

// liveCallIDPattern is a call id as a reporter may name one.
var liveCallIDPattern = lazyre.New(`^[A-Za-z0-9_-]{1,64}$`)

type liveCall struct {
	call  assistantwire.LiveCall
	until time.Time // over then, unless reported again (a voice call)
}

// liveCalls is the registry; its zero value is empty.
type liveCalls struct {
	mu    sync.Mutex
	calls map[assistantwire.LiveCallID]*liveCall
	sweep *time.Timer // fires at the earliest until
}

// list is the calls going on at now, the oldest first, and whether any was over (taken out).
func (l *liveCalls) list(now time.Time) ([]assistantwire.LiveCall, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	dropped := l.dropOverLocked(now)
	out := make([]assistantwire.LiveCall, 0, len(l.calls))
	for _, c := range l.calls {
		out = append(out, c.call)
	}
	slices.SortFunc(out, func(a, b assistantwire.LiveCall) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
	return out, dropped
}

func (l *liveCalls) dropOverLocked(now time.Time) bool {
	dropped := false
	for id, c := range l.calls {
		if !now.Before(c.until) {
			delete(l.calls, id)
			dropped = true
		}
	}
	return dropped
}

// known says whether id is going on at now, and whether it is being ended.
func (l *liveCalls) known(id assistantwire.LiveCallID, now time.Time) (known, ending bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, ok := l.calls[id]
	if !ok || !now.Before(c.until) {
		return false, false
	}
	return true, c.call.Ending
}

// put registers c, or refreshes it: until is when it is over unless put again. changed: the apps' list changed (a
// new call, or the conversation it talks in); ending: another device asked to end it; full: there was no room.
func (l *liveCalls) put(c assistantwire.LiveCall, until, now time.Time) (changed, ending, full bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	changed = l.dropOverLocked(now)
	if l.calls == nil {
		l.calls = map[assistantwire.LiveCallID]*liveCall{}
	}
	if was, ok := l.calls[c.ID]; ok {
		if was.call.MachineID != c.MachineID || was.call.SessionID != c.SessionID {
			was.call.MachineID, was.call.SessionID, changed = c.MachineID, c.SessionID, true
		}
		was.until = until
		return changed, was.call.Ending, false
	}
	if len(l.calls) >= liveCallsMost {
		return changed, false, true
	}
	c.Ending = false
	l.calls[c.ID] = &liveCall{call: c, until: until}
	return true, false, false
}

// remove takes id out; false when it was not there.
func (l *liveCalls) remove(id assistantwire.LiveCallID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.calls[id]
	delete(l.calls, id)
	return ok
}

// end marks id as being ended; false when it is not going on at now.
func (l *liveCalls) end(id assistantwire.LiveCallID, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, ok := l.calls[id]
	if !ok || !now.Before(c.until) {
		return false
	}
	c.call.Ending = true
	return true
}

// nextOver is the earliest until; zero with no call.
func (l *liveCalls) nextOver() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	var at time.Time
	for _, c := range l.calls {
		if at.IsZero() || c.until.Before(at) {
			at = c.until
		}
	}
	return at
}

// liveCallsChanged tells the apps the list changed; end names the calls another device asked to end.
func (s *Service) liveCallsChanged(ctx context.Context, end ...assistantwire.LiveCallID) {
	s.broadcastEvent(ctx, assistantwire.LiveCallsChanged{Type: assistantwire.LiveCallsMessageTypeLiveCalls, End: end})
	s.armLiveSweep()
}

// armLiveSweep has the registry looked at when its earliest call is over, so the apps hear of a call that stopped
// being reported without anyone reading the list.
func (s *Service) armLiveSweep() {
	at := s.calls.nextOver()
	s.calls.mu.Lock()
	defer s.calls.mu.Unlock()
	if s.calls.sweep != nil {
		s.calls.sweep.Stop()
		s.calls.sweep = nil
	}
	if at.IsZero() {
		return
	}
	s.calls.sweep = time.AfterFunc(time.Until(at)+time.Second, func() {
		if _, dropped := s.calls.list(time.Now()); dropped {
			s.liveCallsChanged(context.Background())
			return
		}
		s.armLiveSweep()
	})
}

// describeDevice is the owner's device by credential id, as the hub names it; its id alone when the hub cannot say
// (an older hub, a credential that is gone).
func (s *Service) describeDevice(ctx context.Context, id wireids.DeviceID) assistantwire.OwnerDevice {
	ctx, cancel := context.WithTimeout(ctx, liveDescribeWait)
	defer cancel()
	var out assistantwire.DevicesDescribed
	if err := s.appCall(ctx, assistantwire.AppDevices, assistantwire.DevicesDescribeMethod, assistantwire.DevicesDescribe{Ids: []wireids.DeviceID{id}}, &out); err == nil {
		for _, d := range out.Devices {
			if d.ID == id {
				return d
			}
		}
	}
	return assistantwire.OwnerDevice{ID: id}
}

// reviewCallLive registers or removes review meeting call c after the device it is on (that credential) reported
// state (#19127): answered puts it, an end takes it out.
func (s *Service) reviewCallLive(ctx context.Context, c db.UrgentCall, state string, device wireids.DeviceID, now time.Time) {
	id := assistantwire.LiveCallID(c.ID)
	switch state {
	case urgentcall.CallAnswered:
		if device == "" {
			return // the hub's own token: no device to show it on
		}
		if known, _ := s.calls.known(id, now); known {
			return
		}
		call := assistantwire.LiveCall{ID: id, Kind: assistantwire.LiveCallKindReview, Device: s.describeDevice(ctx, device),
			MachineID: wireids.MachineID(c.MachineID), SessionID: wireids.SessionID(c.Conversation), StartedAt: now}
		if c.AnsweredAt != nil {
			call.StartedAt = *c.AnsweredAt
		}
		if changed, _, _ := s.calls.put(call, call.StartedAt.Add(liveReviewMost), now); changed {
			s.liveCallsChanged(ctx)
		}
	case urgentcall.CallEnded, urgentcall.CallDeclined, urgentcall.CallMissed:
		if s.calls.remove(id) {
			s.liveCallsChanged(ctx)
		}
	}
}

// ---- the routes ----

func (s *Service) liveCallRoutes() {
	s.handle("GET /api/v1/assistant/live-calls", s.getLiveCalls)
	s.handle("PUT /api/v1/assistant/live-calls/{id}", s.putLiveCall)
	s.handle("DELETE /api/v1/assistant/live-calls/{id}", s.deleteLiveCall)
	s.handle("POST /api/v1/assistant/live-calls/{id}/end", s.postLiveCallEnd)
}

func liveErr(w http.ResponseWriter, status int, code string) {
	apierr.WriteCode(w, status, "live_call_"+code, i18n.Err("assistant-live_calls."+code))
}

// callReporter: r comes with the hub's own token, as the built-in voice extension on the hub's manager calls. No
// extension token reaches these routes (none opens them: extwire.RouteScopes), so a relayed manager's voice extension,
// whose token is its own, reports nothing and its calls are not listed; no device reports a call either.
func callReporter(r *http.Request) bool {
	return fullRole(r) && r.Header.Get(extwire.HeaderDevice) == ""
}

// ownSignedInDevice: r came from one of the owner's own signed-in apps (a full device credential, not a pairing one,
// the master token or an extension).
func ownSignedInDevice(r *http.Request) bool {
	role := r.Header.Get(RoleHeader)
	return role == roleFull && r.Header.Get(extwire.HeaderDevice) != "" && r.Header.Get(extwire.HeaderPaired) != "1"
}

// getLiveCalls lists the calls; here marks those on the device asking (its credential), so it shows the others.
func (s *Service) getLiveCalls(w http.ResponseWriter, r *http.Request) {
	calls, dropped := s.calls.list(time.Now())
	if dropped {
		s.liveCallsChanged(r.Context())
	}
	if asker := wireids.DeviceID(r.Header.Get(extwire.HeaderDevice)); asker != "" {
		for i := range calls {
			calls[i].Here = calls[i].Device.ID == asker
		}
	}
	apierr.WriteJSON(w, assistantwire.LiveCalls{Calls: calls})
}

func (s *Service) putLiveCall(w http.ResponseWriter, r *http.Request) {
	if !callReporter(r) {
		liveErr(w, http.StatusForbidden, "reporter")
		return
	}
	id := r.PathValue("id")
	var body assistantwire.LiveCallReport
	if err := decodeBody(w, r, &body, 4<<10); err != nil {
		writeBodyErr(w, err, err)
		return
	}
	now := time.Now()
	if !liveCallIDPattern.MatchString(id) || body.DeviceID == "" || body.MachineID == "" || body.SessionID == "" || body.StartedAt.IsZero() {
		liveErr(w, http.StatusBadRequest, "invalid")
		return
	}
	call := assistantwire.LiveCall{ID: assistantwire.LiveCallID(id), Kind: assistantwire.LiveCallKindVoice, Device: assistantwire.OwnerDevice{ID: body.DeviceID},
		MachineID: body.MachineID, SessionID: body.SessionID, StartedAt: body.StartedAt}
	if body.StartedAt.After(now) {
		call.StartedAt = now
	}
	if known, _ := s.calls.known(call.ID, now); !known {
		call.Device = s.describeDevice(r.Context(), body.DeviceID) // once, when it starts: the heartbeat asks nothing
	}
	changed, ending, full := s.calls.put(call, now.Add(liveVoiceStale), now)
	if full {
		liveErr(w, http.StatusServiceUnavailable, "full")
		return
	}
	if changed {
		s.liveCallsChanged(r.Context())
	}
	apierr.WriteJSON(w, assistantwire.LiveCallReported{Ending: ending})
}

func (s *Service) deleteLiveCall(w http.ResponseWriter, r *http.Request) {
	if !callReporter(r) {
		liveErr(w, http.StatusForbidden, "reporter")
		return
	}
	if s.calls.remove(assistantwire.LiveCallID(r.PathValue("id"))) {
		s.liveCallsChanged(r.Context())
	}
	w.WriteHeader(http.StatusNoContent)
}

// postLiveCallEnd asks the device a call is on to hang up: from one of the owner's own signed-in devices only.
func (s *Service) postLiveCallEnd(w http.ResponseWriter, r *http.Request) {
	if !ownSignedInDevice(r) {
		liveErr(w, http.StatusForbidden, "not_yours")
		return
	}
	id := assistantwire.LiveCallID(r.PathValue("id"))
	if !s.calls.end(id, time.Now()) {
		liveErr(w, http.StatusNotFound, "not_found")
		return
	}
	s.liveCallsChanged(r.Context(), id)
	w.WriteHeader(http.StatusNoContent)
}
