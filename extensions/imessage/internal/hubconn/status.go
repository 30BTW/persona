package hubconn

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
)

// Connector status states, the exact wire vocabulary of persona's server/internal/connectorwire at the pinned
// parity commit (the reader's own closed set is imessagewire.ReaderState; the hub status adds the same strings).
const (
	StateOK            = "ok"
	StateNotConfigured = "not_configured"
	StateNoPermission  = "no_permission"
	StateError         = "error"
)

// noMacText is the setup state when no Mac is picked (or the host refuses the call as not switched on). It is the
// built-in settings page's Chinese sentence, kept byte-identical for parity.
const noMacText = "没有设置「信息」：在 设置 › 扩展 › 信息 选一台 Mac"

// Status is connector.status's answer: the same JSON shape and tags as the built-in connectorwire.Status the
// parity goldens recorded (state/account/via/error/guide/last_sync/last_event). The hub's connector schema
// (sdk/go/wire/schema/connector.schema.json) validates it.
type Status struct {
	State         string    `json:"state"`
	Account       string    `json:"account,omitempty"`
	Via           string    `json:"via,omitempty"`
	Error         string    `json:"error,omitempty"`
	Guide         []string  `json:"guide,omitempty"`
	GuideURL      string    `json:"guide_url,omitempty"`
	MissingScopes []string  `json:"missing_scopes,omitempty"`
	LastSync      time.Time `json:"last_sync,omitempty"`
	LastEvent     time.Time `json:"last_event,omitempty"`
}

// Detail is the /api/v1/imessage detail shape the built-in imessagewire.Detail carried (machine is the Mac's
// display name, via is the node's launch/ssh way). E2 serves it from the Conn for parity and tests; the host's
// provider bridge (T16271-6) builds the same JSON for the app routes.
type Detail struct {
	Machine string   `json:"machine"`
	Status  string   `json:"status"`
	Error   string   `json:"error,omitempty"`
	Guide   []string `json:"guide,omitempty"`
	Via     string   `json:"via,omitempty"`
	// AI is "Hand to Persona". The host owns that truth and enforces it (registry hold and not_handed); the
	// built-in Remote defaulted it on and every hub parity golden records true, so the port keeps true.
	AI bool `json:"ai"`
}

// Status returns the kept status with the display fields filled in, exactly as Remote.Status did when a Mac is
// named: Account and Via use the Mac's name ("<name> 上的「信息」"), while the raw node via (launchd|ssh) stays in
// Conn.via for Detail. With no Mac picked the name is empty; Account/Via are left zero so the omitempty tags omit
// them instead of emitting the malformed " 上的「信息」" suffix the unconditional append would produce.
func (c *Conn) Status(context.Context) Status {
	c.mu.Lock()
	st := c.status
	st.Guide = slices.Clone(c.guide)
	c.mu.Unlock()
	if name := c.name(); name != "" {
		st.Account = name
		st.Via = name + " 上的「信息」"
	}
	return st
}

// Detail returns the status with what the app needs to fix it, mirroring Remote.Detail.
func (c *Conn) Detail(context.Context) Detail {
	c.mu.Lock()
	st := c.status
	guide := slices.Clone(c.guide)
	via := c.via
	c.mu.Unlock()
	return Detail{
		Machine: c.name(),
		Status:  st.State,
		Error:   st.Error,
		Guide:   guide,
		Via:     via,
		AI:      true,
	}
}

// How often the loop checks: every five minutes when all is well, every minute while it is not (Remote's intervals).
var (
	checkOK    = 5 * time.Minute
	checkRetry = time.Minute
)

// Run checks the Mac now and then until ctx ends: the 5-minute / 1-minute cadence of the built-in Remote, with a
// timer and the coalesced poke that machines.online and Refresh use to check at once.
func (c *Conn) Run(ctx context.Context) {
	timer := time.NewTimer(checkOK)
	defer timer.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		c.Check(ctx)
		if ctx.Err() != nil {
			return
		}
		wait := checkOK
		if c.Status(ctx).State != StateOK {
			wait = checkRetry
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return
		case <-c.poke:
		case <-timer.C:
		}
	}
}

// Check asks the picked Mac whether its Messages can be read and keeps the answer for Status and Detail. It is the
// port of Remote.Check over the reader's connector.list shape (the node entry carries the reader status under
// "status", which the copied imessagewire.ReaderList decodes), plus the E2 error mappings the slice spec fixes.
// A monotonic sequence fence prevents an older in-flight check from overwriting a newer status, and caller
// context cancellation leaves the shared connector status untouched.
func (c *Conn) Check(ctx context.Context) {
	seq := c.checkSeq.Add(1)
	if c.machine == "" {
		c.mu.Lock()
		if seq >= c.appliedCheckSeq {
			c.appliedCheckSeq = seq
			c.guide, c.via = nil, ""
			c.status = Status{State: StateNotConfigured, Error: noMacText}
		}
		c.mu.Unlock()
		return
	}
	// Warm the display-name cache best effort outside the status lock; Resolve never returns an error and falls
	// back to the id.
	var resolvedName string
	if c.resolveName != nil {
		resolvedName = c.resolveName(ctx, c.machine)
	}

	var list imessagewire.ReaderList
	err := c.nodes(ctx, c.machine, imessagewire.MethodList, map[string]any{}, &list)
	if err != nil {
		// Caller cancellation or deadline expiry on a single request must never poison the shared status.
		if ctx != nil && ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			return
		}
		// Hand-to-Persona gates content reads; connector.list is a status read and is never gated. If a host still
		// answers not_handed here, the last status stands rather than being replaced by an error.
		if errors.Is(err, ErrNotHanded) {
			return
		}
	}

	// Resolve the display name once outside c.mu so status reads never block behind name lookups and a single
	// failed check never invokes c.name() more than once.
	name := resolvedName
	if name == "" {
		name = c.name()
	}

	var becameOK bool
	c.mu.Lock()
	if seq < c.appliedCheckSeq {
		c.mu.Unlock()
		return
	}
	c.appliedCheckSeq = seq
	wasOK := c.status.State == StateOK
	if err != nil {
		c.guide, c.via = nil, ""
		switch {
		case errors.Is(err, ErrNotSwitchedOn):
			c.status.State = StateNotConfigured
			c.status.Error = noMacText
		case errors.Is(err, ErrReaderNotRunning):
			c.status.State = StateError
			c.status.Error = name + " 上读「信息」的程序还没运行"
		default:
			c.status.State = StateError
			c.status.Error = explainWithName(err, name)
		}
		c.mu.Unlock()
		return
	}

	c.guide, c.via = nil, ""
	found := false
	for _, l := range list.Connectors {
		if string(l.ID) == imessagewire.ID {
			found = true
			if !l.State.Valid() {
				c.status = Status{
					State:    StateError,
					Error:    "读不了 " + name + " 上的「信息」：invalid reader state",
					LastSync: c.status.LastSync,
				}
				break
			}
			c.status = Status{State: string(l.State), Error: string(l.Error), LastSync: c.status.LastSync}
			if l.State == imessagewire.ReaderStateOK {
				c.status.LastSync = c.now().UTC()
			}
			c.guide = slices.Clone(l.Guide)
			c.via = l.Via
			becameOK = l.State == imessagewire.ReaderStateOK && !wasOK
			break
		}
	}
	if !found {
		c.status = Status{State: StateNotConfigured, Error: name + " 不是 Mac，或者上面没有「信息」的数据"}
	}
	c.mu.Unlock()

	if becameOK {
		if c.onBecomeOK != nil {
			c.onBecomeOK()
		} else {
			c.WakeWatch()
		}
	}
}

// explain is a failed call in the built-in's exact Chinese words for the app. The four original mappings are
// byte-ported from Remote.explain; the new E2 sentinels get their state/text in Check because two of them change
// the state (not_configured / the reader-not-running error).
func (c *Conn) explain(err error) string {
	return explainWithName(err, c.name())
}

func explainWithName(err error, name string) string {
	switch {
	case errors.Is(err, ErrOffline):
		return name + " 不在线"
	case errors.Is(err, ErrNodeTooOld):
		return name + " 上的 Persona 太旧，更新后才能读「信息」"
	case errors.Is(err, imessagewire.ErrNoPermission):
		return "macOS 不让 Persona 读 " + name + " 上的「信息」：要给它「完全磁盘访问权限」"
	case errors.Is(err, imessagewire.ErrNoChat):
		return "没有这个会话"
	}
	return "读不了 " + name + " 上的「信息」：" + err.Error()
}
