package taskcaps

import (
	"strings"
	"time"
)

// PhoneReadiness tracks live tool providers by authenticated device credential.
// The zero value is empty. The hub serializes registrations, hellos and drops
// under its client lock. A socket keeps the same credential for its lifetime.
type PhoneReadiness[K comparable] struct {
	devices map[string]*phonePresence[K]
}

type phonePresence[K comparable] struct {
	sockets map[K]bool
	left    time.Time
}

const reconnectGrace = 10 * time.Second

// The Apple platform and push kind can be identical on a phone and a tablet.
// Prefer the OS reported by this socket. Never guess from a user-editable name.
func phoneType(os, platform string) string {
	switch {
	case IsIPadOSName(os):
		return "ipad"
	case IsIOSPhoneOSName(os):
		return "iphone"
	case IsAndroidOSName(os), os == "" && IsAndroidOSName(platform):
		return "android"
	default:
		return ""
	}
}

func offersPhoneTool(names map[string]bool, kind string) bool {
	for name, offered := range names {
		if offered && strings.HasPrefix(name, "phone_") && strings.TrimSpace(strings.TrimPrefix(name, "phone_")) != "" &&
			(kind != "ipad" || !PhoneToolSkipsIPad(name)) {
			return true
		}
	}
	return false
}

// Register sees the live names after the runtime CLI has been removed. A
// replacement can withdraw a socket, even while the socket itself stays open.
// Only the first eligible socket of an episode allocates an event ID.
func (r *PhoneReadiness[K]) Register(socket K, device, os, platform string, physical bool, names map[string]bool, now time.Time, newID func(int) string) map[string]string {
	kind := phoneType(os, platform)
	if !physical || device == "" || strings.HasPrefix(device, "pair_") || kind == "" || !offersPhoneTool(names, kind) {
		r.Drop(socket, device, now)
		return nil
	}
	if r.devices == nil {
		r.devices = make(map[string]*phonePresence[K])
	}
	p := r.devices[device]
	if p == nil {
		p = &phonePresence[K]{sockets: make(map[K]bool)}
		r.devices[device] = p
	}
	first := len(p.sockets) == 0
	p.sockets[socket] = true
	if !first || !p.left.IsZero() && now.Sub(p.left) < reconnectGrace {
		return nil
	}
	// Reap expired gaps on new episodes without a timer per device.
	for id, other := range r.devices {
		if len(other.sockets) == 0 && now.Sub(other.left) >= reconnectGrace {
			delete(r.devices, id)
		}
	}
	return map[string]string{
		"device_id": device, "device_type": kind,
		"ready_at": now.UTC().Format(time.RFC3339Nano), "event_id": newID(16),
	}
}

// Drop starts the grace period only when the last usable socket leaves.
func (r *PhoneReadiness[K]) Drop(socket K, device string, now time.Time) {
	p := r.devices[device]
	if p == nil || !p.sockets[socket] {
		return
	}
	delete(p.sockets, socket)
	if len(p.sockets) == 0 {
		p.left = now
	}
}
