package assistant

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"golang.org/x/sync/singleflight"
)

const (
	devicesListTTL         = 3 * time.Second
	devicesListReadTimeout = 10 * time.Second
)

type devicesListReply struct {
	Devices     []Device    `json:"devices"`
	PhoneOnline bool        `json:"phone_online"`
	Apps        []ClientApp `json:"apps"`
}

type devicesListCache struct {
	ttl time.Duration
	now func() time.Time

	mu      sync.Mutex
	at      time.Time
	reply   devicesListReply
	gen     uint64
	started uint64
	stored  uint64
	group   singleflight.Group
}

type cachedDevicesKey struct{}

// withCachedDevices lets a read-only view reuse the hub's recent inventory (#22242).
func withCachedDevices(ctx context.Context) context.Context {
	return context.WithValue(ctx, cachedDevicesKey{}, true)
}

type requestDeviceMemoKey struct{}

type requestDeviceMemo struct {
	once  sync.Once
	reply devicesListReply
}

// withRequestDeviceMemo shares the first inventory read and memoizes settings for this request (#22794).
func withRequestDeviceMemo(ctx context.Context) context.Context {
	return context.WithValue(models.WithSettingsMemo(ctx), requestDeviceMemoKey{}, &requestDeviceMemo{})
}

// withRequestDevices is ctx with a request's device memo that already holds devs: what reads the inventory under it
// asks the hub for no list.
func withRequestDevices(ctx context.Context, devs ...Device) context.Context {
	memo := &requestDeviceMemo{reply: devicesListReply{Devices: devs}}
	memo.once.Do(func() {})
	return context.WithValue(ctx, requestDeviceMemoKey{}, memo)
}

// withTaskViewMemo lets a task view share its reads across rows: the hub's inventory, the settings and the
// launchers' (#22219).
func withTaskViewMemo(ctx context.Context) context.Context {
	return models.WithLauncherViewMemo(withRequestDeviceMemo(withCachedDevices(ctx)))
}

// withoutRequestDeviceMemo keeps caller metadata for a launcher refresh but hides its read-only snapshots.
// context.WithoutCancel alone preserves context values.
func withoutRequestDeviceMemo(ctx context.Context) context.Context {
	if _, ok := ctx.Value(requestDeviceMemoKey{}).(*requestDeviceMemo); !ok {
		return ctx
	}
	ctx = context.WithValue(ctx, requestDeviceMemoKey{}, nil)
	return context.WithValue(ctx, models.SettingsMemoKey{}, nil)
}

func (s *Service) invalidateDevicesList() {
	c := &s.devicesList
	c.mu.Lock()
	c.reply, c.stored = devicesListReply{}, 0
	c.gen++
	c.mu.Unlock()
}

func (c *devicesListCache) hit() bool {
	return c.stored != 0 && c.now().Sub(c.at) < c.ttl
}

// Live reads refill the cache. Only display reads can use it or join a flight.
func (s *Service) readDevicesList(ctx context.Context) (devicesListReply, error) {
	c := &s.devicesList
	if c.ttl <= 0 {
		return s.fetchDevicesList(ctx)
	}
	cached := ctx.Value(cachedDevicesKey{}) == true
	if cached {
		if err := ctx.Err(); err != nil {
			return devicesListReply{}, err
		}
	}
	c.mu.Lock()
	gen := c.gen
	if !cached {
		c.mu.Unlock()
		return s.refreshDevicesList(ctx, gen)
	}
	if c.hit() {
		reply := c.reply
		c.mu.Unlock()
		return reply, nil
	}

	// Join the flight before a concurrent refresh can store its reply and finish.
	ch := c.group.DoChan(strconv.FormatUint(gen, 10), func() (any, error) {
		// A caller leaving must not cancel the other callers' read (#22242).
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), devicesListReadTimeout)
		defer cancel()
		return s.refreshDevicesList(fetchCtx, gen)
	})
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return devicesListReply{}, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return devicesListReply{}, res.Err
		}
		return res.Val.(devicesListReply), nil
	}
}

func (s *Service) refreshDevicesList(ctx context.Context, gen uint64) (devicesListReply, error) {
	c := &s.devicesList
	c.mu.Lock()
	c.started++
	seq := c.started
	c.mu.Unlock()

	reply, err := s.fetchDevicesList(ctx)
	if err != nil {
		return reply, err
	}
	c.mu.Lock()
	// An older read must not undo an invalidation or replace a newer reply (#22242).
	if c.gen == gen && c.stored < seq {
		c.reply, c.at, c.stored = reply, c.now(), seq
	}
	c.mu.Unlock()
	return reply, nil
}

func (s *Service) fetchDevicesList(ctx context.Context) (devicesListReply, error) {
	var reply devicesListReply
	err := s.call(ctx, DeviceAll, DeviceDevicesList, map[string]any{}, &reply)
	return reply, err
}

func (s *Service) deviceInventory(ctx context.Context) devicesListReply {
	read := func() devicesListReply {
		reply, err := s.readDevicesList(ctx)
		if err != nil {
			s.logf("assistant: devices: %v", err)
		}
		return reply
	}
	if memo, _ := ctx.Value(requestDeviceMemoKey{}).(*requestDeviceMemo); memo != nil {
		memo.once.Do(func() { memo.reply = read() })
		return memo.reply
	}
	return read()
}

// devicesAndPhone is the hub's machine inventory, phone connection, and app versions.
func (s *Service) devicesAndPhone(ctx context.Context) ([]Device, bool, []ClientApp) {
	reply := s.deviceInventory(ctx)
	return slices.Clone(reply.Devices), reply.PhoneOnline, slices.Clone(reply.Apps)
}
