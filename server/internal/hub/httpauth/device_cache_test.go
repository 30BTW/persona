package httpauth

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type cacheReaderFunc func(context.Context, string) (*db.DeviceToken, error)

func (f cacheReaderFunc) DeviceTokenByHash(ctx context.Context, hash string) (*db.DeviceToken, error) {
	return f(ctx, hash)
}

type cacheTouchFunc func(context.Context, string) error

func (f cacheTouchFunc) TouchDeviceToken(ctx context.Context, id string) error {
	return f(ctx, id)
}

func cacheToken(id, role, kind string, expiresAt *time.Time) *db.DeviceToken {
	return &db.DeviceToken{ID: id, Name: "name-" + id, Role: role, Kind: kind,
		MachineID: "machine-" + id, Scopes: []string{"read", "write"}, ExpiresAt: expiresAt}
}

type mutableClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *mutableClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *mutableClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

type gateClock struct {
	mu      sync.Mutex
	t       time.Time
	n       int
	armed   bool
	gate    chan struct{}
	entered chan struct{}
	once    sync.Once
}

func (c *gateClock) now() time.Time {
	c.mu.Lock()
	c.n++
	n := c.n
	armed := c.armed
	gate := c.gate
	entered := c.entered
	c.mu.Unlock()
	if armed && n == 3 {
		c.once.Do(func() { close(entered) })
		<-gate
	}
	return c.t
}

func (c *gateClock) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n = 0
	c.armed = true
}

func TestDeviceCacheRevokeDuringRead(t *testing.T) {
	for _, expired := range []bool{false, true} {
		name := "cold"
		if expired {
			name = "expired"
		}
		t.Run(name, func(t *testing.T) {
			t0 := time.Unix(1700000000, 0)
			clock := &mutableClock{t: t0}
			cache := &DeviceCache{}
			hash := "hash-dev"
			started := make(chan struct{}, 1)
			release := make(chan struct{})
			var calls atomic.Int32
			reader := cacheReaderFunc(func(_ context.Context, _ string) (*db.DeviceToken, error) {
				if expired && calls.Add(1) == 1 {
					return cacheToken("dev", "full", "", nil), nil
				}
				started <- struct{}{}
				<-release
				return cacheToken("dev", "full", "", nil), nil
			})

			if expired {
				if _, ok, err := cache.Lookup(context.Background(), reader, hash, 8, clock.now); err != nil || !ok {
					t.Fatalf("seed lookup: ok=%v err=%v", ok, err)
				}
				clock.set(t0.Add(31 * time.Second))
			}

			result := make(chan struct {
				ok  bool
				err error
			}, 1)
			go func() {
				_, ok, err := cache.Lookup(context.Background(), reader, hash, 8, clock.now)
				result <- struct {
					ok  bool
					err error
				}{ok, err}
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("reader did not block")
			}
			cache.Revoke("dev")
			close(release)
			got := <-result
			if got.ok || got.err != nil {
				t.Fatalf("lookup after in-flight revoke: ok=%v err=%v", got.ok, got.err)
			}
			cache.mu.Lock()
			_, present := cache.byHash[hash]
			cache.mu.Unlock()
			if present {
				t.Fatal("revoked read was published")
			}
		})
	}
}

func TestDeviceCacheRevokeAfterHit(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	clock := &gateClock{t: t0, gate: make(chan struct{}), entered: make(chan struct{})}
	cache := &DeviceCache{}
	hash := "hash-dev"
	expires := t0.Add(time.Hour)
	reader := cacheReaderFunc(func(context.Context, string) (*db.DeviceToken, error) {
		return cacheToken("dev", "full", "", &expires), nil
	})
	if _, ok, err := cache.Lookup(context.Background(), reader, hash, 8, clock.now); err != nil || !ok {
		t.Fatalf("seed: ok=%v err=%v", ok, err)
	}

	clock.reset()
	result := make(chan bool, 1)
	go func() {
		_, ok, err := cache.Lookup(context.Background(), reader, hash, 8, clock.now)
		if err != nil {
			t.Error(err)
		}
		result <- ok
	}()
	select {
	case <-clock.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("lookup did not reach expiry check")
	}
	cache.Revoke("dev")
	close(clock.gate)
	if ok := <-result; ok {
		t.Fatal("hot hit authenticated a revoked device")
	}
	cache.mu.Lock()
	_, present := cache.byHash[hash]
	cache.mu.Unlock()
	if present {
		t.Fatal("revoked hot entry remained")
	}
}

func TestDeviceCacheChecksExpiryOnHit(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	clock := &mutableClock{t: t0}
	cache := &DeviceCache{}
	hash := "hash-ro"
	expires := t0.Add(10 * time.Second)
	lastSeen := t0
	row := &db.DeviceToken{
		ID: "ro", Name: "name-ro", Role: readOnlyCredentialRole, Kind: "readonly",
		MachineID: "machine-ro", Scopes: []string{"read"}, ExpiresAt: &expires,
		CreatedAt: t0, LastSeen: &lastSeen,
	}
	reader := cacheReaderFunc(func(context.Context, string) (*db.DeviceToken, error) {
		return row, nil
	})

	dev, ok, err := cache.Lookup(context.Background(), reader, hash, 8, clock.now)
	if err != nil || !ok {
		t.Fatalf("valid read-only: ok=%v err=%v", ok, err)
	}
	if len(dev.Scopes) != 1 || dev.ExpiresAt == nil || !dev.ExpiresAt.Equal(expires) {
		t.Fatalf("copied fields wrong: %+v", dev)
	}
	if !dev.CreatedAt.IsZero() || dev.LastSeen != nil {
		t.Fatalf("database-only columns cached on first read: %+v", dev)
	}
	dev.Scopes[0] = "mutated"
	*dev.ExpiresAt = t0.Add(time.Hour)

	cache.mu.Lock()
	_, present := cache.byHash[hash]
	cache.mu.Unlock()
	if !present {
		t.Fatal("positive entry missing before expiry")
	}

	clock.set(t0.Add(5 * time.Second))
	dev2, ok, err := cache.Lookup(context.Background(), reader, hash, 8, clock.now)
	if err != nil || !ok {
		t.Fatalf("before credential expiry: ok=%v err=%v", ok, err)
	}
	if dev2.Scopes[0] != "read" || dev2.ExpiresAt.Equal(t0.Add(time.Hour)) {
		t.Fatal("caller mutation changed cached value")
	}
	if !dev2.CreatedAt.IsZero() || dev2.LastSeen != nil {
		t.Fatalf("database-only columns returned on hot hit: %+v", dev2)
	}

	clock.set(t0.Add(10 * time.Second)) // expiry instant, cache still young (<30s)
	if _, ok, err := cache.Lookup(context.Background(), reader, hash, 8, clock.now); ok || err != nil {
		t.Fatalf("expired on hot hit: ok=%v err=%v", ok, err)
	}
	cache.mu.Lock()
	_, present = cache.byHash[hash]
	cache.mu.Unlock()
	if present {
		t.Fatal("expired entry was not deleted")
	}

	zeroTime := time.Time{}
	zeroExpiry := &DeviceCache{}
	zeroReader := cacheReaderFunc(func(context.Context, string) (*db.DeviceToken, error) {
		return &db.DeviceToken{
			ID: "ro-zero", Role: readOnlyCredentialRole, Kind: "readonly",
			ExpiresAt: &zeroTime, CreatedAt: t0, LastSeen: &lastSeen,
		}, nil
	})
	if _, ok, err := zeroExpiry.Lookup(context.Background(), zeroReader, "h2", 8, clock.now); ok || err != nil {
		t.Fatalf("zero-time expiry read-only accepted: ok=%v err=%v", ok, err)
	}
	zeroExpiry.mu.Lock()
	entry, cached := zeroExpiry.byHash["h2"]
	zeroExpiry.mu.Unlock()
	if !cached || entry.device != nil {
		t.Fatal("zero-time expiry read-only token was not cached as a negative hit")
	}
}

func TestDeviceCacheOutageDoesNotPublish(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	clock := &mutableClock{t: t0}
	cache := &DeviceCache{}
	hash := "hash-dev"
	devErr := errors.New("store down")
	valid := cacheToken("dev", "full", "", nil)
	var fail atomic.Bool
	reader := cacheReaderFunc(func(context.Context, string) (*db.DeviceToken, error) {
		if fail.Load() {
			return nil, devErr
		}
		return valid, nil
	})

	fail.Store(true)
	if _, ok, err := cache.Lookup(context.Background(), reader, hash, 8, clock.now); ok || !errors.Is(err, devErr) {
		t.Fatalf("cold outage: ok=%v err=%v", ok, err)
	}
	cache.mu.Lock()
	_, present := cache.byHash[hash]
	cache.mu.Unlock()
	if present {
		t.Fatal("outage wrote an entry")
	}

	fail.Store(false)
	if _, ok, err := cache.Lookup(context.Background(), reader, hash, 8, clock.now); err != nil || !ok {
		t.Fatalf("seed: ok=%v err=%v", ok, err)
	}
	clock.set(t0.Add(31 * time.Second))
	fail.Store(true)
	if _, ok, err := cache.Lookup(context.Background(), reader, hash, 8, clock.now); ok || !errors.Is(err, devErr) {
		t.Fatalf("expired outage: ok=%v err=%v", ok, err)
	}
	cache.mu.Lock()
	entry, cached := cache.byHash[hash]
	cache.mu.Unlock()
	if !cached || entry.device == nil || entry.device.ID != "dev" || !entry.at.Equal(t0) {
		t.Fatalf("old entry overwritten by outage: %+v cached=%v", entry, cached)
	}

	fail.Store(false)
	if _, ok, err := cache.Lookup(context.Background(), reader, hash, 8, clock.now); err != nil || !ok {
		t.Fatalf("recovery: ok=%v err=%v", ok, err)
	}
}

func TestDeviceCacheForgetScopes(t *testing.T) {
	cache := &DeviceCache{byHash: map[string]cachedDevice{}}
	now := time.Now()
	put := func(hash, id, role, kind string, positive bool) {
		var device *db.DeviceToken
		if positive {
			device = cacheToken(id, role, kind, nil)
		}
		cache.byHash[hash] = cachedDevice{device: device, at: now, used: now}
	}
	put("h1", "d1", "full", "link", true)
	put("h6", "d1", "full", "link", true)
	put("h2", "vl", readOnlyCredentialRole, ViewLinkKind, true)
	put("h3", "ro", readOnlyCredentialRole, "readonly", true)
	put("h4", "", "", "", false)
	put("h5", "", "", "", false)

	cache.ForgetMissing([]string{"h4"})
	cache.mu.Lock()
	_, h1 := cache.byHash["h1"]
	_, h4 := cache.byHash["h4"]
	_, h5 := cache.byHash["h5"]
	cache.mu.Unlock()
	if !h1 || h4 || !h5 {
		t.Fatalf("ForgetMissing scope wrong: h1=%v h4=%v h5=%v", h1, h4, h5)
	}

	cache.ForgetDevice("d1")
	cache.mu.Lock()
	_, h6 := cache.byHash["h6"]
	_, h2 := cache.byHash["h2"]
	_, h3 := cache.byHash["h3"]
	cache.mu.Unlock()
	if h6 || !h2 || !h3 {
		t.Fatalf("ForgetDevice scope wrong: h6=%v h2=%v h3=%v", h6, h2, h3)
	}
	if cache.Revoked("d1") {
		t.Fatal("ForgetDevice cleared or fabricated a revocation record")
	}

	cache.ForgetReadOnly()
	cache.mu.Lock()
	_, h3 = cache.byHash["h3"]
	_, h2 = cache.byHash["h2"]
	_, h5 = cache.byHash["h5"]
	cache.mu.Unlock()
	if h3 || !h2 || !h5 {
		t.Fatalf("ForgetReadOnly scope wrong: h3=%v h2=%v h5=%v", h3, h2, h5)
	}

	// Another device's positive entry must survive revoking "vl".
	put("h7", "d2", "full", "link", true)
	cache.Revoke("vl")
	cache.mu.Lock()
	_, h2 = cache.byHash["h2"]
	_, h5 = cache.byHash["h5"]
	_, h7 := cache.byHash["h7"]
	cache.mu.Unlock()
	if h2 || !h5 || !h7 {
		t.Fatalf("Revoke scope wrong: h2=%v h5=%v h7=%v", h2, h5, h7)
	}
}

func TestDeviceCacheTouchCompletion(t *testing.T) {
	var writes atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	touch := cacheTouchFunc(func(context.Context, string) error {
		writes.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return errors.New("write failed")
	})
	cache := &DeviceCache{}
	done := make(chan struct{}, 8)
	doneOnce := func() { done <- struct{}{} }
	waitDone := func(label string) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", label)
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); cache.Touch(touch, "dev", 8, doneOnce) }()
	go func() { defer wg.Done(); cache.Touch(touch, "dev", 8, doneOnce) }()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the single write to start")
	}
	if writes.Load() != 1 {
		t.Fatalf("writes = %d, want 1", writes.Load())
	}
	waitDone("the throttled caller")
	close(release)
	waitDone("the background writer")
	wg.Wait()

	// Failure does not roll back the throttle: another touch writes nothing.
	cache.Touch(touch, "dev", 8, doneOnce)
	if writes.Load() != 1 {
		t.Fatalf("throttle lost after failed write: writes=%d", writes.Load())
	}
	waitDone("the throttled retry")

	// A never-touched device proves the revocation gate itself: there is no
	// throttle record that could suppress the write.
	cache.Revoke("fresh-dev")
	cache.Touch(touch, "fresh-dev", 8, doneOnce)
	if writes.Load() != 1 {
		t.Fatalf("revoked fresh device triggered a write: writes=%d", writes.Load())
	}
	waitDone("the revoked fresh device")
}

func TestNegativeTokenCacheBound(t *testing.T) {
	cache := &DeviceCache{}
	reader := cacheReaderFunc(func(context.Context, string) (*db.DeviceToken, error) {
		return nil, nil
	})
	now := time.Now()
	for i := 0; i < 40; i++ {
		if _, ok, err := cache.Lookup(context.Background(), reader, "hash-"+string(rune('a'+i%26))+string(rune('0'+i%10)), 8, func() time.Time { return now }); err != nil || ok {
			t.Fatalf("negative lookup %d: ok=%v err=%v", i, ok, err)
		}
		cache.mu.Lock()
		n := len(cache.byHash)
		cache.mu.Unlock()
		if n > 8 {
			t.Fatalf("negative cache unbounded: %d", n)
		}
	}
	cache.mu.Lock()
	for key, entry := range cache.byHash {
		entry.at = now.Add(-31 * time.Second)
		cache.byHash[key] = entry
	}
	cache.mu.Unlock()
	if _, ok, err := cache.Lookup(context.Background(), reader, "hash-after-expiry", 8, func() time.Time { return now }); err != nil || ok {
		t.Fatalf("expired lookup: ok=%v err=%v", ok, err)
	}
	cache.mu.Lock()
	n := len(cache.byHash)
	cache.mu.Unlock()
	if n != 1 {
		t.Fatalf("expired entries not cleared: %d", n)
	}
}

func TestDeviceRevocationRetention(t *testing.T) {
	cache := &DeviceCache{revokedIDs: map[string]time.Time{
		"dev_old":    time.Now().Add(-2 * TokenRevokedFor),
		"dev_recent": time.Now().Add(-time.Minute),
	}}
	if cache.Revoked("dev_old") || cache.Revoked("dev_unknown") || cache.Revoked("") {
		t.Fatal("expired, unknown or empty id marked revoked")
	}
	cache.Revoke("dev_new")
	if !cache.Revoked("dev_new") || !cache.Revoked("dev_recent") {
		t.Fatal("recent revocations were not retained")
	}
	cache.mu.Lock()
	_, retained := cache.revokedIDs["dev_old"]
	cache.mu.Unlock()
	if retained {
		t.Fatal("expired revocation was not pruned")
	}
}
