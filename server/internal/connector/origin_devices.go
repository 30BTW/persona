package connector

import (
	"strings"
	"sync"
)

// OriginDevices tracks the paired device for the current turn of each conversation.
type OriginDevices struct {
	mu   sync.RWMutex
	byID map[string]string
}

func (d *OriginDevices) Set(sid, deviceID string) {
	sid = strings.TrimSpace(sid)
	if sid == "" {
		return
	}
	clean := SanitizeOriginDeviceID(deviceID)
	d.mu.Lock()
	defer d.mu.Unlock()
	if clean == "" {
		delete(d.byID, sid)
		return
	}
	if d.byID == nil {
		d.byID = map[string]string{}
	}
	d.byID[sid] = clean
}

func (d *OriginDevices) Get(sid string) string {
	sid = strings.TrimSpace(sid)
	if sid == "" {
		return ""
	}
	d.mu.RLock()
	id := d.byID[sid]
	d.mu.RUnlock()
	return id
}
