package hub

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/hub/push"
	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/webpush"
)

// Web Push (#7459, docs/web/web.md "Web Push"): a browser that turned it on in Settings › Notifications gets what a phone
// would be pushed (notifyWSFrom's events: cards, finished turns, reminders, decisions, notify API alerts) while no
// Persona page of it is open. Open, the page notifies by itself (web lib/attention-signals.ts), so nothing shows twice.
// The payload is encrypted to the browser (RFC 8291): its vendor's push service sees ciphertext only.
//
// The stateful delivery runtime (VAPID key cache/persistence, subscription table, delivery status, epoch fencing,
// deferred forgets, and per-subscription FIFO queues) lives in server/internal/hub/push/app.WebPusher. This file keeps
// the thin hub wiring shell and the gateway helpers that read live client sessions under h.mu.

const (
	webPushKeysSetting = pushapp.WebPushKeysSetting
	webPushSubsSetting = pushapp.WebPushSubsSetting
	webPushMax         = pushapp.WebPushMax
	// webPushTTL is how long a push service keeps a push for a browser that is away: what the notify ring keeps
	// (notifyring.go), after which the card is in the lists and the news is old.
	webPushTTL = notifyRingMaxAge
)

// webSub is one browser's subscription. Its wire shape lives in hub/push/app beside the Web Push runtime.
type webSub = push.Subscription

// webDelivery is how the last push to a browser went; in memory, as a phone's pushFailure is.
type webDelivery = push.Delivery

// webPusher is the hub root's thin wiring shell around pushapp.WebPusher so hub startup and
// tests can attach store, quiesce, revocation and DR-quarantine hooks without duplicating state.
type webPusher struct {
	*pushapp.WebPusher
	store         Store
	quiesce       *writeQuiescer
	revoked       func(credential string) bool
	drQuarantined func() bool
}

func newWebPusher(store Store, logf func(string, ...any)) *webPusher {
	w := &webPusher{store: store}
	w.WebPusher = pushapp.NewWebPusher(pushapp.WebPusherConfig{
		Store: func() pushapp.WebPushStore {
			if w.store == nil {
				return nil
			}
			return w.store
		},
		WriteGate: func() pushapp.WriteGate {
			return w.quiesce.writeGate()
		},
		Logf: logf,
		IsRevoked: func(credential string) bool {
			return w.revoked != nil && w.revoked(credential)
		},
		DRQuarantined: func() bool {
			return w.drQuarantined != nil && w.drQuarantined()
		},
		StoreTimeout: deviceStoreTimeout,
	})
	return w
}

func webSubHasFeatures(features, required []string) bool {
	return !slices.ContainsFunc(required, func(f string) bool {
		return f != "" && !slices.Contains(features, f)
	})
}

// webPushNotify sends a notify event (notifyWSFrom's msgIn) to every subscribed browser with no Persona page open
// now that has the capability it requires and whose settings take it (wantsOn, the decision a socket gets: manager
// mutes, the "Needs you" and "Done" choices, quiet hours, posted without a sound inside them). Called under h.mu by
// notifyWSFrom: what is sent goes in the background. It returns how many browsers it was handed to (sent) and how many
// could take this kind before their settings decided (capable).
func (h *Hub) webPushNotify(kind string, required []string, wantsOn func(device string) (ok, quiet bool), msgIn func(i18n.Lang) map[string]any) (sent, capable int) {
	if h.admin.dr.Quarantined() {
		return 0, 0
	}
	w := h.push.webPusher()
	subs := w.List()
	if len(subs) == 0 {
		return 0, 0
	}
	open := h.openWebDevicesLocked()
	for _, s := range subs {
		if open[s.Device] || s.Credential != "" && open[credentialKey(s.Credential)] {
			continue
		}
		if !webSubHasFeatures(s.Features, required) {
			continue
		}
		capable++
		ok, quiet := wantsOn(s.Device)
		if !ok {
			continue
		}
		msg := webPushMessage(kind, msgIn(webPushLang(s, h.userLang)), quiet)
		plain, err := fitWebPush(msg)
		if err != nil {
			h.logf("web push %s: %v", cmp.Or(s.Browser, s.Device), err)
			continue
		}
		w.Dispatch(s, plain, webpush.Message{TTL: webPushTTL, Urgency: webPushUrgency(kind), Topic: webpush.TopicFor(webPushTag(msg))})
		sent++
	}
	return sent, capable
}

// credentialKey keys a connection by its credential in openWebDevicesLocked, apart from device ids.
func credentialKey(credential string) string { return "credential\x00" + credential }

// openWebDevicesLocked is every device with a connection now: by the device id its client_hello named, else by its
// credential (a page from before it named one). h.mu is held.
func (h *Hub) openWebDevicesLocked() map[string]bool {
	open := map[string]bool{}
	for c := range h.clients {
		if id := c.helloDevice(); id != "" {
			open[id] = true
		} else if c.device != "" {
			open[credentialKey(c.device)] = true
		}
	}
	return open
}

// helloDevice is the device id c's client_hello named ("": none).
func (c *client) helloDevice() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.TrimSpace(c.meta.DeviceID)
}

// webPushLang is the language s's pushes are written in: the one it subscribed in, else the user's.
func webPushLang(s webSub, user func() i18n.Lang) i18n.Lang {
	if l := i18n.Lang(s.Locale); i18n.Valid(l) {
		return l
	}
	return user()
}

// webPushMessage is what the service worker is given for a notify event (web lib/sw-push.ts reads it).
func webPushMessage(kind string, notify map[string]any, quiet bool) map[string]any {
	return pushburst.WebMessage(kind, notify, quiet)
}

// todoID is the id of a decision's to-do as notifyMessage carries it ("" without one).
func todoID(v any) string { return pushburst.TodoID(v) }

// webPushTag is the tag the service worker shows msg under; pushburst.WebTag holds the rule.
func webPushTag(msg map[string]any) string { return pushburst.WebTag(msg) }

// webPushUrgency: something waiting on the user goes at once, even to a browser saving battery.
func webPushUrgency(kind string) string {
	switch kind {
	case "interaction", "reply", "assistant", "call":
		return webpush.UrgencyHigh
	}
	return webpush.UrgencyNormal
}

// fitWebPush is msg as JSON of at most webpush.MaxPlaintext bytes; pushburst.FitWebMessage holds the shortening rule.
func fitWebPush(msg map[string]any) ([]byte, error) { return pushburst.FitWebMessage(msg) }
