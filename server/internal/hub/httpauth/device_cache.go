package httpauth

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// ViewLinkKind is the persisted kind of a short-lived read-only view link.
const ViewLinkKind = "view_link"

// TokenRevokedFor is how long a revocation record fences cached lookups and
// in-flight upgrades. The database remains the authority after this window.
const TokenRevokedFor = 5 * time.Minute

// tokenCacheFor is how long a positive or negative token lookup is cached.
const tokenCacheFor = 30 * time.Second

// touchEvery is the minimum interval between last-seen writes for one device.
// It is deliberately separate from TokenRevokedFor: the two windows happen to
// be equal today but serve different rules.
const touchEvery = 5 * time.Minute

// cachedDevice holds only the seven credential columns the hub needs to build
// a principal. A nil device is a negative hit (no such token, expired or
// read-only without expiry). The stored token never carries database-only
// columns such as CreatedAt or LastSeen, and its Scopes and ExpiresAt value
// are copies never shared with the database row or with a caller.
type cachedDevice struct {
	device *db.DeviceToken
	at     time.Time
	used   time.Time
}

// DeviceReader is the token lookup store the cache needs.
type DeviceReader interface {
	DeviceTokenByHash(context.Context, string) (*db.DeviceToken, error)
}

// DeviceToucher writes the last-seen time for a device token.
type DeviceToucher interface {
	TouchDeviceToken(context.Context, string) error
}

// DeviceCache owns the device-token hash cache, the last-seen throttle and the
// recent revocation records. Its mutex is separate from the hub's link-prefix
// lock; it never calls back into the hub.
type DeviceCache struct {
	mu         sync.Mutex
	byHash     map[string]cachedDevice
	touched    map[string]time.Time
	revokedIDs map[string]time.Time
}

// revoked is the lock-free revocation check used while the caller holds mu.
// An empty id is never revoked; a record younger than TokenRevokedFor is.
func (d *DeviceCache) revoked(id string) bool {
	at, ok := d.revokedIDs[id]
	return id != "" && ok && time.Since(at) < TokenRevokedFor
}

// Revoked reports whether id has a recent revocation record.
func (d *DeviceCache) Revoked(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.revoked(id)
}

// Lookup returns the cached or freshly read device token for hash. A store
// error is returned verbatim and leaves the previous entry untouched; a missing,
// expired or read-only-without-expiry token is cached as a negative hit. The
// result is a copy, so mutating it cannot change the cache.
func (d *DeviceCache) Lookup(ctx context.Context, s DeviceReader, hash string, limit int, now func() time.Time) (db.DeviceToken, bool, error) {
	d.mu.Lock()
	c, hit := d.byHash[hash]
	if hit {
		c.used = now()
		d.byHash[hash] = c
	}
	d.mu.Unlock()

	if !hit || now().Sub(c.at) > tokenCacheFor {
		dt, err := s.DeviceTokenByHash(ctx, hash)
		if err != nil {
			return db.DeviceToken{}, false, err
		}
		readAt := now()
		usedAt := now()
		c = cachedDevice{at: readAt, used: usedAt}
		if dt != nil {
			var expiresAt time.Time
			if dt.ExpiresAt != nil {
				expiresAt = *dt.ExpiresAt
			}
			// Fail closed: read-only sessions require a non-null expiry, and an
			// expired credential is never accepted. A non-read-only token with
			// no expiry (zero time) remains valid.
			if (dt.Role != readOnlyCredentialRole || !expiresAt.IsZero()) &&
				(expiresAt.IsZero() || now().Before(expiresAt)) {
				c.device = copyDevice(dt)
			}
		}

		d.mu.Lock()
		// Revocation may have landed while the database read was in flight:
		// do not publish the value, and do not remember it.
		if c.device != nil && d.revoked(c.device.ID) {
			d.mu.Unlock()
			return db.DeviceToken{}, false, nil
		}
		if d.byHash == nil {
			d.byHash = map[string]cachedDevice{}
			d.touched = map[string]time.Time{}
		}
		if len(d.byHash) >= limit {
			oldestKey := ""
			var oldest time.Time
			for key, entry := range d.byHash {
				if now().Sub(entry.at) > tokenCacheFor {
					delete(d.byHash, key)
				} else if oldestKey == "" || entry.used.Before(oldest) {
					oldestKey, oldest = key, entry.used
				}
			}
			if len(d.byHash) >= limit {
				delete(d.byHash, oldestKey)
			}
		}
		d.byHash[hash] = c
		d.mu.Unlock()
	}

	if c.device == nil {
		return db.DeviceToken{}, false, nil
	}

	// Re-validate expiry on every hit, including a fresh cache entry.
	expiresAt := time.Time{}
	if c.device.ExpiresAt != nil {
		expiresAt = *c.device.ExpiresAt
	}
	expired := (c.device.Role == readOnlyCredentialRole && expiresAt.IsZero()) ||
		(!expiresAt.IsZero() && !now().Before(expiresAt))
	if expired {
		d.mu.Lock()
		delete(d.byHash, hash)
		d.mu.Unlock()
		return db.DeviceToken{}, false, nil
	}

	// A hit may have been copied just before Revoke cleared it: re-check under
	// the lock as the last step.
	d.mu.Lock()
	revoked := d.revoked(c.device.ID)
	d.mu.Unlock()
	if revoked {
		return db.DeviceToken{}, false, nil
	}

	return *copyDevice(c.device), true, nil
}

// Revoke records id and drops every positive cache entry for it. Old records
// at or past the window are pruned in the same lock; recent revocations are
// never evicted for capacity.
func (d *DeviceCache) Revoke(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	if d.revokedIDs == nil {
		d.revokedIDs = map[string]time.Time{}
	}
	for deviceID, at := range d.revokedIDs {
		if now.Sub(at) >= TokenRevokedFor {
			delete(d.revokedIDs, deviceID)
		}
	}
	d.revokedIDs[id] = now
	for hash, entry := range d.byHash {
		if entry.device != nil && entry.device.ID == id {
			delete(d.byHash, hash)
		}
	}
}

// ForgetDevice removes the positive entries of one device. Negative entries,
// other devices and the throttle/revocation maps are untouched.
func (d *DeviceCache) ForgetDevice(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for hash, entry := range d.byHash {
		if entry.device != nil && entry.device.ID == id {
			delete(d.byHash, hash)
		}
	}
}

// ForgetMissing removes only the negative entries for the given token hashes.
func (d *DeviceCache) ForgetMissing(hashes []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, hash := range hashes {
		if entry, ok := d.byHash[hash]; ok && entry.device == nil {
			delete(d.byHash, hash)
		}
	}
}

// ForgetReadOnly drops positive read-only entries except ephemeral view links.
// It does not touch other roles, negative entries or the throttle/revocation maps.
func (d *DeviceCache) ForgetReadOnly() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for hash, entry := range d.byHash {
		if entry.device != nil &&
			entry.device.Role == readOnlyCredentialRole &&
			entry.device.Kind != ViewLinkKind {
			delete(d.byHash, hash)
		}
	}
}

// Touch records a best-effort last-seen write for id, throttled per device.
// A recent revocation or touch completes done synchronously without a store
// write; otherwise exactly one background write runs and done is invoked once
// when it finishes. Throttle time is not rolled back on store failure.
func (d *DeviceCache) Touch(s DeviceToucher, id string, limit int, done func()) {
	d.mu.Lock()
	if d.revoked(id) || time.Since(d.touched[id]) <= touchEvery {
		d.mu.Unlock()
		done()
		return
	}
	if d.touched == nil {
		d.touched = map[string]time.Time{}
	}
	if len(d.touched) >= limit {
		for key, at := range d.touched {
			if time.Since(at) >= touchEvery {
				delete(d.touched, key)
			}
		}
		if len(d.touched) >= limit {
			for key := range d.touched {
				delete(d.touched, key)
				break
			}
		}
	}
	d.touched[id] = time.Now()
	d.mu.Unlock()

	go func() {
		defer done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.TouchDeviceToken(ctx, id)
	}()
}

// copyDevice returns an independent copy of the cached columns, including the
// slice and the expiry timestamp pointer.
func copyDevice(dt *db.DeviceToken) *db.DeviceToken {
	if dt == nil {
		return nil
	}
	cp := &db.DeviceToken{
		ID:        dt.ID,
		Name:      dt.Name,
		Role:      dt.Role,
		Kind:      dt.Kind,
		MachineID: dt.MachineID,
		Scopes:    slices.Clone(dt.Scopes),
	}
	if dt.ExpiresAt != nil {
		expiresAt := *dt.ExpiresAt
		cp.ExpiresAt = &expiresAt
	}
	return cp
}
