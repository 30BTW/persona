package clientoptest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func rpcCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// LimitedRPCPair configures server.Limits before Serve starts so -race stays clean.
func LimitedRPCPair(t *testing.T, limits rpc.Limits, handler rpc.Handler) (*rpc.Peer, *rpc.Peer) {
	t.Helper()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	client := rpc.New("h", c2sW)
	server := rpc.New("n", s2cW)
	server.Limits = limits
	server.OnRequest = handler
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { _ = client.Serve(ctx, s2cR) })
	wg.Go(func() { _ = server.Serve(ctx, c2sR) })
	t.Cleanup(func() {
		cancel()
		client.Close(rpc.ErrClosed)
		server.Close(rpc.ErrClosed)
		_ = c2sR.Close()
		_ = c2sW.Close()
		_ = s2cR.Close()
		_ = s2cW.Close()
		wg.Wait()
	})
	return client, server
}

// CheckSendOnceNodeRestarting verifies bare node_restarting releases the Hub claim while
// written or unknown evidence retains priority and blocks duplicate retries.
func CheckSendOnceNodeRestarting(t *testing.T, makeSend func(*testing.T, rpc.Handler) func(map[string]any) error) {
	t.Helper()
	t.Run("bare node_restarting releases key for same-key retry", func(t *testing.T) {
		var calls atomic.Int32
		send := makeSend(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			if calls.Add(1) == 1 {
				return nil, &rpc.Error{Code: "node_restarting", Message: "node_restarting"}
			}
			return map[string]any{"ok": true}, nil
		})
		params := map[string]any{"session_id": "s1", "client_msg_id": "restart-bare-1", "text": "nudge"}
		if err := send(params); rpcCode(err) != "node_restarting" {
			t.Fatalf("first send = %v, want node_restarting", err)
		}
		if err := send(params); err != nil {
			t.Fatalf("same-key retry after bare node_restarting failed: %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("node calls = %d, want 2", calls.Load())
		}
	})
	for _, tc := range []struct{ name, data string }{
		{"unknown", `{"delivered":"unknown"}`},
		{"written_ok", `{"ok":true}`},
	} {
		t.Run("node_restarting with "+tc.name+" stays unknown", func(t *testing.T) {
			var calls atomic.Int32
			send := makeSend(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
				calls.Add(1)
				return nil, &rpc.Error{Code: "node_restarting", Message: "node_restarting", Data: json.RawMessage(tc.data)}
			})
			params := map[string]any{"session_id": "s1", "client_msg_id": "restart-" + tc.name, "text": "nudge"}
			if err := send(params); rpcCode(err) != "node_restarting" {
				t.Fatalf("first send = %v, want node_restarting", err)
			}
			if err := send(params); rpcCode(err) != assistantwire.CodeChannelSendInDoubt {
				t.Fatalf("retry = %v, want %s", err, assistantwire.CodeChannelSendInDoubt)
			}
			if calls.Load() != 1 {
				t.Fatalf("node calls = %d, want 1", calls.Load())
			}
		})
	}
}

// CheckSendOnceRPCLimitsEnforce verifies inbound concurrency rejection releases the Hub key
// while post-execution oversized replies remain unknown and refuse retries.
func CheckSendOnceRPCLimitsEnforce(t *testing.T, makeSend func(*testing.T, rpc.Limits, rpc.Handler) (*rpc.Peer, func(map[string]any) error)) {
	t.Helper()
	t.Run("inbound concurrency limit releases key for retry", func(t *testing.T) {
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		var sends atomic.Int32
		client, send := makeSend(t, rpc.Limits{ConcurrentRequests: 1, ControlReserve: 1, Mode: rpc.LimitsEnforce},
			func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				if method == "hold" {
					entered <- struct{}{}
					<-release
					return map[string]bool{"ok": true}, nil
				}
				sends.Add(1)
				return map[string]bool{"ok": true}, nil
			})
		holdDone := make(chan error, 1)
		go func() { holdDone <- client.Call(t.Context(), "hold", nil, nil) }()
		<-entered

		params := map[string]any{"session_id": "s1", "client_msg_id": "rpc-conc-1", "text": "nudge"}
		if err := send(params); rpcCode(err) != rpc.CodeLimitExceeded || !errors.Is(err, rpc.ErrNotSent) {
			t.Fatalf("inbound limit reject = %v, want %s + ErrNotSent", err, rpc.CodeLimitExceeded)
		}
		if sends.Load() != 0 {
			t.Fatalf("handler ran %d times on inbound reject, want 0", sends.Load())
		}
		close(release)
		if err := <-holdDone; err != nil {
			t.Fatalf("hold call failed: %v", err)
		}
		if err := send(params); err != nil {
			t.Fatalf("same-key retry after inbound concurrency reject failed: %v", err)
		}
		if sends.Load() != 1 {
			t.Fatalf("handler ran %d times after retry, want 1", sends.Load())
		}
	})
	t.Run("post-execution oversized reply stays unknown", func(t *testing.T) {
		var sends atomic.Int32
		_, send := makeSend(t, rpc.Limits{FrameBytes: 256, Mode: rpc.LimitsEnforce},
			func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
				sends.Add(1)
				return map[string]string{"pad": strings.Repeat("z", 512)}, nil
			})
		params := map[string]any{"session_id": "s1", "client_msg_id": "rpc-reply-1", "text": "nudge"}
		if err := send(params); rpcCode(err) != rpc.CodeLimitExceeded || errors.Is(err, rpc.ErrNotSent) {
			t.Fatalf("oversized reply = %v, want %s without ErrNotSent", err, rpc.CodeLimitExceeded)
		}
		if err := send(params); rpcCode(err) != assistantwire.CodeChannelSendInDoubt {
			t.Fatalf("retry after oversized reply = %v, want %s", err, assistantwire.CodeChannelSendInDoubt)
		}
		if sends.Load() != 1 {
			t.Fatalf("handler ran %d times, want 1", sends.Load())
		}
	})
}

// CheckSendOnceManagerDeletionFault verifies a real Manager's pre-device deletion lookup error,
// second-hop logical conversation read/lease errors, and post-device failures against Hub sendOnce.
func CheckSendOnceManagerDeletionFault(t *testing.T, send func(map[string]any) error,
	failPre, failPost, dispatched *atomic.Bool, logical *LogicalFault, failDeviceOnce *atomic.Bool, calls *atomic.Int32) {
	t.Helper()
	failPre.Store(true)
	params1 := map[string]any{"session_id": "s1", "client_msg_id": "mgr-pre-err-1", "text": "nudge"}
	if err := send(params1); err == nil || !errors.Is(err, rpc.ErrNotSent) {
		t.Fatalf("pre-device manager DB error = %v, want ErrNotSent", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("device calls on pre-device DB error = %d, want 0", calls.Load())
	}
	if err := send(params1); err != nil {
		t.Fatalf("same-key retry after manager DB recovery failed: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("device calls after recovery = %d, want 1", calls.Load())
	}

	dispatched.Store(false)
	failPost.Store(true)
	params2 := map[string]any{"session_id": "s1", "client_msg_id": "mgr-post-err-1", "text": "nudge"}
	if err := send(params2); err == nil || errors.Is(err, rpc.ErrNotSent) {
		t.Fatalf("post-device manager DB error = %v, want non-NotSent error", err)
	}
	if err := send(params2); rpcCode(err) != assistantwire.CodeChannelSendInDoubt {
		t.Fatalf("same-key retry after post-device error = %v, want %s", err, assistantwire.CodeChannelSendInDoubt)
	}
	if calls.Load() != 2 {
		t.Fatalf("device calls after post-device error = %d, want 2", calls.Load())
	}

	// Second-hop logical conversation read error before any device call must release the Hub key (0->1 recovery).
	before := calls.Load()
	logical.FailRead.Store(true)
	params3 := map[string]any{"session_id": "s1", "client_msg_id": "mgr-logical-read-1", "text": "nudge"}
	if err := send(params3); err == nil || !errors.Is(err, rpc.ErrNotSent) {
		t.Fatalf("second-hop logical read error = %v, want ErrNotSent", err)
	}
	if calls.Load() != before {
		t.Fatalf("device calls on logical read error = %d, want %d", calls.Load(), before)
	}
	if err := send(params3); err != nil {
		t.Fatalf("same-key retry after logical read recovery failed: %v", err)
	}
	if calls.Load() != before+1 {
		t.Fatalf("device calls after logical read recovery = %d, want %d", calls.Load(), before+1)
	}

	// Second-hop pre-dispatch lease DB read error must also release the key, while post-dispatch failure stays unknown.
	logical.SetConv(&db.LogicalConversation{
		MachineID: "box", SessionID: "s1", Epoch: 1,
		Segments: []logwire.Segment{{ID: "seg1", MachineID: "box", SessionID: "phys-1", Ordinal: 1, State: "active"}},
	})
	defer logical.SetConv(nil)
	before = calls.Load()
	logical.FailLease.Store(true)
	params4 := map[string]any{"session_id": "s1", "client_msg_id": "mgr-logical-lease-1", "text": "nudge"}
	if err := send(params4); err == nil || !errors.Is(err, rpc.ErrNotSent) {
		t.Fatalf("pre-dispatch logical lease error = %v, want ErrNotSent", err)
	}
	if calls.Load() != before {
		t.Fatalf("device calls on logical lease error = %d, want %d", calls.Load(), before)
	}
	if err := send(params4); err != nil {
		t.Fatalf("same-key retry after logical lease recovery failed: %v", err)
	}
	if calls.Load() != before+1 {
		t.Fatalf("device calls after logical lease recovery = %d, want %d", calls.Load(), before+1)
	}

	before = calls.Load()
	failDeviceOnce.Store(true)
	params5 := map[string]any{"session_id": "s1", "client_msg_id": "mgr-logical-post-1", "text": "nudge"}
	if err := send(params5); err == nil || errors.Is(err, rpc.ErrNotSent) {
		t.Fatalf("post-dispatch logical error = %v, want non-NotSent error", err)
	}
	if err := send(params5); rpcCode(err) != assistantwire.CodeChannelSendInDoubt {
		t.Fatalf("same-key retry after post-dispatch logical error = %v, want %s", err, assistantwire.CodeChannelSendInDoubt)
	}
	if calls.Load() != before+1 {
		t.Fatalf("device calls after post-dispatch logical error = %d, want %d", calls.Load(), before+1)
	}

	// P1-1: Lease expires before physical admission (zero device calls, no side effects) -> not_dispatched + 0->1 recovery.
	before = calls.Load()
	logical.ExpireLeaseOnce.Store(true)
	params6 := map[string]any{"session_id": "s1", "client_msg_id": "mgr-logical-admit-lost-1", "text": "nudge"}
	if err := send(params6); err == nil || !errors.Is(err, rpc.ErrNotSent) {
		t.Fatalf("pre-admit expired lease error = %v, want ErrNotSent", err)
	}
	if calls.Load() != before {
		t.Fatalf("device calls on pre-admit expired lease = %d, want %d", calls.Load(), before)
	}
	if err := send(params6); err != nil {
		t.Fatalf("same-key retry after pre-admit expired lease failed: %v", err)
	}
	if calls.Load() != before+1 {
		t.Fatalf("device calls after pre-admit lease recovery = %d, want %d", calls.Load(), before+1)
	}

	// P1-2: Zero-turn recovery persists a durable switch, then lease acquisition fails -> must stay unknown (not not_dispatched).
	logical.SetConv(&db.LogicalConversation{
		MachineID: "box", SessionID: "s1", Epoch: 2,
		Segments: []logwire.Segment{
			{ID: "seg1", MachineID: "box", SessionID: "phys-0", Ordinal: 1, State: "retired"},
			{ID: "seg2", MachineID: "box", SessionID: "phys-vanished", Ordinal: 2, State: "active", Engine: "claude", Launcher: "claude"},
		},
	})
	before = calls.Load()
	swBefore := logical.SwitchWrites.Load()
	logical.FailLease.Store(true)
	params7 := map[string]any{"session_id": "s1", "client_msg_id": "mgr-logical-zero-turn-1", "text": "nudge"}
	if err := send(params7); err == nil || errors.Is(err, rpc.ErrNotSent) {
		t.Fatalf("lease failure after zero-turn switch write = %v, want non-NotSent unknown error", err)
	}
	if logical.SwitchWrites.Load() != swBefore+1 {
		t.Fatalf("expected 1 durable zero-turn switch write, got %d", logical.SwitchWrites.Load()-swBefore)
	}
	if calls.Load() != before {
		t.Fatalf("device send calls after zero-turn switch + lease failure = %d, want %d", calls.Load(), before)
	}
	if err := send(params7); rpcCode(err) != assistantwire.CodeChannelSendInDoubt {
		t.Fatalf("same-key retry after zero-turn switch side effect = %v, want %s", err, assistantwire.CodeChannelSendInDoubt)
	}
	if calls.Load() != before {
		t.Fatalf("device send calls after blocked retry = %d, want %d", calls.Load(), before)
	}

	// Round-14 P1-1: After assistant.segment.restore succeeds, node disconnect (machine_offline or node_reconnecting)
	// before the subsequent send must keep delivered:unknown priority so Hub never rebuilds NotSent or re-runs restore.
	logical.SetConv(&db.LogicalConversation{
		MachineID: "box", SessionID: "s1", Epoch: 2,
		Segments: []logwire.Segment{{ID: "seg1", MachineID: "box", SessionID: "phys-1", Ordinal: 1, State: "active"}},
	})
	for _, code := range []string{devicewire.CodeMachineOffline, devicewire.CodeNodeReconnecting} {
		restoresBefore := logical.RestoreCalls.Load()
		sendsBefore := calls.Load()
		logical.SetNextDeviceCode(code)
		params := map[string]any{"session_id": "s1", "client_msg_id": "mgr-restore-drop-" + code, "text": "nudge"}
		if err := send(params); err == nil || errors.Is(err, rpc.ErrNotSent) {
			t.Fatalf("disconnect (%s) after segment restore = %v, want non-NotSent unknown error", code, err)
		}
		if logical.RestoreCalls.Load() != restoresBefore+1 {
			t.Fatalf("disconnect (%s): restore calls = %d, want 1", code, logical.RestoreCalls.Load()-restoresBefore)
		}
		if calls.Load() != sendsBefore+1 {
			t.Fatalf("disconnect (%s): send attempts = %d, want 1", code, calls.Load()-sendsBefore)
		}
		if err := send(params); rpcCode(err) != assistantwire.CodeChannelSendInDoubt {
			t.Fatalf("same-key retry after restore+%s = %v, want %s", code, err, assistantwire.CodeChannelSendInDoubt)
		}
		if logical.RestoreCalls.Load() != restoresBefore+1 {
			t.Fatalf("same-key retry after restore+%s re-ran restore: got %d, want 1", code, logical.RestoreCalls.Load()-restoresBefore)
		}
	}
}

// LogicalFault implements ports.LogicalConversationStore with controllable pre-dispatch read/lease faults.
type LogicalFault struct {
	mu              sync.Mutex
	conv            *db.LogicalConversation
	nextDeviceCode  string
	FailRead        atomic.Bool
	FailLease       atomic.Bool
	ExpireLeaseOnce atomic.Bool
	SwitchWrites    atomic.Int32
	RestoreCalls    atomic.Int32
}

func (f *LogicalFault) SetNextDeviceCode(code string) {
	f.mu.Lock()
	f.nextDeviceCode = code
	f.mu.Unlock()
}

func (f *LogicalFault) takeNextDeviceCode() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	code := f.nextDeviceCode
	f.nextDeviceCode = ""
	return code
}

// HandleManagerDeviceCall handles simulated manager-to-device calls for CheckSendOnceManagerDeletionFault.
func HandleManagerDeviceCall(params json.RawMessage, calls *atomic.Int32, failOnce *atomic.Bool, logical *LogicalFault, onCall func()) (any, bool, error) {
	var nc struct {
		Method string `json:"method"`
	}
	if json.Unmarshal(params, &nc) == nil {
		if nc.Method == "assistant.segment.restore" {
			if logical != nil {
				logical.RestoreCalls.Add(1)
			}
			return json.RawMessage(`{"ok":true}`), true, nil
		}
		if raw, ok := HandleManagerNodeCall(nc.Method); ok {
			return raw, true, nil
		}
	}
	calls.Add(1)
	onCall()
	if logical != nil {
		if code := logical.takeNextDeviceCode(); code != "" {
			return nil, true, &rpc.Error{Code: code, Message: code}
		}
	}
	if failOnce.CompareAndSwap(true, false) {
		return nil, true, errors.New("ambiguous transport failure after dispatch")
	}
	return json.RawMessage(`{"ok":true}`), true, nil
}

// HandleManagerNodeCall answers read-only probe methods used during zero-turn recovery switch tests.
func HandleManagerNodeCall(method string) (json.RawMessage, bool) {
	switch method {
	case "assistant.segment.check":
		return json.RawMessage(`{"registered":true,"engine":"claude","prepare":true}`), true
	case "sessions.list":
		return json.RawMessage(`{"sessions":[]}`), true
	}
	return nil, false
}

func (f *LogicalFault) SetConv(c *db.LogicalConversation) {
	f.mu.Lock()
	f.conv = c
	f.mu.Unlock()
}

func (f *LogicalFault) LogicalConversation(_ context.Context, machine, sid string) (*db.LogicalConversation, error) {
	if f.FailRead.CompareAndSwap(true, false) {
		return nil, errors.New("transient logical conversation read error")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conv != nil && f.conv.MachineID == machine && f.conv.SessionID == sid {
		cp := *f.conv
		return &cp, nil
	}
	return nil, nil
}
func (*LogicalFault) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	return nil, nil
}
func (*LogicalFault) AdoptConversationAliases(context.Context, string, string, string, string, string, string, []string) error {
	return nil
}
func (f *LogicalFault) AcquireConversationLease(_ context.Context, req db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	if f.FailLease.CompareAndSwap(true, false) {
		return nil, nil, errors.New("transient logical lease read error")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conv == nil {
		return nil, nil, db.ErrConversationEpoch
	}
	cp := *f.conv
	exp := time.Now().Add(time.Minute)
	if f.ExpireLeaseOnce.CompareAndSwap(true, false) {
		exp = time.Now().Add(-time.Second)
	}
	return &db.ConversationLease{
		ID: "lease-1", Token: "tok-1", Machine: req.Machine, Session: req.Session,
		Segment: "seg1", Epoch: cp.Epoch, Kind: req.Kind, ExpiresAt: exp,
	}, &cp, nil
}
func (*LogicalFault) RenewConversationLease(context.Context, *db.ConversationLease, time.Duration) (time.Time, error) {
	return time.Now().Add(time.Minute), nil
}
func (*LogicalFault) ReleaseConversationLease(context.Context, *db.ConversationLease) error {
	return nil
}
func (f *LogicalFault) CheckConversationEpoch(_ context.Context, _, _ string, _ int64) (*db.LogicalConversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conv, nil
}
func (f *LogicalFault) BeginConversationSwitch(_ context.Context, _, _ string, sw db.ConversationSwitch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conv != nil {
		cp := sw
		f.conv.Switch = &cp
	}
	f.SwitchWrites.Add(1)
	return nil
}
func (*LogicalFault) ConversationSegmentDispatched(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (*LogicalFault) MarkConversationSegmentDispatched(context.Context, string, string, string) error {
	return nil
}
func (*LogicalFault) ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error) {
	return nil, nil
}
func (*LogicalFault) PutConversationPage(context.Context, db.ConversationPage) error { return nil }
func (*LogicalFault) ConversationItems(context.Context, string, string, string, int, int, int, bool) ([]logwire.Item, error) {
	return nil, nil
}
func (*LogicalFault) ConversationItem(context.Context, string, string, string, string) (*logwire.Item, error) {
	return nil, nil
}
func (*LogicalFault) PutConversationSummary(context.Context, string, string, string, int64, string) error {
	return nil
}
func (*LogicalFault) ConversationHistoryStats(context.Context) (db.ConversationHistoryStats, error) {
	return db.ConversationHistoryStats{}, nil
}
func (*LogicalFault) PrepareConversationSegment(context.Context, string, string, string, logwire.Segment, db.SegmentRoute, int) error {
	return nil
}
func (*LogicalFault) ActivateConversationSegment(context.Context, string, string, string, int64) error {
	return nil
}
func (*LogicalFault) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return nil, nil
}
func (*LogicalFault) ObserveConversationSource(context.Context, string, string, string) error {
	return nil
}
func (*LogicalFault) ObserveConversationRevision(context.Context, string, string, int64) error {
	return nil
}
func (*LogicalFault) ConversationSegmentClosed(context.Context, string) error { return nil }
func (*LogicalFault) EnqueueConversationInput(context.Context, string, string, string, int64, json.RawMessage) error {
	return nil
}
func (*LogicalFault) ConversationInputReceipt(context.Context, string, string, string, json.RawMessage) (string, error) {
	return "", nil
}
func (*LogicalFault) ClaimConversationInput(context.Context, string, string, int64) (*db.ConversationInput, error) {
	return nil, nil
}
func (*LogicalFault) ResolveConversationInput(context.Context, string, string, string, string) error {
	return nil
}

// DeletionFault injects one pre-dispatch and one post-dispatch conversation deletion read error.
type DeletionFault struct {
	FailPre, FailPost, Dispatched atomic.Bool
}

func (f *DeletionFault) Check() error {
	if f.FailPre.CompareAndSwap(true, false) {
		return errors.New("transient manager deletion lookup error")
	}
	if f.Dispatched.Load() && f.FailPost.CompareAndSwap(true, false) {
		return errors.New("post-dispatch manager deletion recheck error")
	}
	return nil
}

func (*DeletionFault) PutConversationDeletion(context.Context, string, string, json.RawMessage) error {
	return errors.New("unexpected deletion write")
}
func (*DeletionFault) ConversationDeletedID(context.Context, string) (bool, error) { return false, nil }
func (f *DeletionFault) ConversationDeletion(context.Context, string, string) (json.RawMessage, bool, error) {
	return nil, false, f.Check()
}
