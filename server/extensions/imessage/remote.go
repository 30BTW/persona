package imessage

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/imessage/reader"
)

const ID = reader.ID

// Remote reads one computer through the caller the host bound to it. Only
// contact-scoped reads are available through the Manager protocol.
type Remote struct {
	machineID   string
	name        func() string
	resolveName func(context.Context, string) string
	call        func(context.Context, string, any, any) error

	mu              sync.Mutex
	status          wire.ConnectorStatus
	via             string
	poke            chan struct{}
	watchNow        chan struct{}
	appliedCheckSeq uint64
	checkSeq        atomic.Uint64

	// location is the user's time zone, for the times the models read (the hub's userLocation).
	location func() *time.Location

	ai             atomic.Bool // "Hand to Persona" (persona.go)
	revocations    atomic.Uint64
	lookSeq        atomic.Uint64
	inboxMu        sync.Mutex
	things         []wire.ConnectorInboxThing
	contexts       map[string]string // conversation + newest message → its last messages as text
	newest         time.Time         // the newest conversation Watch saw
	appliedLookSeq uint64
}

func NewRemote(id, machine string, call func(context.Context, string, any, any) error) *Remote {
	c := &Remote{machineID: id, name: func() string { return machine }, call: call, poke: make(chan struct{}, 1),
		watchNow: make(chan struct{}, 1), contexts: map[string]string{},
		status: wire.ConnectorStatus{State: wire.ConnectorStateError, Error: "正在问 " + machine + "…"}}
	c.ai.Store(true)
	return c
}

func (c *Remote) SetZone(z func() *time.Location) { c.location = z }
func (c *Remote) ID() string                      { return ID }
func (c *Remote) Name() string                    { return contribution.Name }

func (c *Remote) Status(context.Context) wire.ConnectorStatus {
	st, _ := c.ReaderStatus()
	st.Via = st.Account + " 上的「信息」"
	return st
}

// ReaderStatus preserves the node launch method for the owner's settings page.
func (c *Remote) ReaderStatus() (wire.ConnectorStatus, string) {
	name := c.name()
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.status
	st.Account = name
	st.Guide = slices.Clone(c.status.Guide)
	return st, c.via
}

// Machine is the Mac it reads, as it was configured (an id, or hub.json's name).
func (c *Remote) Machine() string { return c.machineID }

// MachineOnline: the Mac just connected, so look again.
func (c *Remote) MachineOnline(id string) {
	if id == c.machineID {
		c.Refresh()
		c.wakeWatch()
	}
}

// Refresh checks again soon (a read just failed for want of permission, or it may have been granted).
func (c *Remote) Refresh() {
	select {
	case c.poke <- struct{}{}:
	default:
	}
}

// How often Run checks: when all is well, and when it is not.
const (
	checkOK    = 5 * time.Minute
	checkRetry = time.Minute
)

// Run checks the Mac now and then until ctx ends.
func (c *Remote) Run(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		c.Check(ctx)
		if ctx.Err() != nil {
			return
		}
		wait := checkOK
		if c.Status(ctx).State != wire.ConnectorStateOk {
			wait = checkRetry
		}
		select {
		case <-ctx.Done():
			return
		case <-c.poke:
		case <-time.After(wait):
		}
	}
}

// Check asks the Mac whether its Messages can be read, and keeps the answer for Status and Detail. A monotonic
// sequence fence prevents an older in-flight check from overwriting a newer status; caller cancellation or
// deadline expiry on one request leaves the shared status untouched.
func (c *Remote) Check(ctx context.Context) {
	seq := c.checkSeq.Add(1)
	if c.machineID == "" {
		c.mu.Lock()
		if seq >= c.appliedCheckSeq {
			c.appliedCheckSeq = seq
			c.status.Guide, c.via = nil, ""
			c.status.State = wire.ConnectorStateNotConfigured
			c.status.Error = "不是 Mac，或者上面没有「信息」的数据"
		}
		c.mu.Unlock()
		return
	}
	var resolvedName string
	if c.resolveName != nil {
		resolvedName = c.resolveName(ctx, c.machineID)
	}
	var list struct {
		Connectors []struct {
			ID string `json:"id"`
			reader.Status
		} `json:"connectors"`
	}
	err := c.call(ctx, "connector.list", map[string]any{}, &list)
	if err != nil && ctx != nil && ctx.Err() != nil &&
		(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		// One canceled request must never poison a healthy or otherwise current status.
		return
	}
	if isNotHanded(err) {
		// connector.list is a status read and is never gated; if the host still answers not_handed, keep the
		// last status instead of replacing it with an error.
		return
	}
	name := resolvedName
	if name == "" {
		name = c.name()
	}

	c.mu.Lock()
	if seq < c.appliedCheckSeq {
		c.mu.Unlock()
		return
	}
	c.appliedCheckSeq = seq
	wasOK := c.status.State == wire.ConnectorStateOk
	c.status.Guide, c.via = nil, ""
	if err != nil {
		c.status.State, c.status.Error = wire.ConnectorStateError, c.Explain(err)
		c.mu.Unlock()
		return
	}
	found := false
	becameOK := false
	for _, l := range list.Connectors {
		if l.ID == ID {
			found = true
			if !validReaderState(string(l.State)) {
				c.status = wire.ConnectorStatus{
					State:    wire.ConnectorStateError,
					Error:    "读不了 " + name + " 上的「信息」：invalid reader state",
					LastSync: c.status.LastSync,
				}
				break
			}
			c.status = wire.ConnectorStatus{State: string(l.State), Error: string(l.Error), LastSync: c.status.LastSync}
			if l.State == reader.StateOK {
				c.status.LastSync = time.Now().UTC()
			}
			c.status.Guide = slices.Clone(l.Guide)
			c.via = l.Via
			becameOK = l.State == reader.StateOK && !wasOK
			break
		}
	}
	if !found {
		c.status = wire.ConnectorStatus{State: wire.ConnectorStateNotConfigured, Error: name + " 不是 Mac，或者上面没有「信息」的数据"}
	}
	c.mu.Unlock()

	if becameOK {
		c.wakeWatch()
	}
}

func validReaderState(state string) bool {
	switch state {
	case string(reader.StateOK), string(reader.StateNotConfigured),
		string(reader.StateNoPermission), string(reader.StateError):
		return true
	default:
		return false
	}
}

// isNotHanded recognizes both the local ErrNotHanded sentinel and the wire error code "not_handed".
// ext.Error does not implement Is/Unwrap, so a coded error must be matched with errors.As.
func isNotHanded(err error) bool {
	if errors.Is(err, ErrNotHanded) {
		return true
	}
	var coded *ext.Error
	return errors.As(err, &coded) && coded.Code == "not_handed"
}

func (c *Remote) Explain(err error) string {
	var failure *ext.Error
	if errors.As(err, &failure) {
		switch failure.Code {
		case "offline":
			return c.name() + " 不在线"
		case "node_too_old":
			return c.name() + " 上的 Persona 太旧，更新后才能读「信息」"
		case "no_permission":
			return "macOS 不让 Persona 读 " + c.name() + " 上的「信息」：要给它「完全磁盘访问权限」"
		case "no_chat":
			return "没有这个会话"
		}
	}
	return "读不了 " + c.name() + " 上的「信息」：" + err.Error()
}

func (c *Remote) readForPersona(ctx context.Context, method string, params map[string]any, out any) error {
	generation := c.revocations.Load()
	if !c.AI() {
		return ErrNotHanded
	}
	params["id"], params["keep"] = ID, reader.KeepContacts
	err := c.call(ctx, method, params, out)
	var failure *ext.Error
	if errors.As(err, &failure) {
		switch failure.Code {
		case "not_handed":
			// Atomically revoke this generation and clear memory; a stale call from an earlier generation
			// loses the CAS and cannot clear data that arrived after sharing resumed.
			c.revokeGeneration(generation)
			return ErrNotHanded
		case "no_permission", "node_too_old", "offline":
			c.Refresh()
		}
	}
	if !c.handedSince(generation) {
		return ErrNotHanded
	}
	return err
}
