package headsetalert

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/archguard/domainrules"
)

func TestDomainRules(t *testing.T) { domainrules.Check(t) }

// home is an owner's devices as the arbiter sees them. log says what happened, in order.
type home struct {
	a   Arbiter[string]
	t   *testing.T
	mu  sync.Mutex
	log []string
}

func (h *home) note(what string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log = append(h.log, what)
}

func (h *home) offer(id string, left time.Duration) bool {
	var expires time.Time
	if left > 0 {
		expires = time.Now().Add(left)
	}
	return h.a.Offer(id, time.Unix(1, 0), expires,
		func(conn string) bool { h.note("show " + id + " on " + conn); return true },
		func(frame []byte) {
			var m struct {
				Type, Phase string
				ID          string `json:"interaction_id"`
				Mute        bool   `json:"mute_mac_banner"`
			}
			if json.Unmarshal(frame, &m) != nil || m.Type != "alert_lease" || m.ID != id || m.Mute != (m.Phase == phaseHeld) {
				h.t.Errorf("alert_lease for %s: %s", id, frame)
			}
			h.note(m.Phase + " " + id)
		},
		func(string) { h.note("ring " + id) })
}

func (h *home) wearing(conn, state string, seq int) {
	h.a.Wearing(conn, "headset", fmt.Appendf(nil, `{"state":%q,"can_present":true,"seq":%d}`, state, seq))
}

func (h *home) seen(id, engagement string) {
	h.a.Seen("ws1", "headset", fmt.Appendf(nil, `{"interaction_id":%q,"engagement":%q}`, id, engagement))
}

// after lets d pass and checks what happened since the last look.
func (h *home) after(d time.Duration, want ...string) {
	h.t.Helper()
	<-time.After(d)
	synctest.Wait()
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Equal(h.log, want) {
		h.t.Errorf("after %v: %q, want %q", d, h.log, want)
	}
	h.log = nil
}

func bubble(t *testing.T, name string, f func(h *home)) {
	t.Run(name, func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := &home{t: t}
			h.wearing("ws1", "on_head", 1)
			f(h)
			h.a.Gone("ws1") // no timer outlives the bubble
			h.a.Gone("ws2")
		})
	})
}

const tick = time.Millisecond

func TestLeaseTiming(t *testing.T) {
	bubble(t, "no receipt rings after 2s", func(h *home) {
		if !h.offer("c", 5*time.Minute) {
			t.Error("a worn headset did not take the card")
		}
		h.after(shownWait-tick, "show c on ws1")
		h.after(tick, "released c", "ring c")
		h.seen("c", "shown") // too late
		h.after(time.Minute)
	})
	bubble(t, "a shown card holds 15s", func(h *home) {
		h.offer("c", 5*time.Minute)
		h.after(time.Second, "show c on ws1")
		h.seen("c", "shown")
		h.after(holdFor-tick, "held c")
		h.after(tick, "released c", "ring c")
	})
	bubble(t, "an opened card holds 60s from the start", func(h *home) {
		h.wearing("ws1", "on_head", 2)
		h.offer("c", 5*time.Minute)
		h.after(time.Second, "show c on ws1")
		h.seen("c", "engaged")
		h.after(29*time.Second, "held c")
		h.wearing("ws1", "on_head", 3) // the 15s heartbeat goes on
		h.after(30*time.Second - tick)
		h.after(tick, "released c", "ring c")
	})
	bubble(t, "receipts never add up to more than 60s", func(h *home) {
		h.offer("c", time.Minute)
		h.after(time.Second, "show c on ws1")
		for i := range 4 { // each one starts the 15s again
			h.wearing("ws1", "on_head", 2+i)
			h.seen("c", "shown")
			h.after(14*time.Second, "held c")
		}
		h.seen("c", "shown")
		h.after(3*time.Second-tick, "held c")
		h.after(tick, "released c", "ring c")
	})
	bubble(t, "another card's receipt does not count", func(h *home) {
		h.offer("c", 0)
		h.seen("d", "shown")
		h.a.Seen("ws1", "headset", []byte(`{"interaction_id":"c","engagement":"shown","created_at":"1999-01-01T00:00:00Z"}`))
		h.seen("c", "glanced")
		h.a.Seen("ws9", "phone", []byte(`{"interaction_id":"c","engagement":"shown"}`))
		h.after(shownWait, "show c on ws1", "released c", "ring c")
	})
}

func TestLeaseEndsWithoutRinging(t *testing.T) {
	bubble(t, "resolved", func(h *home) {
		h.offer("c", 0)
		h.seen("c", "shown")
		h.a.End("c", time.Unix(2, 0)) // another occurrence of the card
		h.a.End("c", time.Unix(1, 0))
		h.after(40*time.Second, "show c on ws1", "held c", "ended c")
	})
	bubble(t, "put off", func(h *home) {
		h.offer("c", 0)
		h.seen("c", "deferred")
		h.after(40*time.Second, "show c on ws1", "ended c")
	})
}

func TestHeadsetLeavesReleasesAtOnce(t *testing.T) {
	for name, leave := range map[string]func(h *home){
		"taken off": func(h *home) { h.wearing("ws1", "off_head", 2) },
		"unknown":   func(h *home) { h.wearing("ws1", "unknown", 2) },
		"cannot draw": func(h *home) {
			h.a.Wearing("ws1", "headset", []byte(`{"state":"on_head","can_present":false,"seq":2}`))
		},
		"disconnected": func(h *home) { h.a.Gone("ws1") },
	} {
		bubble(t, name, func(h *home) {
			h.offer("c", 0)
			h.seen("c", "shown")
			leave(h)
			h.after(0, "show c on ws1", "held c", "released c", "ring c")
			if h.offer("d", 0) || h.a.Worn() != "" {
				t.Error("the headset is still worn")
			}
			h.after(time.Minute)
		})
	}
}

func TestWearingReports(t *testing.T) {
	bubble(t, "good for 45s", func(h *home) {
		h.after(40 * time.Second)
		h.offer("c", 0)
		h.seen("c", "shown")
		h.after(5*time.Second-tick, "show c on ws1", "held c")
		h.after(tick, "released c", "ring c")
		if h.a.Worn() != "" {
			t.Error("worn after its report ran out")
		}
	})
	bubble(t, "a shorter ttl counts, a longer one does not", func(h *home) {
		for ttl, want := range map[int]time.Duration{1000: time.Second, 600000: reportTTL} {
			h.a.Gone("ws1")
			h.a.Wearing("ws1", "headset", fmt.Appendf(nil, `{"state":"on_head","can_present":true,"ttl_ms":%d}`, ttl))
			h.after(want - tick)
			if h.a.Worn() != "ws1" {
				t.Errorf("ttl %d ran out early", ttl)
			}
			h.after(tick)
			if h.a.Worn() != "" {
				t.Errorf("ttl %d did not run out", ttl)
			}
		}
	})
	bubble(t, "an old report is ignored, unless on a new connection", func(h *home) {
		h.wearing("ws1", "on_head", 5)
		h.wearing("ws1", "off_head", 4)
		h.a.Wearing("ws1", "headset", []byte(`{`))
		if h.a.Worn() != "ws1" {
			t.Error("an old off_head took the headset off")
		}
		h.wearing("ws2", "on_head", 1)
		h.a.Gone("ws1") // the old socket closes after the new one reported
		if h.a.Worn() != "ws2" {
			t.Errorf("worn on %q, want the new connection", h.a.Worn())
		}
	})
	bubble(t, "the last to report wins", func(h *home) {
		h.after(time.Second)
		h.a.Wearing("ws2", "other", []byte(`{"state":"on_head","can_present":true}`))
		if h.a.Worn() != "ws2" {
			t.Errorf("worn: %q", h.a.Worn())
		}
	})
}

func TestOfferRefused(t *testing.T) {
	bubble(t, "less than a minute left", func(h *home) {
		if h.offer("c", 59*time.Second) {
			t.Error("leased a card about to expire")
		}
		h.after(time.Minute)
	})
	bubble(t, "leased already", func(h *home) {
		if !h.offer("c", 0) || h.offer("c", 0) {
			t.Error("the same occurrence was leased twice")
		}
		h.after(shownWait, "show c on ws1", "released c", "ring c")
	})
	bubble(t, "the socket did not take it", func(h *home) {
		if h.a.Offer("c", time.Time{}, time.Time{}, func(string) bool { return false }, func([]byte) { t.Error("told of a lease") }, func(string) { t.Error("rang") }) {
			t.Error("leased a card the headset never got")
		}
		h.after(time.Minute)
	})
	bubble(t, "taken off while it was sent", func(h *home) {
		rang := 0
		if !h.a.Offer("c", time.Time{}, time.Time{}, func(string) bool { h.a.Gone("ws1"); return false }, func([]byte) {}, func(string) { rang++ }) || rang != 1 {
			t.Errorf("rang %d times, want once by the release alone", rang)
		}
	})
}

func TestIsHeadset(t *testing.T) {
	for form, want := range map[string]bool{"xr": true, " XR ": true, "phone": false, "": false} {
		if IsHeadset(form) != want {
			t.Errorf("%q: %v", form, !want)
		}
	}
}
