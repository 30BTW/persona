// Package hubedge is the hub's edge (docs/operations/hub-restart.md "Blue-green switching: the hub's edge"): a thin process that holds the hub's
// listening sockets for as long as the service runs and relays every connection, byte for byte, to the hub process
// serving now (the active slot). A new hub binary is started next to the one serving, checks itself while the old one
// goes on, and only then do the two hand over: the edge holds new connections back for the second or two that takes
// (they wait, none is refused), the old one stops the way a planned stop does (hub_restarting, the machines and the
// event log handed over), the new one takes over, and the route moves to it. A new binary that cannot start never
// interrupts anything; one that fails while taking over is replaced by the binary that ran before.
//
// The edge itself is never updated by the hub: it changes only when the service restarts (a deploy whose edge
// protocol is newer, a changed unit). Everything else — the hub's state, its database, its TLS certificate and pin —
// stays the slot's: the edge relays TCP and says whom (a PROXY protocol v2 header on every relayed connection).
package hubedge

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"
)

// Proto is the edge protocol this build speaks: what slots and `hub switch` say in hello / status. A slot speaks
// every protocol up to its own; an edge older than a binary's Proto is restarted by the deploy instead of switched.
const Proto = 1

// CutoverProto versions the controlled activation contract independently of ordinary slot handover.
// Version 2 fences rollback before stopping the candidate and keeps a committed slot serving through timeout.
const CutoverProto = 2

// ControlledActivateWait includes the stopped PostgreSQL backup and the candidate's startup.
const ControlledActivateWait = 10 * time.Minute

// ErrUpdateCommitted reports that the requested update crossed its commit fence and cannot be rolled back.
var ErrUpdateCommitted = errors.New("the controlled update has committed")

// Message types between the edge and a slot (one JSON object per line, over two pipes the edge gives the slot), and
// between `personad hub switch` and the edge (over the control socket).
const (
	// slot -> edge
	MsgRegister  = "register"  // external slot registers over the control socket (Slot, Standby, Version, Build, PID)
	MsgHello     = "hello"     // first thing: Proto, Version, Build, PID
	MsgStandby   = "standby"   // a standby slot checked itself (config, database) and waits for activate
	MsgReady     = "ready"     // listening on its sockets: the route may move to it
	MsgFailed    = "failed"    // could not start (Reason); it exits
	MsgSwitch    = "switch"    // the active slot asks to be replaced by Binary (Kind update or rollback)
	MsgConfirmed = "confirmed" // the update this slot is the result of is confirmed (selfupdate.go confirm)

	// edge -> slot
	MsgRegistered   = "registered"    // reply to register: Proto, Slot, Standby, Sockets, OK, Reason
	MsgActivate     = "activate"      // a standby slot starts serving (its database migrations, the machines…)
	MsgRelease      = "release"       // stop now, the way a planned stop does; the process exits
	MsgSwitchFailed = "switch_failed" // the binary asked for did not come up (Reason): this slot stays active

	// hub switch <-> edge
	MsgStatus   = "status"   // request; the reply carries Proto, Version, Build, Binary, PID, Slot
	MsgHold     = "hold"     // hold new connections and mark the active slot released before stopping it externally
	MsgUnhold   = "unhold"   // resume routing to the active slot if an external switch aborts before stop
	MsgProgress = "progress" // a switch's phase (Phase), while it runs
	MsgDone     = "done"     // a switch's end: OK, or Reason
)

// Kinds of switch.
const (
	KindUpdate   = "update"   // the hub's self-update: confirmed by the new slot, else rolled back (Expect is its build)
	KindRollback = "rollback" // back to the binary that ran before (the files are already restored)
	KindDeploy   = "deploy"   // a binary put in place by hand or by deploy.sh (hub switch)
)

// Msg is every message; T says which, the rest is what that one carries.
type Msg struct {
	T             string            `json:"t"`
	Proto         int               `json:"proto,omitempty"`
	Version       string            `json:"version,omitempty"`
	Build         int64             `json:"build,omitempty"`
	PID           int               `json:"pid,omitempty"`
	Slot          string            `json:"slot,omitempty"`
	TargetSlot    string            `json:"target_slot,omitempty"`
	Standby       bool              `json:"standby,omitempty"`
	Sockets       map[string]string `json:"sockets,omitempty"`
	StandbySlots  map[string]string `json:"standby_slots,omitempty"`
	ExternalSlots bool              `json:"external_slots,omitempty"`
	Held          bool              `json:"held,omitempty"`
	Binary        string            `json:"binary,omitempty"`
	Prev          string            `json:"prev,omitempty"` // the binary to go back to when Binary fails while taking over
	Kind          string            `json:"kind,omitempty"`
	Expect        int64             `json:"expect,omitempty"` // the build Binary must say it is (0: any)
	Phase         string            `json:"phase,omitempty"`
	Edge          string            `json:"edge,omitempty"`          // status: the edge's own version (Version and Build are the serving slot's)
	RecoveryGate  bool              `json:"recovery_gate,omitempty"` // status: the resident Edge enforces the install journal
	Controlled    bool              `json:"controlled,omitempty"`    // activation includes a stopped database backup
	CutoverProto  int               `json:"cutover_proto,omitempty"` // status: controlled activation contract, zero for older Edges
	OK            bool              `json:"ok,omitempty"`
	Reason        string            `json:"reason,omitempty"`
}

// lineWriter writes messages whole, one per line, from any goroutine.
type lineWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lineWriter) send(m Msg) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err = l.w.Write(append(b, '\n'))
	return err
}

// readMsgs sends each line r carries to out until r ends, then closes out. A line that is not a message is skipped.
func readMsgs(r io.Reader, out chan<- Msg) {
	defer close(out)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		var m Msg
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.T != "" {
			out <- m
		}
	}
}
