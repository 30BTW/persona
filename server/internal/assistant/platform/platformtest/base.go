package platformtest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// CallFunc answers a call in a FakeBase: what it returns goes through JSON into the caller's out, as a real answer
// does.
type CallFunc func(ctx context.Context, target, method string, params any) (any, error)

// FakeBase is a platform.Base for a component's tests. NewBase makes one on a MemStore; the Set and Handle methods
// say what it answers, and Logs, Events, Pushes and Publishes what the component did. It is safe for the component's
// goroutines. A zero FakeBase works too, without a store and without logging to a test.
type FakeBase struct {
	mu        sync.Mutex
	store     platform.Store
	hello     assistantwire.Hello
	location  *time.Location
	devices   []assistantwire.Device
	sessions  map[string][]proto.Session
	webBase   string
	call, app CallFunc
	runCtx    context.Context
	logf      func(string, ...any)
	logs      []string
	events    []map[string]any
	pushes    []assistantwire.Notification
	publishes int
}

var _ platform.Base = (*FakeBase)(nil)

// NewBase is a FakeBase on a new MemStore, in UTC, with no machines, whose run ends with the test and whose log goes
// to t.Logf until the test ends (a component's goroutine logging later must not fail the test).
func NewBase(t testing.TB) *FakeBase {
	b := &FakeBase{store: &MemStore{}, location: time.UTC, sessions: map[string][]proto.Session{}, runCtx: t.Context()}
	done := false
	t.Cleanup(func() {
		b.mu.Lock()
		done = true
		b.mu.Unlock()
	})
	b.logf = func(format string, args ...any) {
		if !done {
			t.Logf(format, args...)
		}
	}
	return b
}

// MemStore is the store, when it is the MemStore NewBase made.
func (b *FakeBase) MemStore() *MemStore {
	b.mu.Lock()
	defer b.mu.Unlock()
	m, _ := b.store.(*MemStore)
	return m
}

// SetStore replaces the store; nil is running without a database.
func (b *FakeBase) SetStore(s platform.Store) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.store = s
}

// SetHello sets the hub's hello, its locale the user's language.
func (b *FakeBase) SetHello(h assistantwire.Hello) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.hello = h
}

// SetLocation sets the user's time zone.
func (b *FakeBase) SetLocation(loc *time.Location) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.location = loc
}

// SetDevices sets the user's machines.
func (b *FakeBase) SetDevices(d ...assistantwire.Device) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.devices = slices.Clone(d)
}

// SetSessions sets a machine's sessions; the machine need not be among the devices.
func (b *FakeBase) SetSessions(machine string, list ...proto.Session) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sessions == nil {
		b.sessions = map[string][]proto.Session{}
	}
	b.sessions[machine] = slices.Clone(list)
}

// SetWebBase sets the web app's address.
func (b *FakeBase) SetWebBase(url string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.webBase = url
}

// HandleCalls answers Call (target is the device); without it a call fails with assistantwire.ErrNoDevice.
func (b *FakeBase) HandleCalls(fn CallFunc) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.call = fn
}

// HandleAppCalls answers AppCall (target is the app); without it an app call fails.
func (b *FakeBase) HandleAppCalls(fn CallFunc) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.app = fn
}

// Logs are the lines logged so far.
func (b *FakeBase) Logs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.logs)
}

// Events are the events told to the apps so far.
func (b *FakeBase) Events() []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.events)
}

// Pushes are the notifications pushed so far.
func (b *FakeBase) Pushes() []assistantwire.Notification {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.pushes)
}

// Publishes is how many times the snapshot was published.
func (b *FakeBase) Publishes() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.publishes
}

func (b *FakeBase) Store() platform.Store {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.store
}

func (b *FakeBase) Lang(ctx context.Context) i18n.Lang {
	return i18n.Lang(b.Hello(ctx).Locale).Or(i18n.Default)
}

func (b *FakeBase) Location(context.Context) *time.Location {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.location == nil {
		return time.UTC
	}
	return b.location
}

func (b *FakeBase) Hello(context.Context) assistantwire.Hello {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.hello
}

func (b *FakeBase) Call(ctx context.Context, device, method string, params, out any) error {
	b.mu.Lock()
	fn := b.call
	b.mu.Unlock()
	if fn == nil {
		return assistantwire.ErrNoDevice
	}
	return answer(fn, ctx, device, method, params, out)
}

func (b *FakeBase) AppCall(ctx context.Context, app, method string, params, out any) error {
	b.mu.Lock()
	fn := b.app
	b.mu.Unlock()
	if fn == nil {
		return fmt.Errorf("platformtest: no app call handler for %s %s", app, method)
	}
	return answer(fn, ctx, app, method, params, out)
}

// answer runs fn and reads what it returns into out through JSON.
func answer(fn CallFunc, ctx context.Context, target, method string, params, out any) error {
	res, err := fn(ctx, target, method, params)
	if err != nil || out == nil || res == nil {
		return err
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (b *FakeBase) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	list, _ := b.Sessions(ctx, machine)
	for _, s := range list {
		if s.SessionID == id {
			return s, true
		}
	}
	return proto.Session{}, false
}

func (b *FakeBase) Sessions(_ context.Context, machine string) ([]proto.Session, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	list, ok := b.sessions[machine]
	if !ok && !slices.ContainsFunc(b.devices, func(d assistantwire.Device) bool { return d.ID == machine }) {
		return nil, assistantwire.ErrNoDevice
	}
	return slices.Clone(list), nil
}

func (b *FakeBase) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	for _, d := range b.Devices(ctx) {
		if d.ID == id {
			return d, true
		}
	}
	return assistantwire.Device{}, false
}

func (b *FakeBase) Devices(context.Context) []assistantwire.Device {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.devices)
}

func (b *FakeBase) Publish(context.Context) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.publishes++
}

func (b *FakeBase) Event(_ context.Context, ev map[string]any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, ev)
}

func (b *FakeBase) Push(_ context.Context, n assistantwire.Notification) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pushes = append(b.pushes, n)
}

func (b *FakeBase) RunCtx() context.Context {
	if b.runCtx == nil {
		return context.Background()
	}
	return b.runCtx
}

func (b *FakeBase) Logf(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logs = append(b.logs, fmt.Sprintf(format, args...))
	if b.logf != nil {
		b.logf(format, args...)
	}
}

func (b *FakeBase) WebBase(context.Context) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.webBase
}
