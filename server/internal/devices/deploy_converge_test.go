package devices

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

func attachReplacementPeer(t *testing.T, m *Machine, handle rpc.Handler) *rpc.Peer {
	t.Helper()
	toNode, nodeIn := io.Pipe()
	toHub, hubIn := io.Pipe()
	hubPeer := rpc.New("hub-replacement", nodeIn)
	nodePeer := rpc.New("node-replacement", hubIn)
	hubPeer.OnEvent = m.onEvent
	nodePeer.OnRequest = handle
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = toNode.Close()
		_ = toHub.Close()
		_ = nodeIn.Close()
		_ = hubIn.Close()
	})
	go hubPeer.Serve(ctx, toHub)
	go nodePeer.Serve(ctx, toNode)
	return hubPeer
}

func TestSessionHostReconnectConvergesStaleOlderTargetFailedRecord(t *testing.T) {
	t.Run("out-of-band upgrade to newer hub version clears stale failed session_host record and deploy source", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		h.cfg.HubVersion = "v2-current"
		n.target = "v2-current"

		staleErr := "failed to prepare Persona update: " + nodeupdate.AlreadyRunsTargetMessage
		if err := m.saveDeployRecord(ctx, nodeDeployRecord{
			Target:             "v1-older",
			Source:             "release",
			State:              "failed",
			Error:              staleErr,
			Auto:               true,
			From:               "v0-initial",
			SessionHost:        true,
			PreviousInstance:   "inst-v0",
			PreviousGeneration: 1,
			ExpectedGeneration: 2,
			At:                 time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}

		makeSessionHostNode(m, "inst-v2", 0)
		m.mu.Lock()
		m.info.Version = "v2-current"
		m.info.Handover = nil // Local/out-of-band hot-standby restart without a hub RPC deploy transaction.
		m.deployErr = staleErr
		m.deploySource = "release"
		m.deployVersion = "v1-older"
		info, peer := m.info, m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)

		n.mu.Lock()
		confirms := n.confirms
		n.mu.Unlock()
		if confirms != 1 {
			t.Fatalf("confirms = %d, want 1", confirms)
		}

		var saved nodeDeployRecord
		found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
		if err != nil || !found || saved.State != "succeeded" || saved.Target != "v2-current" || saved.Error != "" || saved.Source != "" {
			t.Fatalf("saved record = %+v (found=%v err=%v), want succeeded for v2-current with empty error/source", saved, found, err)
		}
		if snap := m.snapshot(); snap.DeployError != "" || snap.DeploySource != "" {
			t.Fatalf("snapshot DeployError=%q DeploySource=%q, want both empty", snap.DeployError, snap.DeploySource)
		}
		m.mu.Lock()
		if m.deploySource != "" || m.deployVersion != "" {
			m.mu.Unlock()
			t.Fatalf("stale in-memory deploySource=%q deployVersion=%q not cleared", m.deploySource, m.deployVersion)
		}
		m.mu.Unlock()

		// Offline/online and simulated hub restart must never resurface the cleared error.
		m.mu.Lock()
		m.online = false
		m.mu.Unlock()
		if snap := m.snapshot(); snap.DeployError != "" {
			t.Fatalf("stale DeployError resurfaced while offline: %q", snap.DeployError)
		}
		restarted := newMachine(h, m.cfg)
		restarted.online = true
		restarted.peer = peer
		restarted.info = info
		restarted.nodeUpdateConnected(ctx, peer, info)
		if snap := restarted.snapshot(); snap.DeployError != "" {
			t.Fatalf("stale DeployError resurfaced after hub restart: %q", snap.DeployError)
		}
	})

	t.Run("stale failed record from old development target clears once hub moves on", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		h.cfg.HubVersion = "v2-current"
		n.target = "v2-current"

		if err := m.saveDeployRecord(ctx, nodeDeployRecord{
			Development:      &devicewire.DevelopmentTarget{Version: "v1-dev", Build: 1, Commit: "oldcommit"},
			Target:           "v1-dev",
			State:            "failed",
			Error:            "old dev failure",
			SessionHost:      true,
			PreviousInstance: "inst-v0",
			At:               time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}

		makeSessionHostNode(m, "inst-v2", 0)
		m.mu.Lock()
		m.info.Version = "v2-current"
		info, peer := m.info, m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)

		n.mu.Lock()
		confirms := n.confirms
		n.mu.Unlock()
		if confirms != 1 {
			t.Fatalf("confirms = %d, want 1", confirms)
		}
		var saved nodeDeployRecord
		found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
		if err != nil || !found || saved.State != "succeeded" || saved.Target != "v2-current" || saved.Error != "" {
			t.Fatalf("saved record = %+v (found=%v err=%v), want succeeded for v2-current", saved, found, err)
		}
		if snap := m.snapshot(); snap.DeployError != "" {
			t.Fatalf("snapshot DeployError = %q, want empty", snap.DeployError)
		}
	})

	t.Run("fallback target on old build never erases current hub version failure", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		h.cfg.HubVersion = "v2-current"
		n.target = "v1-fallback"

		// Remember a fallback package resolving to v1-fallback while HubVersion is v2-current.
		info := proto.NodeInfo{
			OS:           "linux",
			Arch:         "amd64",
			Version:      "v1-fallback",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost},
			Instance:     &proto.NodeInstance{ID: "inst-new", PID: 202, StartedAt: time.Now().UTC()},
		}
		k := h.infoKey(info)
		h.packages.mu.Lock()
		if h.packages.results == nil {
			h.packages.results = map[packageKey]packageResult{}
		}
		h.packages.results[k] = packageResult{
			pkg: nodePackage{Version: "v1-fallback", Fallback: true},
			at:  time.Now(),
		}
		h.packages.mu.Unlock()

		realErr := "v2-current install failed"
		if err := m.saveDeployRecord(ctx, nodeDeployRecord{
			Target:                  "v2-current",
			State:                   "failed",
			Error:                   realErr,
			SessionHost:             true,
			PreviousInstance:        "inst-old",
			BootstrapSizeCliff:      true,
			BootstrapSizeCliffLimit: nodeupdate.LegacyMaxSize,
			At:                      time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}

		m.mu.Lock()
		m.info = info
		peer := m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)

		n.mu.Lock()
		confirms := n.confirms
		n.mu.Unlock()
		if confirms != 0 {
			t.Fatalf("confirms = %d on fallback build while current hub target failed, want 0", confirms)
		}
		var saved nodeDeployRecord
		if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "failed" || saved.Target != "v2-current" || !saved.BootstrapSizeCliff {
			t.Fatalf("saved = %+v, want current hub failure and size-cliff preserved", saved)
		}
		if snap := m.snapshot(); snap.DeployError != realErr {
			t.Fatalf("snapshot DeployError = %q, want %q", snap.DeployError, realErr)
		}
	})

	t.Run("unreplaced previous instance does not clear stale failed record", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		h.cfg.HubVersion = "v2-current"
		n.target = "v2-current"

		staleErr := "previous failure on inst-old"
		if err := m.saveDeployRecord(ctx, nodeDeployRecord{
			Target:           "v1-older",
			State:            "failed",
			Error:            staleErr,
			SessionHost:      true,
			PreviousInstance: "inst-old",
			At:               time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}

		makeSessionHostNode(m, "inst-old", 0)
		m.mu.Lock()
		m.info.Version = "v2-current"
		info, peer := m.info, m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)

		n.mu.Lock()
		confirms := n.confirms
		n.mu.Unlock()
		if confirms != 0 {
			t.Fatalf("confirms = %d on unreplaced instance, want 0", confirms)
		}
		var saved nodeDeployRecord
		if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "failed" || saved.Error != staleErr {
			t.Fatalf("saved = %+v, want failed preserved", saved)
		}
		if snap := m.snapshot(); snap.DeployError != staleErr {
			t.Fatalf("snapshot DeployError = %q, want %q", snap.DeployError, staleErr)
		}
	})

	t.Run("broken or incomplete or transaction-bound session_host handover blocks stale failed cleanup", func(t *testing.T) {
		cases := []struct {
			name     string
			handover *sessionhost.Report
		}{
			{
				name: "rollback_failed",
				handover: &sessionhost.Report{
					Generation:  2,
					Before:      1,
					Reattached:  0,
					Missing:     []sessionhost.ConvID{"c1"},
					Outcome:     sessionhost.OutcomeRollbackFailed,
					FailedStage: sessionhost.StageRollback,
					Cause:       "lost session",
				},
			},
			{
				name: "committed_with_zero_generation_and_empty_digests",
				handover: &sessionhost.Report{
					Generation: 0,
					Outcome:    sessionhost.OutcomeCommitted,
				},
			},
			{
				name: "committed_with_explicit_update_id",
				handover: &sessionhost.Report{
					Update:       "tx-other-rpc",
					Generation:   2,
					Before:       1,
					Reattached:   1,
					DigestBefore: sampleHandoverDigest(2, "c1"),
					DigestAfter:  sampleHandoverDigest(2, "c1"),
					Outcome:      sessionhost.OutcomeCommitted,
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ctx := t.Context()
				h, m, n, _ := linkedDeployFixture(t, kindLink)
				store := newMemStore()
				h.opts.Store = store
				h.cfg.HubVersion = "v2-current"
				n.target = "v2-current"

				staleErr := "older failure"
				if err := m.saveDeployRecord(ctx, nodeDeployRecord{
					Target:           "v1-older",
					State:            "failed",
					Error:            staleErr,
					SessionHost:      true,
					PreviousInstance: "inst-old",
					At:               time.Now().UTC(),
				}); err != nil {
					t.Fatal(err)
				}

				makeSessionHostNode(m, "inst-v2", 0)
				m.mu.Lock()
				m.info.Version = "v2-current"
				m.info.Handover = tc.handover
				info, peer := m.info, m.peer
				m.mu.Unlock()

				m.nodeUpdateConnected(ctx, peer, info)

				n.mu.Lock()
				confirms := n.confirms
				n.mu.Unlock()
				if confirms != 0 {
					t.Fatalf("confirms = %d, want 0", confirms)
				}
				var saved nodeDeployRecord
				if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
					t.Fatal(err)
				}
				if saved.State != "failed" || saved.Error != staleErr {
					t.Fatalf("saved = %+v, want failed preserved", saved)
				}
				if snap := m.snapshot(); snap.DeployError != staleErr {
					t.Fatalf("snapshot DeployError = %q, want %q", snap.DeployError, staleErr)
				}
			})
		}
	})

	t.Run("prior HotUpdate record blocks capability downgrade or dropped runners on stale cleanup", func(t *testing.T) {
		zero := 0
		cases := []struct {
			name   string
			mutate func(*proto.NodeInfo)
		}{
			{
				name: "dropped_hot_and_session_host_capabilities",
				mutate: func(info *proto.NodeInfo) {
					info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance}
				},
			},
			{
				name: "dropped_runners_below_prior_record",
				mutate: func(info *proto.NodeInfo) {
					info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.NodeHotUpdate}
					info.RunnersBefore = &zero
					info.RunnersReattached = &zero
				},
			},
			{
				name: "session_host_replacement_omitting_runner_counters",
				mutate: func(info *proto.NodeInfo) {
					info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost}
					info.RunnersBefore = nil
					info.RunnersReattached = nil
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ctx := t.Context()
				h, m, n, _ := linkedDeployFixture(t, kindLink)
				store := newMemStore()
				h.opts.Store = store
				h.cfg.HubVersion = "v2-current"
				n.target = "v2-current"

				staleErr := "prior hot update failed"
				if err := m.saveDeployRecord(ctx, nodeDeployRecord{
					Target:           "v1-older",
					State:            "failed",
					Error:            staleErr,
					HotUpdate:        true,
					RunnersBefore:    2,
					PreviousInstance: "inst-old",
					At:               time.Now().UTC(),
				}); err != nil {
					t.Fatal(err)
				}

				m.mu.Lock()
				m.info.Version = "v2-current"
				m.info.Protocol = nodeproto.Version
				m.info.Instance = &proto.NodeInstance{ID: "inst-v2", PID: 202, StartedAt: time.Now().UTC()}
				tc.mutate(&m.info)
				info, peer := m.info, m.peer
				m.mu.Unlock()

				m.nodeUpdateConnected(ctx, peer, info)

				n.mu.Lock()
				confirms := n.confirms
				n.mu.Unlock()
				if confirms != 0 {
					t.Fatalf("confirms = %d, want 0", confirms)
				}
				var saved nodeDeployRecord
				if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
					t.Fatal(err)
				}
				if saved.State != "failed" || saved.Error != staleErr {
					t.Fatalf("saved = %+v, want failed preserved", saved)
				}
			})
		}
	})

	t.Run("NodeUpdate false cannot bypass matching target failed session_host verification", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		h.cfg.HubVersion = "v2-current"
		n.target = "v2-current"

		priorErr := "handover_verify_failed: prior mismatch"
		if err := m.saveDeployRecord(ctx, nodeDeployRecord{
			Target:             "v2-current",
			State:              "failed",
			Error:              priorErr,
			SessionHost:        true,
			PreviousInstance:   "inst-old",
			PreviousGeneration: 1,
			ExpectedGeneration: 2,
			At:                 time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}

		// Downgraded replacement with NodeUpdate=false and missing session_host_v1 must NOT clear failed record.
		m.mu.Lock()
		m.info.Version = "v2-current"
		m.info.NodeUpdate = false
		m.info.Protocol = nodeproto.Version
		m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeInstance}
		m.info.Instance = &proto.NodeInstance{ID: "inst-v2", PID: 202, StartedAt: time.Now().UTC()}
		info, peer := m.info, m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)

		n.mu.Lock()
		confirms := n.confirms
		n.mu.Unlock()
		if confirms != 0 {
			t.Fatalf("confirms = %d, want 0", confirms)
		}
		var saved nodeDeployRecord
		if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "failed" || saved.Error != priorErr {
			t.Fatalf("saved = %+v, want failed preserved when NodeUpdate=false", saved)
		}
		if snap := m.snapshot(); snap.DeployError != priorErr {
			t.Fatalf("snapshot DeployError = %q, want %q", snap.DeployError, priorErr)
		}
	})

	t.Run("matching current target failed session_host record still requires handover verification", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		h.cfg.HubVersion = "v2-current"
		n.target = "v2-current"

		priorErr := "handover_verify_failed: prior mismatch"
		if err := m.saveDeployRecord(ctx, nodeDeployRecord{
			Target:             "v2-current",
			State:              "failed",
			Error:              priorErr,
			SessionHost:        true,
			PreviousInstance:   "inst-old",
			PreviousGeneration: 1,
			ExpectedGeneration: 2,
			At:                 time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}

		makeSessionHostNode(m, "inst-v2", 0)
		m.mu.Lock()
		m.info.Version = "v2-current"
		m.info.Handover = nil
		info, peer := m.info, m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)

		n.mu.Lock()
		confirms := n.confirms
		n.mu.Unlock()
		if confirms != 0 {
			t.Fatalf("confirms = %d without verified handover for matching target, want 0", confirms)
		}
		var saved nodeDeployRecord
		if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "failed" || saved.Error != priorErr {
			t.Fatalf("saved = %+v, want failed preserved", saved)
		}
		if snap := m.snapshot(); snap.DeployError != priorErr {
			t.Fatalf("snapshot DeployError = %q, want %q", snap.DeployError, priorErr)
		}
	})

	t.Run("stale failed session_host record does not converge if replacement dropped session_host capability", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		h.cfg.HubVersion = "v2-current"
		n.target = "v2-current"

		staleErr := "older failure"
		if err := m.saveDeployRecord(ctx, nodeDeployRecord{
			Target:           "v1-older",
			State:            "failed",
			Error:            staleErr,
			SessionHost:      true,
			PreviousInstance: "inst-old",
			At:               time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}

		m.mu.Lock()
		m.info.Version = "v2-current"
		m.info.Protocol = nodeproto.Version
		m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance}
		m.info.Instance = &proto.NodeInstance{ID: "inst-v2", PID: 202, StartedAt: time.Now().UTC()}
		info, peer := m.info, m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)

		n.mu.Lock()
		confirms := n.confirms
		n.mu.Unlock()
		if confirms != 0 {
			t.Fatalf("confirms = %d after dropping session_host_v1, want 0", confirms)
		}
		var saved nodeDeployRecord
		if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "failed" || saved.Error != staleErr {
			t.Fatalf("saved = %+v, want failed preserved", saved)
		}
		if snap := m.snapshot(); snap.DeployError != staleErr {
			t.Fatalf("snapshot DeployError = %q, want %q", snap.DeployError, staleErr)
		}
	})

	t.Run("confirm refusal keeps stale failed record intact", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		h.cfg.HubVersion = "v2-current"
		n.target = "v2-current"

		orig := n.peer.OnRequest
		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.confirm" {
				return nil, errors.New("confirm refused")
			}
			return orig(c, method, params)
		}

		staleErr := "older failure"
		if err := m.saveDeployRecord(ctx, nodeDeployRecord{
			Target:           "v1-older",
			State:            "failed",
			Error:            staleErr,
			SessionHost:      true,
			PreviousInstance: "inst-old",
			At:               time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}

		makeSessionHostNode(m, "inst-v2", 0)
		m.mu.Lock()
		m.info.Version = "v2-current"
		info, peer := m.info, m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)

		var saved nodeDeployRecord
		if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "failed" || saved.Error != staleErr {
			t.Fatalf("saved = %+v, want failed preserved on confirm refusal", saved)
		}
		if snap := m.snapshot(); snap.DeployError != staleErr {
			t.Fatalf("snapshot DeployError = %q, want %q", snap.DeployError, staleErr)
		}
	})

	t.Run("concurrent Redeploy starting during late confirm is not clobbered", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		h.cfg.HubVersion = "v2-current"
		n.target = "v2-current"

		if err := m.saveDeployRecord(ctx, nodeDeployRecord{
			Target:           "v1-older",
			State:            "failed",
			Error:            "older failure",
			SessionHost:      true,
			PreviousInstance: "inst-old",
			At:               time.Now().UTC().Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}

		concurrentRec := nodeDeployRecord{
			Target:        "v2-current",
			TransactionID: "tx-concurrent-manual",
			State:         "queued",
			Phase:         "switching",
			SessionHost:   true,
			At:            time.Now().UTC(),
		}
		orig := n.peer.OnRequest
		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.confirm" {
				// Simulate a manual Redeploy starting concurrently while confirm is in flight.
				if err := store.PutSetting(ctx, m.deployRecordKey(), concurrentRec); err != nil {
					t.Errorf("seed concurrent record: %v", err)
				}
				m.mu.Lock()
				m.deploying = true
				m.deployPhase = "switching"
				m.mu.Unlock()
			}
			return orig(c, method, params)
		}

		makeSessionHostNode(m, "inst-v2", 0)
		m.mu.Lock()
		m.info.Version = "v2-current"
		info, peer := m.info, m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)

		var saved nodeDeployRecord
		if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "queued" || saved.TransactionID != "tx-concurrent-manual" {
			t.Fatalf("concurrent deploy record was overwritten: %+v", saved)
		}
	})
}

func TestQueuedSessionHostReconnectConvergesOutOfBandUpgrade(t *testing.T) {
	for _, autoUpdateNodes := range []bool{true, false} {
		name := "auto_update_on"
		if !autoUpdateNodes {
			name = "auto_update_off"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			h, m, n, _ := linkedDeployFixture(t, kindLink)
			store := newMemStore()
			h.opts.Store = store
			h.cfg.AutoUpdateNodes = autoUpdateNodes
			h.cfg.HubVersion = "v1-target"
			n.target = "v1-target"
			told := recordTold(h)

			if err := m.saveDeployRecord(ctx, nodeDeployRecord{
				Target:             "v1-target",
				State:              "queued",
				Phase:              "transferring",
				Auto:               true,
				From:               "v0-old",
				SessionHost:        true,
				PreviousInstance:   "inst-old",
				PreviousGeneration: 1,
				ExpectedGeneration: 2,
				At:                 time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}

			// Node upgraded out-of-band (local hot-standby): new instance, v1-target, nil handover report.
			makeSessionHostNode(m, "inst-new", 0)
			m.mu.Lock()
			m.info.Version = "v1-target"
			m.info.Handover = nil
			info, peer := m.info, m.peer
			m.mu.Unlock()

			m.nodeUpdateConnected(ctx, peer, info)

			var saved nodeDeployRecord
			found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
			if err != nil || !found || saved.State != "succeeded" || saved.Error != "" || saved.Phase != "" {
				t.Fatalf("saved = %+v (found=%v err=%v), want succeeded", saved, found, err)
			}
			if snap := m.snapshot(); snap.Deploying || snap.DeployError != "" {
				t.Fatalf("snapshot = %+v, want not deploying and no error", snap)
			}
			if len(told.list()) != 0 {
				t.Fatalf("unexpected failure notification: %v", told.list())
			}
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.begin != 0 || n.commits != 0 || n.confirms != 1 {
				t.Fatalf("begin=%d commits=%d confirms=%d, want 0/0/1", n.begin, n.commits, n.confirms)
			}
		})
	}
}

func TestPreCommitQueuedReconnectRejectsUnrelatedHandover(t *testing.T) {
	d2 := sampleHandoverDigest(2, "c1")
	unrelatedHandover := func() *sessionhost.Report {
		return &sessionhost.Report{
			Update:       "tx-other",
			Generation:   2,
			Before:       1,
			Reattached:   1,
			DigestBefore: d2,
			DigestAfter:  d2,
			Outcome:      sessionhost.OutcomeCommitted,
		}
	}

	for _, phase := range []string{"waiting_idle", "transferring"} {
		t.Run("pre_commit_auto_update_off/"+phase, func(t *testing.T) {
			ctx := t.Context()
			h, m, n, _ := linkedDeployFixture(t, kindLink)
			store := newMemStore()
			h.opts.Store = store
			h.cfg.AutoUpdateNodes = false
			h.cfg.HubVersion = "v2-current"
			n.target = "v2-current"

			if err := m.saveDeployRecord(ctx, nodeDeployRecord{
				Target:           "v2-current",
				State:            "queued",
				Phase:            phase,
				Auto:             true,
				From:             "v0-base",
				SessionHost:      true,
				PreviousInstance: "inst-old",
				At:               time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}

			makeSessionHostNode(m, "inst-new", 0)
			m.mu.Lock()
			m.info.Version = "v2-current"
			m.info.Handover = unrelatedHandover()
			info, peer := m.info, m.peer
			m.mu.Unlock()

			m.nodeUpdateConnected(ctx, peer, info)

			m.mu.Lock()
			run := m.deployRun
			m.mu.Unlock()
			if run != nil {
				_ = m.waitDeploy(ctx, run)
			}
			if run != nil || m.snapshot().Deploying {
				t.Fatalf("started deployment worker for pre-commit %s record with unrelated handover", phase)
			}
			var saved nodeDeployRecord
			found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
			if err != nil || !found || saved.State != "queued" || saved.Phase != phase {
				t.Fatalf("saved = %+v (found=%v err=%v), want queued in phase %s", saved, found, err, phase)
			}
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.begin != 0 || n.commits != 0 || n.confirms != 0 {
				t.Fatalf("begin=%d commits=%d confirms=%d, want 0/0/0", n.begin, n.commits, n.confirms)
			}
		})

		t.Run("pre_commit_auto_update_on/"+phase, func(t *testing.T) {
			ctx := t.Context()
			hubNodeBinary(t, "linux", "amd64", "new-build")
			h, m, n, _ := linkedDeployFixture(t, kindLink)
			store := newMemStore()
			h.opts.Store = store
			h.cfg.AutoUpdateNodes = true

			orig := n.peer.OnRequest
			n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
				if method == "node.update.begin" {
					n.mu.Lock()
					n.begin++
					n.mu.Unlock()
					return nil, errors.New(nodeupdate.AlreadyRunsTargetMessage)
				}
				return orig(c, method, params)
			}

			if err := m.saveDeployRecord(ctx, nodeDeployRecord{
				Target:           h.hubVersion(),
				State:            "queued",
				Phase:            phase,
				Auto:             true,
				From:             "old-build",
				SessionHost:      true,
				PreviousInstance: "inst-old",
				At:               time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}

			makeSessionHostNode(m, "inst-new", 0)
			m.mu.Lock()
			m.info.Version = h.hubVersion()
			m.info.Handover = unrelatedHandover()
			info, peer := m.info, m.peer
			m.mu.Unlock()

			m.nodeUpdateConnected(ctx, peer, info)

			var saved nodeDeployRecord
			eventually(t, 5*time.Second, "pre-commit update finishes without confirming unrelated handover", func() bool {
				found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
				return err == nil && found && saved.State != "queued" && !m.snapshot().Deploying
			})
			if saved.State != "failed" {
				t.Fatalf("saved = %+v, want failed (must not confirm unrelated handover)", saved)
			}
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.begin != 1 || n.commits != 0 || n.confirms != 0 {
				t.Fatalf("begin=%d commits=%d confirms=%d, want 1/0/0", n.begin, n.commits, n.confirms)
			}
		})

		t.Run("pre_commit_auto_update_on_no_binary_two_reconnects/"+phase, func(t *testing.T) {
			ctx := t.Context()
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("PERSONA_NODE_BINARIES", t.TempDir())
			isolateNodeBinaries(t)

			h, m, n, _ := linkedDeployFixture(t, kindLink)
			store := newMemStore()
			h.opts.Store = store
			h.cfg.AutoUpdateNodes = true

			if err := m.saveDeployRecord(ctx, nodeDeployRecord{
				Target:           h.hubVersion(),
				State:            "queued",
				Phase:            phase,
				Auto:             true,
				From:             "old-build",
				SessionHost:      true,
				PreviousInstance: "inst-old",
				At:               time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}

			makeSessionHostNode(m, "inst-new", 0)
			m.mu.Lock()
			m.info.Version = h.hubVersion()
			m.info.Handover = unrelatedHandover()
			info, peer := m.info, m.peer
			m.mu.Unlock()

			// Reconnect 1: pre-commit convergence rejects tx-other; fleet update fails on missing binary (no_binary).
			m.nodeUpdateConnected(ctx, peer, info)

			var saved nodeDeployRecord
			eventually(t, 5*time.Second, "pre-commit update transitions to failed on missing binary", func() bool {
				found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
				return err == nil && found && saved.State != "queued" && !m.snapshot().Deploying
			})
			if saved.State != "failed" || saved.TransactionID != "" || saved.Phase != "" {
				t.Fatalf("after first reconnect: saved = %+v, want failed with empty phase/tx", saved)
			}
			firstErr := saved.Error

			// Reconnect 2: same replacement process reconnects again carrying tx-other; failed late-confirm must still reject it.
			m.nodeUpdateConnected(ctx, peer, info)

			var afterSecond nodeDeployRecord
			found, err := store.Setting(ctx, m.deployRecordKey(), &afterSecond)
			if err != nil || !found || afterSecond.State != "failed" || afterSecond.Error != firstErr {
				t.Fatalf("after second reconnect: saved = %+v (found=%v err=%v), want failed with %q", afterSecond, found, err, firstErr)
			}
			if snap := m.snapshot(); snap.Deploying || snap.DeployError != firstErr {
				t.Fatalf("after second reconnect: snapshot = %+v, want DeployError=%q", snap, firstErr)
			}
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.begin != 0 || n.commits != 0 || n.confirms != 0 {
				t.Fatalf("begin=%d commits=%d confirms=%d, want 0/0/0 across both reconnects", n.begin, n.commits, n.confirms)
			}
		})
	}

	t.Run("post_commit_failed_timeout_preserves_tx_for_late_confirm_and_rejects_other_tx", func(t *testing.T) {
		origTimeout, origPoll := nodeUpdateConfirmTimeout, nodeUpdateConfirmPoll
		nodeUpdateConfirmTimeout = 40 * time.Millisecond
		nodeUpdateConfirmPoll = 5 * time.Millisecond
		t.Cleanup(func() {
			nodeUpdateConfirmTimeout, nodeUpdateConfirmPoll = origTimeout, origPoll
		})

		ctx := t.Context()
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		h.cfg.AutoUpdateNodes = false

		makeSessionHostNode(m, "inst-old", 0)
		m.mu.Lock()
		m.info.Version = "old-build"
		m.info.Handover = nil
		m.mu.Unlock()

		// Simulate node going offline right after commit so confirmation times out and persists a failed record.
		n.stayOld = true
		n.hotCommit = func() {
			m.mu.Lock()
			m.online = false
			m.mu.Unlock()
		}

		record := nodeDeployRecord{
			Target:           h.hubVersion(),
			State:            "queued",
			Phase:            "transferring",
			Auto:             true,
			From:             "old-build",
			SessionHost:      true,
			PreviousInstance: "inst-old",
			At:               time.Now().UTC(),
		}
		m.runRPCDeployment(ctx, nodePackage{Version: record.Target, path: bin}, record)

		var failedRec nodeDeployRecord
		found, err := store.Setting(ctx, m.deployRecordKey(), &failedRec)
		if err != nil || !found || failedRec.State != "failed" || failedRec.TransactionID != "update-one" {
			t.Fatalf("failedRec = %+v (found=%v err=%v), want failed preserving committed TransactionID=update-one", failedRec, found, err)
		}

		// Unrelated handover (tx-other) must be rejected on late reconnect.
		d1 := sampleHandoverDigest(1)
		m.mu.Lock()
		m.online = true
		m.info.Version = h.hubVersion()
		m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 202, StartedAt: time.Now().UTC()}
		m.info.Handover = &sessionhost.Report{
			Update:       "tx-other",
			Generation:   1,
			Before:       0,
			Reattached:   0,
			DigestBefore: d1,
			DigestAfter:  d1,
			Outcome:      sessionhost.OutcomeCommitted,
		}
		info, peer := m.info, m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)

		n.mu.Lock()
		confirmsAfterOther := n.confirms
		n.mu.Unlock()
		if confirmsAfterOther != 0 {
			t.Fatalf("confirms after unrelated tx-other = %d, want 0", confirmsAfterOther)
		}

		// Matching committed handover (update-one) must succeed on late reconnect and clear TransactionID.
		m.mu.Lock()
		m.info.Handover.Update = "update-one"
		info = m.info
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)

		var succeededRec nodeDeployRecord
		found, err = store.Setting(ctx, m.deployRecordKey(), &succeededRec)
		if err != nil || !found || succeededRec.State != "succeeded" || succeededRec.TransactionID != "" || succeededRec.Error != "" {
			t.Fatalf("succeededRec = %+v (found=%v err=%v), want succeeded with empty TransactionID/Error", succeededRec, found, err)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.begin != 1 || n.commits != 1 || n.confirms != 1 {
			t.Fatalf("begin=%d commits=%d confirms=%d, want 1/1/1", n.begin, n.commits, n.confirms)
		}
	})

	t.Run("post_commit_switching_transient_save_error_preserves_tx_for_late_confirm", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		store := &deployPoolRoleStore{memStore: newMemStore()}
		h.opts.Store = store
		h.cfg.AutoUpdateNodes = false
		h.cfg.HubVersion = "v2-current"
		n.target = "v2-current"

		if err := m.saveDeployRecord(ctx, nodeDeployRecord{
			Target:             "v2-current",
			TransactionID:      "tx-committed",
			State:              "queued",
			Phase:              "switching",
			Auto:               true,
			From:               "v1-old",
			SessionHost:        true,
			PreviousInstance:   "inst-old",
			PreviousGeneration: 1,
			ExpectedGeneration: 2,
			At:                 time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}

		// Inject a single transient DB write failure on startRPCDeployment's initial queued save,
		// letting nodeUpdateConnectedAt's subsequent failed-record save succeed.
		failedOnce := false
		store.failOn = func(rec nodeDeployRecord) error {
			if rec.State == "queued" && !failedOnce {
				failedOnce = true
				return errors.New("transient db write timeout")
			}
			return nil
		}

		makeSessionHostNode(m, "inst-new", 0)
		m.mu.Lock()
		m.info.Version = "v2-current"
		m.info.Handover = &sessionhost.Report{
			Update:       "tx-committed",
			Generation:   2,
			Before:       1,
			Reattached:   1,
			DigestBefore: d2,
			DigestAfter:  d2,
			Outcome:      sessionhost.OutcomeCommitted,
		}
		info, peer := m.info, m.peer
		m.mu.Unlock()

		// Reconnect 1: startRPCDeployment fails to save queued state; failed record must retain TransactionID.
		m.nodeUpdateConnected(ctx, peer, info)

		var failedRec nodeDeployRecord
		found, err := store.Setting(ctx, m.deployRecordKey(), &failedRec)
		if err != nil || !found || failedRec.State != "failed" || failedRec.TransactionID != "tx-committed" || failedRec.Phase != "" {
			t.Fatalf("after transient save error: failedRec = %+v (found=%v err=%v), want failed preserving TransactionID=tx-committed", failedRec, found, err)
		}
		n.mu.Lock()
		confirmsAfterFail := n.confirms
		n.mu.Unlock()
		if confirmsAfterFail != 0 {
			t.Fatalf("confirms after transient save error = %d, want 0", confirmsAfterFail)
		}

		// Reconnect 2: unrelated tx-other handover must still be rejected.
		m.mu.Lock()
		m.info.Handover.Update = "tx-other"
		info = m.info
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)

		n.mu.Lock()
		confirmsAfterOther := n.confirms
		n.mu.Unlock()
		if confirmsAfterOther != 0 {
			t.Fatalf("confirms after unrelated tx-other = %d, want 0", confirmsAfterOther)
		}
		var stillFailed nodeDeployRecord
		found, err = store.Setting(ctx, m.deployRecordKey(), &stillFailed)
		if err != nil || !found || stillFailed.State != "failed" || stillFailed.TransactionID != "tx-committed" {
			t.Fatalf("after tx-other reconnect: stillFailed = %+v (found=%v err=%v), want failed with TransactionID=tx-committed", stillFailed, found, err)
		}

		// Reconnect 3: healthy replacement with matching tx-committed confirms and clears TransactionID.
		m.mu.Lock()
		m.info.Handover.Update = "tx-committed"
		info = m.info
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)

		var succeededRec nodeDeployRecord
		found, err = store.Setting(ctx, m.deployRecordKey(), &succeededRec)
		if err != nil || !found || succeededRec.State != "succeeded" || succeededRec.TransactionID != "" || succeededRec.Error != "" {
			t.Fatalf("after matching reconnect: succeededRec = %+v (found=%v err=%v), want succeeded with empty TransactionID/Error", succeededRec, found, err)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.begin != 0 || n.commits != 0 || n.confirms != 1 {
			t.Fatalf("begin=%d commits=%d confirms=%d, want 0/0/1", n.begin, n.commits, n.confirms)
		}
	})

	t.Run("post_commit_switching_matching_tx_confirms", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		h.cfg.AutoUpdateNodes = false
		h.cfg.HubVersion = "v2-current"
		n.target = "v2-current"

		if err := m.saveDeployRecord(ctx, nodeDeployRecord{
			Target:             "v2-current",
			TransactionID:      "tx-committed",
			State:              "queued",
			Phase:              "switching",
			Auto:               true,
			From:               "v1-old",
			SessionHost:        true,
			PreviousInstance:   "inst-old",
			PreviousGeneration: 1,
			ExpectedGeneration: 2,
			At:                 time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}

		makeSessionHostNode(m, "inst-new", 0)
		m.mu.Lock()
		m.info.Version = "v2-current"
		m.info.Handover = &sessionhost.Report{
			Update:       "tx-committed",
			Generation:   2,
			Before:       1,
			Reattached:   1,
			DigestBefore: d2,
			DigestAfter:  d2,
			Outcome:      sessionhost.OutcomeCommitted,
		}
		info, peer := m.info, m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)
		waitMachineFast(t, m, 5*time.Second, func(s proto.Machine) bool { return !s.Deploying })

		var saved nodeDeployRecord
		found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
		if err != nil || !found || saved.State != "succeeded" || saved.Error != "" {
			t.Fatalf("saved = %+v (found=%v err=%v), want succeeded", saved, found, err)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.begin != 0 || n.commits != 0 || n.confirms != 1 {
			t.Fatalf("begin=%d commits=%d confirms=%d, want 0/0/1", n.begin, n.commits, n.confirms)
		}
	})

	t.Run("post_commit_draining_replacement_confirms", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		h.cfg.AutoUpdateNodes = false
		h.cfg.HubVersion = "v2-current"
		n.target = "v2-current"

		if err := m.saveDeployRecord(ctx, nodeDeployRecord{
			Target:           "v2-current",
			TransactionID:    "tx-drain",
			State:            "queued",
			Phase:            "draining",
			Auto:             true,
			From:             "v1-old",
			SessionHost:      false,
			PreviousInstance: "inst-old",
			At:               time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}

		m.mu.Lock()
		m.info.Version = "v2-current"
		m.info.Protocol = nodeproto.Version
		m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance}
		m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 202, StartedAt: time.Now().UTC()}
		info, peer := m.info, m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)
		waitMachineFast(t, m, 5*time.Second, func(s proto.Machine) bool { return !s.Deploying })

		var saved nodeDeployRecord
		found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
		if err != nil || !found || saved.State != "succeeded" || saved.Error != "" {
			t.Fatalf("saved = %+v (found=%v err=%v), want succeeded", saved, found, err)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.begin != 0 || n.commits != 0 || n.confirms < 1 {
			t.Fatalf("begin=%d commits=%d confirms=%d, want 0/0/>=1", n.begin, n.commits, n.confirms)
		}
	})

	for _, phase := range []string{"waiting_idle", "transferring"} {
		t.Run("pre_commit_normal_transfer_to_older_node/"+phase, func(t *testing.T) {
			ctx := t.Context()
			hubNodeBinary(t, "linux", "amd64", "new-build")
			expected, err := os.ReadFile(filepath.Join(os.Getenv("PERSONA_NODE_BINARIES"), "personad-linux-amd64"))
			if err != nil {
				t.Fatal(err)
			}
			h, m, n, _ := linkedDeployFixture(t, kindLink)
			store := newMemStore()
			h.opts.Store = store
			h.cfg.AutoUpdateNodes = true

			n.mu.Lock()
			n.expected = expected
			n.mu.Unlock()

			dEmpty := sampleHandoverDigest(1)
			n.hotCommit = func() {
				m.mu.Lock()
				defer m.mu.Unlock()
				m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 202, StartedAt: time.Now().UTC()}
				m.info.Handover = &sessionhost.Report{
					Update:       "update-one",
					Generation:   1,
					Before:       0,
					Reattached:   0,
					DigestBefore: dEmpty,
					DigestAfter:  dEmpty,
					Outcome:      sessionhost.OutcomeCommitted,
				}
			}

			makeSessionHostNode(m, "inst-old", 0)
			m.mu.Lock()
			m.info.Version = "old-build"
			m.info.Handover = nil
			info, peer := m.info, m.peer
			m.mu.Unlock()

			if err := m.saveDeployRecord(ctx, nodeDeployRecord{
				Target:           h.hubVersion(),
				State:            "queued",
				Phase:            phase,
				Auto:             true,
				From:             "old-build",
				SessionHost:      true,
				PreviousInstance: "inst-old",
				At:               time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}

			m.nodeUpdateConnected(ctx, peer, info)

			var saved nodeDeployRecord
			eventually(t, 5*time.Second, "normal transfer to older node completes", func() bool {
				found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
				return err == nil && found && saved.State == "succeeded" && !m.snapshot().Deploying
			})
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.begin != 1 || n.commits != 1 || n.confirms != 1 {
				t.Fatalf("begin=%d commits=%d confirms=%d, want 1/1/1", n.begin, n.commits, n.confirms)
			}
		})
	}
}

func TestAutoDeployBeginAlreadyRunningTargetConvergesIdempotently(t *testing.T) {
	t.Run("auto update races with local upgrade on same peer and converges without failure or notice", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		told := recordTold(h)
		makeSessionHostNode(m, "inst-old", 1)

		orig := n.peer.OnRequest
		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.begin" {
				n.mu.Lock()
				n.begin++
				n.mu.Unlock()
				return nil, errors.New(nodeupdate.AlreadyRunsTargetMessage)
			}
			if method == "node.info" {
				n.mu.Lock()
				n.infoCalls++
				n.mu.Unlock()
				return proto.NodeInfo{
					OS:           "linux",
					Arch:         "amd64",
					Version:      h.hubVersion(),
					NodeUpdate:   true,
					Protocol:     nodeproto.Version,
					Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost},
					Instance:     &proto.NodeInstance{ID: "inst-new", PID: 202, StartedAt: time.Now().UTC()},
				}, nil
			}
			return orig(c, method, params)
		}

		record := nodeDeployRecord{
			Target:           h.hubVersion(),
			State:            "queued",
			Phase:            "transferring",
			Auto:             true,
			From:             "old-build",
			SessionHost:      true,
			PreviousInstance: "inst-old",
			At:               time.Now().UTC(),
		}
		m.runRPCDeployment(ctx, nodePackage{Version: record.Target, path: bin}, record)

		var saved nodeDeployRecord
		found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
		if err != nil || !found || saved.State != "succeeded" || saved.Error != "" || saved.Source != "" {
			t.Fatalf("saved = %+v (found=%v err=%v), want succeeded with empty error/source", saved, found, err)
		}
		if snap := m.snapshot(); snap.Deploying || snap.DeployError != "" || snap.NodeVersion != h.hubVersion() || snap.DeploySource != "" {
			t.Fatalf("snapshot = %+v, want converged on %s with empty DeployError/DeploySource", snap, h.hubVersion())
		}
		if got := told.list(); len(got) != 0 {
			t.Fatalf("unexpected auto-update failure notification: %v", got)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.begin != 1 || n.infoCalls != 1 || n.confirms != 1 || n.commits != 0 {
			t.Fatalf("begin=%d info=%d confirms=%d commits=%d, want 1/1/1/0", n.begin, n.infoCalls, n.confirms, n.commits)
		}
	})

	t.Run("new replacement peer takes over before upload starts and converges cleanly", func(t *testing.T) {
		ctx := t.Context()
		h, m, _, bin := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		told := recordTold(h)
		makeSessionHostNode(m, "inst-old", 1)

		var newBegins, newInfoCalls, newConfirms int
		newPeer := attachReplacementPeer(t, m, func(c context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case "node.update.begin":
				newBegins++
				return nil, errors.New(nodeupdate.AlreadyRunsTargetMessage)
			case "node.info":
				newInfoCalls++
				return proto.NodeInfo{
					OS:           "linux",
					Arch:         "amd64",
					Version:      h.hubVersion(),
					NodeUpdate:   true,
					Protocol:     nodeproto.Version,
					Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost},
					Instance:     &proto.NodeInstance{ID: "inst-new", PID: 303, StartedAt: time.Now().UTC()},
				}, nil
			case "node.update.confirm":
				newConfirms++
				return map[string]any{"ok": true}, nil
			default:
				return nil, errors.New("unexpected method " + method)
			}
		})

		// Deploy started observing (old-build, inst-old); before upload begins, a new
		// peer takes over reporting (new-build, inst-new).
		record := nodeDeployRecord{
			Target:           h.hubVersion(),
			State:            "queued",
			Phase:            "transferring",
			Auto:             true,
			From:             "old-build",
			SessionHost:      true,
			PreviousInstance: "inst-old",
			At:               time.Now().UTC(),
		}
		m.mu.Lock()
		m.peer = newPeer
		m.online = true
		m.info.Version = h.hubVersion()
		m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 303, StartedAt: time.Now().UTC()}
		m.info.Handover = nil
		m.mu.Unlock()

		m.runRPCDeployment(ctx, nodePackage{Version: record.Target, path: bin}, record)

		var saved nodeDeployRecord
		found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
		if err != nil || !found || saved.State != "succeeded" || saved.Error != "" {
			t.Fatalf("saved = %+v (found=%v err=%v), want succeeded", saved, found, err)
		}
		if snap := m.snapshot(); snap.Deploying || snap.DeployError != "" || snap.NodeVersion != h.hubVersion() {
			t.Fatalf("snapshot = %+v", snap)
		}
		if len(told.list()) != 0 {
			t.Fatalf("unexpected auto-update failure notification: %v", told.list())
		}
		if newBegins != 0 || newInfoCalls != 1 || newConfirms != 1 {
			t.Fatalf("newBegins=%d newInfoCalls=%d newConfirms=%d, want 0/1/1", newBegins, newInfoCalls, newConfirms)
		}
	})

	t.Run("new replacement peer takes over during package lookup before startRPCDeploymentRunWithBaseline", func(t *testing.T) {
		ctx := t.Context()
		h, m, _, bin := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		told := recordTold(h)
		makeSessionHostNode(m, "inst-old", 1)

		m.mu.Lock()
		preLookupInfo := m.info
		m.mu.Unlock()

		var newBegins, newConfirms int
		newPeer := attachReplacementPeer(t, m, func(c context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case "node.update.begin":
				newBegins++
				return nil, errors.New(nodeupdate.AlreadyRunsTargetMessage)
			case "node.info":
				return proto.NodeInfo{
					OS:           "linux",
					Arch:         "amd64",
					Version:      h.hubVersion(),
					NodeUpdate:   true,
					Protocol:     nodeproto.Version,
					Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost},
					Instance:     &proto.NodeInstance{ID: "inst-new", PID: 404, StartedAt: time.Now().UTC()},
				}, nil
			case "node.update.confirm":
				newConfirms++
				return map[string]any{"ok": true}, nil
			default:
				return nil, errors.New("unexpected method " + method)
			}
		})

		// Simulate node reconnecting onto target version during nodePackageForInfo before startRPCDeploymentRunWithBaseline.
		m.mu.Lock()
		m.peer = newPeer
		m.online = true
		m.info.Version = h.hubVersion()
		m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 404, StartedAt: time.Now().UTC()}
		m.info.Handover = nil
		m.mu.Unlock()

		run, err := m.startRPCDeploymentRunWithBaseline(nodePackage{Version: h.hubVersion(), path: bin}, nil, true, false, preLookupInfo)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.waitDeploy(ctx, run); err != nil {
			t.Fatalf("waitDeploy = %v, want nil", err)
		}

		var saved nodeDeployRecord
		found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
		if err != nil || !found || saved.State != "succeeded" || saved.Error != "" {
			t.Fatalf("saved = %+v (found=%v err=%v), want succeeded", saved, found, err)
		}
		if len(told.list()) != 0 {
			t.Fatalf("unexpected failure notification: %v", told.list())
		}
		if newBegins != 0 || newConfirms != 1 {
			t.Fatalf("newBegins=%d newConfirms=%d, want 0/1", newBegins, newConfirms)
		}
	})

	t.Run("legacy HotUpdate auto update converges cleanly when replacement wins during package lookup", func(t *testing.T) {
		ctx := t.Context()
		h, m, _, bin := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		told := recordTold(h)

		hotCaps := []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.NodeHotUpdate}
		zero := 0
		m.mu.Lock()
		m.info.Version = "old-build"
		m.info.Capabilities = hotCaps
		m.info.Instance = &proto.NodeInstance{ID: "inst-hot-old", PID: 101, StartedAt: time.Now().UTC()}
		m.info.RunnersBefore = &zero
		m.info.RunnersReattached = &zero
		preLookupInfo := m.info
		m.mu.Unlock()

		var newBegins, newConfirms int
		newPeer := attachReplacementPeer(t, m, func(c context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case "node.update.begin":
				newBegins++
				return nil, errors.New(nodeupdate.AlreadyRunsTargetMessage)
			case "node.info":
				return proto.NodeInfo{
					OS:                "linux",
					Arch:              "amd64",
					Version:           h.hubVersion(),
					NodeUpdate:        true,
					Protocol:          nodeproto.Version,
					Capabilities:      hotCaps,
					Instance:          &proto.NodeInstance{ID: "inst-hot-new", PID: 405, StartedAt: time.Now().UTC()},
					RunnersBefore:     &zero,
					RunnersReattached: &zero,
				}, nil
			case "node.update.confirm":
				newConfirms++
				return map[string]any{"ok": true}, nil
			default:
				return nil, errors.New("unexpected method " + method)
			}
		})

		m.mu.Lock()
		m.peer = newPeer
		m.online = true
		m.info.Version = h.hubVersion()
		m.info.Capabilities = hotCaps
		m.info.Instance = &proto.NodeInstance{ID: "inst-hot-new", PID: 405, StartedAt: time.Now().UTC()}
		m.info.RunnersBefore = &zero
		m.info.RunnersReattached = &zero
		m.mu.Unlock()

		run, err := m.startRPCDeploymentRunWithBaseline(nodePackage{Version: h.hubVersion(), path: bin}, nil, true, false, preLookupInfo)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.waitDeploy(ctx, run); err != nil {
			t.Fatalf("waitDeploy = %v, want nil", err)
		}

		var saved nodeDeployRecord
		found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
		if err != nil || !found || saved.State != "succeeded" || saved.Error != "" {
			t.Fatalf("saved = %+v (found=%v err=%v), want succeeded", saved, found, err)
		}
		m.mu.Lock()
		switchingActive := m.switching.active
		m.mu.Unlock()
		if switchingActive {
			t.Fatalf("switching.active = true after convergence, want false")
		}
		if len(told.list()) != 0 {
			t.Fatalf("unexpected failure notification: %v", told.list())
		}
		if newBegins != 0 || newConfirms != 1 {
			t.Fatalf("newBegins=%d newConfirms=%d, want 0/1", newBegins, newConfirms)
		}
	})

	t.Run("legacy HotUpdate fresh auto update converges when peer switches before upload despite initial switching phase", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		told := recordTold(h)

		hotCaps := []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.NodeHotUpdate}
		zero := 0
		m.mu.Lock()
		m.info.Version = "old-build"
		m.info.Capabilities = hotCaps
		m.info.Instance = &proto.NodeInstance{ID: "inst-hot-old", PID: 101, StartedAt: time.Now().UTC()}
		m.info.RunnersBefore = &zero
		m.info.RunnersReattached = &zero
		m.mu.Unlock()

		orig := n.peer.OnRequest
		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.begin" {
				n.mu.Lock()
				n.begin++
				n.mu.Unlock()
				return nil, errors.New(nodeupdate.AlreadyRunsTargetMessage)
			}
			if method == "node.info" {
				n.mu.Lock()
				n.infoCalls++
				n.mu.Unlock()
				return proto.NodeInfo{
					OS:                "linux",
					Arch:              "amd64",
					Version:           h.hubVersion(),
					NodeUpdate:        true,
					Protocol:          nodeproto.Version,
					Capabilities:      hotCaps,
					Instance:          &proto.NodeInstance{ID: "inst-hot-new", PID: 406, StartedAt: time.Now().UTC()},
					RunnersBefore:     &zero,
					RunnersReattached: &zero,
				}, nil
			}
			return orig(c, method, params)
		}

		// Fresh HotUpdate deploy starts with initialPhase="switching" (resuming=false).
		run, err := m.startRPCDeploymentRunWithBaseline(nodePackage{Version: h.hubVersion(), path: bin}, nil, true, false, proto.NodeInfo{})
		if err != nil {
			t.Fatal(err)
		}
		if err := m.waitDeploy(ctx, run); err != nil {
			t.Fatalf("waitDeploy = %v, want nil", err)
		}

		var saved nodeDeployRecord
		found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
		if err != nil || !found || saved.State != "succeeded" || saved.Error != "" {
			t.Fatalf("saved = %+v (found=%v err=%v), want succeeded", saved, found, err)
		}
		if len(told.list()) != 0 {
			t.Fatalf("unexpected failure notification: %v", told.list())
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.begin != 1 || n.infoCalls != 1 || n.confirms != 1 || n.commits != 0 {
			t.Fatalf("begin=%d info=%d confirms=%d commits=%d, want 1/1/1/0", n.begin, n.infoCalls, n.confirms, n.commits)
		}
	})

	t.Run("auto update fails when refreshed node reports target version on unchanged baseline instance", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		makeSessionHostNode(m, "inst-old", 1)

		orig := n.peer.OnRequest
		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.begin" {
				return nil, errors.New(nodeupdate.AlreadyRunsTargetMessage)
			}
			if method == "node.info" {
				// Contradictory/unreplaced instance: Version=target, Instance still inst-old!
				return proto.NodeInfo{
					OS:           "linux",
					Arch:         "amd64",
					Version:      h.hubVersion(),
					NodeUpdate:   true,
					Protocol:     nodeproto.Version,
					Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost},
					Instance:     &proto.NodeInstance{ID: "inst-old", PID: 101, StartedAt: time.Now().UTC()},
				}, nil
			}
			return orig(c, method, params)
		}

		record := nodeDeployRecord{
			Target:           h.hubVersion(),
			State:            "queued",
			Phase:            "transferring",
			Auto:             true,
			From:             "old-build",
			SessionHost:      true,
			PreviousInstance: "inst-old",
			At:               time.Now().UTC(),
		}
		m.runRPCDeployment(ctx, nodePackage{Version: record.Target, path: bin}, record)

		var saved nodeDeployRecord
		if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "failed" || !strings.Contains(saved.Error, nodeupdate.AlreadyRunsTargetMessage) {
			t.Fatalf("saved = %+v, want failed on unchanged instance", saved)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.confirms != 0 {
			t.Fatalf("confirms = %d, want 0", n.confirms)
		}
	})

	t.Run("peer switches away to old build during confirm does not falsely succeed", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		makeSessionHostNode(m, "inst-old", 1)

		oldBuildPeer := attachReplacementPeer(t, m, func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.info" {
				return proto.NodeInfo{
					OS:           "linux",
					Arch:         "amd64",
					Version:      "old-build",
					NodeUpdate:   true,
					Protocol:     nodeproto.Version,
					Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost},
					Instance:     &proto.NodeInstance{ID: "inst-rolled-back", PID: 505, StartedAt: time.Now().UTC()},
				}, nil
			}
			return nil, errors.New("unexpected method " + method)
		})

		orig := n.peer.OnRequest
		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.begin" {
				return nil, errors.New(nodeupdate.AlreadyRunsTargetMessage)
			}
			if method == "node.info" {
				// Switch active peer to oldBuildPeer before confirm runs.
				m.mu.Lock()
				m.peer = oldBuildPeer
				m.info.Version = "old-build"
				m.info.Instance = &proto.NodeInstance{ID: "inst-rolled-back", PID: 505, StartedAt: time.Now().UTC()}
				m.mu.Unlock()
				return proto.NodeInfo{
					OS:           "linux",
					Arch:         "amd64",
					Version:      h.hubVersion(),
					NodeUpdate:   true,
					Protocol:     nodeproto.Version,
					Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost},
					Instance:     &proto.NodeInstance{ID: "inst-transient", PID: 504, StartedAt: time.Now().UTC()},
				}, nil
			}
			return orig(c, method, params)
		}

		record := nodeDeployRecord{
			Target:           h.hubVersion(),
			State:            "queued",
			Phase:            "transferring",
			Auto:             true,
			From:             "old-build",
			SessionHost:      true,
			PreviousInstance: "inst-old",
			At:               time.Now().UTC(),
		}
		m.runRPCDeployment(ctx, nodePackage{Version: record.Target, path: bin}, record)

		var saved nodeDeployRecord
		if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "failed" {
			t.Fatalf("saved = %+v, want failed after peer switched back to old-build", saved)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.confirms != 0 {
			t.Fatalf("old peer confirmed %d times after peer switched away, want 0", n.confirms)
		}
	})

	t.Run("confirm refusal after already-runs-target preserves real confirm error", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		makeSessionHostNode(m, "inst-old", 1)

		orig := n.peer.OnRequest
		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.begin" {
				return nil, errors.New(nodeupdate.AlreadyRunsTargetMessage)
			}
			if method == "node.info" {
				return proto.NodeInfo{
					OS:           "linux",
					Arch:         "amd64",
					Version:      h.hubVersion(),
					NodeUpdate:   true,
					Protocol:     nodeproto.Version,
					Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost},
					Instance:     &proto.NodeInstance{ID: "inst-new", PID: 202, StartedAt: time.Now().UTC()},
				}, nil
			}
			if method == "node.update.confirm" {
				return nil, errors.New("runner handover is not complete: confirmation refused")
			}
			return orig(c, method, params)
		}

		record := nodeDeployRecord{
			Target:           h.hubVersion(),
			State:            "queued",
			Phase:            "transferring",
			Auto:             true,
			From:             "old-build",
			SessionHost:      true,
			PreviousInstance: "inst-old",
			At:               time.Now().UTC(),
		}
		m.runRPCDeployment(ctx, nodePackage{Version: record.Target, path: bin}, record)

		var saved nodeDeployRecord
		if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "failed" || !strings.Contains(saved.Error, "runner handover is not complete") {
			t.Fatalf("saved = %+v, want failed with real confirm refusal message", saved)
		}
	})

	t.Run("auto update fails when node.info contradicts already-runs-target refusal", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		told := recordTold(h)
		makeSessionHostNode(m, "inst-old", 1)

		orig := n.peer.OnRequest
		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.begin" {
				return nil, errors.New(nodeupdate.AlreadyRunsTargetMessage)
			}
			return orig(c, method, params)
		}

		record := nodeDeployRecord{
			Target:           h.hubVersion(),
			State:            "queued",
			Phase:            "transferring",
			Auto:             true,
			From:             "old-build",
			SessionHost:      true,
			PreviousInstance: "inst-old",
			At:               time.Now().UTC(),
		}
		m.runRPCDeployment(ctx, nodePackage{Version: record.Target, path: bin}, record)

		var saved nodeDeployRecord
		if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "failed" || !strings.Contains(saved.Error, nodeupdate.AlreadyRunsTargetMessage) {
			t.Fatalf("saved = %+v, want failed with prepare error", saved)
		}
		if len(told.list()) != 1 {
			t.Fatalf("expected failure notification on mismatched version, got %v", told.list())
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.confirms != 0 {
			t.Fatalf("confirms = %d, want 0", n.confirms)
		}
	})

	t.Run("auto update fails when refreshed node reports broken handover", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		makeSessionHostNode(m, "inst-old", 1)

		orig := n.peer.OnRequest
		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.begin" {
				return nil, errors.New(nodeupdate.AlreadyRunsTargetMessage)
			}
			if method == "node.info" {
				return proto.NodeInfo{
					OS:           "linux",
					Arch:         "amd64",
					Version:      h.hubVersion(),
					NodeUpdate:   true,
					Protocol:     nodeproto.Version,
					Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost},
					Instance:     &proto.NodeInstance{ID: "inst-new", PID: 202, StartedAt: time.Now().UTC()},
					Handover: &sessionhost.Report{
						Generation:  2,
						Before:      1,
						Reattached:  0,
						Missing:     []sessionhost.ConvID{"c1"},
						Outcome:     sessionhost.OutcomeRollbackFailed,
						FailedStage: sessionhost.StageRollback,
					},
				}, nil
			}
			return orig(c, method, params)
		}

		record := nodeDeployRecord{
			Target:           h.hubVersion(),
			State:            "queued",
			Phase:            "transferring",
			Auto:             true,
			From:             "old-build",
			SessionHost:      true,
			PreviousInstance: "inst-old",
			At:               time.Now().UTC(),
		}
		m.runRPCDeployment(ctx, nodePackage{Version: record.Target, path: bin}, record)

		var saved nodeDeployRecord
		if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "failed" {
			t.Fatalf("saved = %+v, want failed when refreshed node has broken handover", saved)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.confirms != 0 {
			t.Fatalf("confirms = %d, want 0", n.confirms)
		}
	})

	t.Run("manual Redeploy still surfaces already-runs-target refusal as failure", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		makeSessionHostNode(m, "inst-old", 1)

		orig := n.peer.OnRequest
		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.begin" {
				return nil, errors.New(nodeupdate.AlreadyRunsTargetMessage)
			}
			if method == "node.info" {
				return proto.NodeInfo{
					OS:           "linux",
					Arch:         "amd64",
					Version:      h.hubVersion(),
					NodeUpdate:   true,
					Protocol:     nodeproto.Version,
					Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost},
					Instance:     &proto.NodeInstance{ID: "inst-new", PID: 202, StartedAt: time.Now().UTC()},
				}, nil
			}
			return orig(c, method, params)
		}

		// Manual Redeploy (Auto: false) must remain fail-closed so reinstalling different bytes
		// under the running version is never silently treated as a completed replace.
		record := nodeDeployRecord{
			Target:           h.hubVersion(),
			State:            "queued",
			Phase:            "transferring",
			Auto:             false,
			From:             "old-build",
			SessionHost:      true,
			PreviousInstance: "inst-old",
			At:               time.Now().UTC(),
		}
		m.runRPCDeployment(ctx, nodePackage{Version: record.Target, path: bin}, record)

		var saved nodeDeployRecord
		if _, err := store.Setting(ctx, m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "failed" || !strings.Contains(saved.Error, nodeupdate.AlreadyRunsTargetMessage) {
			t.Fatalf("saved = %+v, want failed for manual Redeploy", saved)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.confirms != 0 {
			t.Fatalf("confirms = %d, want 0", n.confirms)
		}
	})
}

func rapidDrawOptionalInt(t *rapid.T, label string) *int {
	if !rapid.Bool().Draw(t, label+"_present") {
		return nil
	}
	v := rapid.IntRange(-1, 5).Draw(t, label+"_val")
	return &v
}

func rapidDrawHandover(t *rapid.T) *sessionhost.Report {
	kind := rapid.IntRange(0, 7).Draw(t, "handover_kind")
	validDigest := sessionhost.DigestPrefix + strings.Repeat("a", 64)
	switch kind {
	case 0:
		return nil
	case 1:
		return &sessionhost.Report{
			Generation:   uint64(rapid.IntRange(1, 5).Draw(t, "gen")),
			Before:       2,
			Reattached:   2,
			DigestBefore: validDigest,
			DigestAfter:  validDigest,
			Outcome:      sessionhost.OutcomeCommitted,
		}
	case 2:
		// Transaction-bound report belongs to an RPC deploy, never out-of-band.
		return &sessionhost.Report{
			Update:       "tx-rpc-1",
			Generation:   2,
			Before:       1,
			Reattached:   1,
			DigestBefore: validDigest,
			DigestAfter:  validDigest,
			Outcome:      sessionhost.OutcomeCommitted,
		}
	case 3:
		// Committed report with generation 0.
		return &sessionhost.Report{
			Generation:   0,
			Before:       1,
			Reattached:   1,
			DigestBefore: validDigest,
			DigestAfter:  validDigest,
			Outcome:      sessionhost.OutcomeCommitted,
		}
	case 4:
		// Committed report missing valid digests.
		return &sessionhost.Report{
			Generation:   2,
			Before:       1,
			Reattached:   1,
			DigestBefore: "",
			DigestAfter:  "",
			Outcome:      sessionhost.OutcomeCommitted,
		}
	case 5:
		// Rollback failure.
		return &sessionhost.Report{
			Generation:  2,
			Before:      1,
			Reattached:  0,
			Missing:     []sessionhost.ConvID{"c1"},
			Outcome:     sessionhost.OutcomeRollbackFailed,
			FailedStage: sessionhost.StageRollback,
		}
	case 6:
		// Unexpected session count mismatch.
		return &sessionhost.Report{
			Generation:   2,
			Before:       2,
			Reattached:   1,
			DigestBefore: validDigest,
			DigestAfter:  validDigest,
			Outcome:      sessionhost.OutcomeCommitted,
		}
	default:
		// Rolled back outcome.
		return &sessionhost.Report{
			Generation: 2,
			Before:     1,
			Reattached: 1,
			Outcome:    sessionhost.OutcomeRolledBack,
		}
	}
}

func rapidDrawCapabilities(t *rapid.T) []string {
	caps := []string{nodeproto.Sessions, nodeproto.NodeUpdate}
	if rapid.Bool().Draw(t, "cap_instance") {
		caps = append(caps, nodeproto.NodeInstance)
	}
	if rapid.Bool().Draw(t, "cap_hot") {
		caps = append(caps, nodeproto.NodeHotUpdate)
	}
	if rapid.Bool().Draw(t, "cap_session_host") {
		caps = append(caps, nodeproto.SessionHost)
	}
	return caps
}

func TestConvergencePredicateInvariantsRapid(t *testing.T) {
	if !outOfBandSessionHostHandoverHealthy(&sessionhost.Report{
		Generation:   2,
		Before:       2,
		Reattached:   2,
		DigestBefore: sessionhost.DigestPrefix + strings.Repeat("a", 64),
		DigestAfter:  sessionhost.DigestPrefix + strings.Repeat("a", 64),
		Outcome:      sessionhost.OutcomeCommitted,
	}) {
		t.Fatal("valid committed non-transaction handover fixture must be healthy")
	}
	rapid.Check(t, func(t *rapid.T) {
		phase := rapid.SampledFrom([]string{
			"", "waiting_idle", "transferring", "draining", "switching", "restarting", "confirming",
		}).Draw(t, "phase")
		txID := rapid.SampledFrom([]string{"", "tx-1"}).Draw(t, "tx_id")
		beginSent := rapid.Bool().Draw(t, "begin_sent")
		commitSent := rapid.Bool().Draw(t, "commit_sent")
		resuming := rapid.Bool().Draw(t, "resuming")
		auto := rapid.Bool().Draw(t, "auto")
		online := rapid.Bool().Draw(t, "online")
		hasPeer := rapid.Bool().Draw(t, "has_peer")
		nodeUpdate := rapid.Bool().Draw(t, "node_update")

		priorHot := rapid.Bool().Draw(t, "prior_hot")
		priorSH := rapid.Bool().Draw(t, "prior_sh")
		priorRunners := rapid.IntRange(0, 4).Draw(t, "prior_runners")

		fromVer := rapid.SampledFrom([]string{"", "v0", "v1"}).Draw(t, "from_ver")
		targetVer := rapid.SampledFrom([]string{"", "v1", "v2"}).Draw(t, "target_ver")
		infoVer := rapid.SampledFrom([]string{"", "v0", "v1", "v2"}).Draw(t, "info_ver")

		prevInst := proto.NodeInstanceID(rapid.SampledFrom([]string{"", "inst-a", "inst-b"}).Draw(t, "prev_inst"))
		baseInst := proto.NodeInstanceID(rapid.SampledFrom([]string{"", "inst-a", "inst-b"}).Draw(t, "base_inst"))
		infoInstID := proto.NodeInstanceID(rapid.SampledFrom([]string{"", "inst-a", "inst-b", "inst-c"}).Draw(t, "info_inst"))
		var infoInst *proto.NodeInstance
		if infoInstID != "" {
			infoInst = &proto.NodeInstance{ID: infoInstID, PID: 100, StartedAt: time.Now().UTC()}
		}

		info := proto.NodeInfo{
			Version:           infoVer,
			NodeUpdate:        nodeUpdate,
			Protocol:          nodeproto.Version,
			Capabilities:      rapidDrawCapabilities(t),
			Instance:          infoInst,
			Handover:          rapidDrawHandover(t),
			RunnersBefore:     rapidDrawOptionalInt(t, "runners_before"),
			RunnersReattached: rapidDrawOptionalInt(t, "runners_reattached"),
		}
		record := nodeDeployRecord{
			Target:           targetVer,
			From:             fromVer,
			Phase:            phase,
			TransactionID:    txID,
			Auto:             auto,
			HotUpdate:        priorHot,
			RunnersBefore:    priorRunners,
			SessionHost:      priorSH,
			PreviousInstance: prevInst,
			baselineInstance: baseInst,
			beginSent:        beginSent,
			commitSent:       commitSent,
		}
		var peer *rpc.Peer
		if hasPeer {
			peer = &rpc.Peer{}
		}

		// Invariant 1: committed / post-commit install intent is always fail-closed.
		committed := hasCommittedInstallIntent(record, resuming)
		if (txID != "" || commitSent || phase == "draining" || phase == "restarting" || phase == "confirming") && !committed {
			t.Fatalf("hasCommittedInstallIntent=false for committed state: %+v resuming=%v", record, resuming)
		}
		if phase == "switching" && (resuming || beginSent) && !committed {
			t.Fatalf("hasCommittedInstallIntent=false for resumed/begun switching phase: %+v resuming=%v", record, resuming)
		}
		if phase == "switching" && !resuming && !beginSent && !commitSent && txID == "" && committed {
			t.Fatalf("hasCommittedInstallIntent=true for fresh pre-begin legacy switching phase: %+v", record)
		}

		// Invariant 2: outOfBandConvergedHealthy enforces capability retention, valid instance,
		// non-transaction handover health, and fail-closed HotUpdate runner evidence.
		healthy := outOfBandConvergedHealthy(info, &record)
		if healthy {
			if priorSH && !nodeHas(info, nodeproto.SessionHost) {
				t.Fatalf("allowed SessionHost capability downgrade: info=%+v record=%+v", info, record)
			}
			if priorHot && !nodeHas(info, nodeproto.NodeHotUpdate) && !nodeHas(info, nodeproto.SessionHost) {
				t.Fatalf("allowed HotUpdate capability downgrade: info=%+v record=%+v", info, record)
			}
			if priorHot {
				if info.RunnersBefore == nil || info.RunnersReattached == nil {
					t.Fatalf("allowed missing runner counters for HotUpdate predecessor: info=%+v record=%+v", info, record)
				}
				if *info.RunnersBefore < 0 || *info.RunnersBefore != *info.RunnersReattached || *info.RunnersBefore < priorRunners {
					t.Fatalf("allowed mismatched or dropped runners for HotUpdate predecessor: info=%+v record=%+v", info, record)
				}
			}
			if nodeHas(info, nodeproto.SessionHost) {
				if !info.Instance.Valid() {
					t.Fatalf("allowed SessionHost convergence without valid instance: info=%+v", info)
				}
				if info.Handover != nil {
					if info.Handover.Update != "" || info.Handover.Generation == 0 || legacySessionHostHandoverProblem(info.Handover) != nil {
						t.Fatalf("allowed unhealthy or transaction-bound handover: handover=%+v", info.Handover)
					}
					if info.Handover.Outcome == sessionhost.OutcomeCommitted &&
						(!validHandoverDigest(info.Handover.DigestBefore) || !validHandoverDigest(info.Handover.DigestAfter)) {
						t.Fatalf("allowed committed handover with invalid digests: handover=%+v", info.Handover)
					}
				}
			}
			if (info.RunnersBefore != nil || info.RunnersReattached != nil) &&
				(info.RunnersBefore == nil || info.RunnersReattached == nil || *info.RunnersBefore < 0 || *info.RunnersBefore != *info.RunnersReattached) {
				t.Fatalf("allowed partial/mismatched runner counters: before=%v attached=%v", info.RunnersBefore, info.RunnersReattached)
			}
		}

		// Invariant 3: canAutoConvergeWithoutInstall never permits manual Redeploy, offline/nil-peer
		// NodeUpdate nodes, wrong version, committed intent, unreplaced baseline instance, or unhealthy state.
		canConverge := canAutoConvergeWithoutInstall(online, peer, info, record, resuming)
		if canConverge {
			if !online || !auto || targetVer == "" || infoVer != targetVer || committed || !healthy {
				t.Fatalf("canAutoConvergeWithoutInstall violated precondition: online=%v auto=%v target=%q infoVer=%q committed=%v healthy=%v",
					online, auto, targetVer, infoVer, committed, healthy)
			}
			if nodeUpdate && peer == nil {
				t.Fatalf("canAutoConvergeWithoutInstall allowed nil peer when NodeUpdate=true")
			}
			effBase := record.effectiveBaselineInstance()
			if effBase != "" && (!info.Instance.Valid() || info.Instance.ID == effBase) {
				if info.Instance.Valid() || nodeHas(info, nodeproto.NodeInstance) || nodeHas(info, nodeproto.SessionHost) || nodeHas(info, nodeproto.NodeHotUpdate) {
					t.Fatalf("canAutoConvergeWithoutInstall allowed unreplaced baseline instance %q (got %+v)", effBase, info.Instance)
				}
			}
			if fromVer == targetVer && !info.Instance.Valid() {
				t.Fatalf("canAutoConvergeWithoutInstall allowed same-version convergence without valid instance")
			}
		}
	})
}

func newReconnectTrialFixture(hubVer string, devHold bool) (*Devices, *memStore, *Machine, *updatingNode, func(), func()) {
	store := newMemStore()
	h := New(Options{Hub: &fakeHost{}, Store: store, Logf: func(string, ...any) {}})
	ctx, cancel := context.WithCancel(context.Background())
	h.mu.Lock()
	h.ctx, h.got = ctx, true
	h.cfg = devicewire.Config{
		HubID:           "hub-test",
		HubName:         "test",
		HubVersion:      hubVer,
		AutoUpdateNodes: false,
		DevelopmentHold: devHold,
	}
	h.mu.Unlock()
	close(h.gotCh)
	h.readyOnce.Do(func() { close(h.ready) })

	m := newMachine(h, MachineConfig{ID: "example-node", Name: "Example node", Kind: kindLink})
	m.deployRetry = 10 * time.Millisecond
	m.online = true
	h.addEntry(m)

	n := &updatingNode{machine: m}
	toNode, nodeIn := io.Pipe()
	toHub, hubIn := io.Pipe()
	hubPeer := rpc.New("hub", nodeIn)
	nodePeer := rpc.New("node", hubIn)
	m.peer = hubPeer
	n.peer = nodePeer
	hubPeer.OnEvent = m.onEvent
	nodePeer.OnRequest = n.handle

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		hubPeer.Serve(ctx, toHub)
	}()
	go func() {
		defer wg.Done()
		nodePeer.Serve(ctx, toNode)
	}()

	var dropOnce, closeOnce sync.Once
	dropPeer := func() {
		dropOnce.Do(func() {
			_ = toNode.Close()
			_ = toHub.Close()
			_ = nodeIn.Close()
			_ = hubIn.Close()
		})
	}
	closeFn := func() {
		closeOnce.Do(func() {
			cancel()
			dropPeer()
			wg.Wait()
		})
	}
	return h, store, m, n, dropPeer, closeFn
}

func TestReconnectConvergenceTransitionsRapid(t *testing.T) {
	origConfirmTimeout, origConfirmPoll := nodeUpdateConfirmTimeout, nodeUpdateConfirmPoll
	nodeUpdateConfirmTimeout = 30 * time.Millisecond
	nodeUpdateConfirmPoll = 5 * time.Millisecond
	t.Cleanup(func() {
		nodeUpdateConfirmTimeout, nodeUpdateConfirmPoll = origConfirmTimeout, origConfirmPoll
	})

	type confirmAttempt struct {
		run                 *deployRun
		workerOwned         bool
		disconnected        bool
		connClosedBeforeAck bool
		competing           bool
		acked               bool
		err                 error
	}

	rapid.Check(t, func(rt *rapid.T) {
		trialCtx, cancelTrial := context.WithCancel(t.Context())
		defer cancelTrial()

		hubVer := "v2-current"
		devHold := rapid.Bool().Draw(rt, "dev_hold")
		recState := rapid.SampledFrom([]string{"failed", "queued"}).Draw(rt, "rec_state")
		recTarget := rapid.SampledFrom([]string{"v1-older", hubVer}).Draw(rt, "rec_target")
		recPhase := ""
		if recState == "queued" {
			recPhase = rapid.SampledFrom([]string{"transferring", "waiting_idle", "draining", "switching", "restarting", "confirming"}).Draw(rt, "rec_phase")
		}
		recTxID := rapid.SampledFrom([]string{"", "tx-live"}).Draw(rt, "rec_tx")
		recAuto := rapid.Bool().Draw(rt, "rec_auto")
		recHot := rapid.Bool().Draw(rt, "rec_hot")
		recSH := !recHot && rapid.Bool().Draw(rt, "rec_sh")
		recRunners := rapid.IntRange(0, 3).Draw(rt, "rec_runners")

		infoVer := rapid.SampledFrom([]string{"v1-older", hubVer}).Draw(rt, "info_ver")
		sameInst := rapid.Bool().Draw(rt, "same_instance")
		confirmErr := rapid.Bool().Draw(rt, "confirm_err")
		peerSwitchedDuringConfirm := rapid.Bool().Draw(rt, "peer_switched_during_confirm")
		concurrentDeploy := rapid.Bool().Draw(rt, "concurrent_deploy")

		instID := proto.NodeInstanceID("inst-new")
		if sameInst {
			instID = "inst-prev"
		}
		caps := []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance}
		switch rapid.IntRange(0, 2).Draw(rt, "node_cap_mode") {
		case 0:
			caps = append(caps, nodeproto.SessionHost)
		case 1:
			caps = append(caps, nodeproto.NodeHotUpdate)
		}
		info := proto.NodeInfo{
			OS:                "linux",
			Arch:              "amd64",
			Version:           infoVer,
			NodeUpdate:        true,
			Protocol:          nodeproto.Version,
			Capabilities:      caps,
			Instance:          &proto.NodeInstance{ID: instID, PID: 202, StartedAt: time.Now().UTC()},
			Handover:          rapidDrawHandover(rt),
			RunnersBefore:     rapidDrawOptionalInt(rt, "node_runners_before"),
			RunnersReattached: rapidDrawOptionalInt(rt, "node_runners_reattached"),
		}
		initialRec := nodeDeployRecord{
			Target:           recTarget,
			From:             "v0-base",
			State:            recState,
			Phase:            recPhase,
			TransactionID:    recTxID,
			Error:            "prior error",
			Auto:             recAuto,
			HotUpdate:        recHot,
			RunnersBefore:    recRunners,
			SessionHost:      recSH,
			PreviousInstance: "inst-prev",
			At:               time.Now().UTC().Add(-time.Minute),
		}
		if recState == "queued" {
			initialRec.Error = ""
		}

		// Create an isolated fixture, machine, store, and peer pair per trial so a late
		// RPC from one iteration can never hit another iteration's handler or state.
		_, store, m, n, _, closeTrial := newReconnectTrialFixture(hubVer, devHold)
		n.target = infoVer
		origHandler := n.peer.OnRequest

		m.mu.Lock()
		m.info = info
		m.online = true
		peer := m.peer
		m.mu.Unlock()
		if err := m.saveDeployRecord(trialCtx, initialRec); err != nil {
			closeTrial()
			rt.Fatal(err)
		}

		var (
			confirmMu sync.Mutex
			workerRun *deployRun
			attempts  []confirmAttempt
		)
		defer func() {
			cancelTrial()
			m.mu.Lock()
			run := m.deployRun
			m.mu.Unlock()
			confirmMu.Lock()
			if run == nil {
				run = workerRun
			}
			confirmMu.Unlock()
			if run != nil {
				_ = m.waitDeploy(context.Background(), run)
			}
			closeTrial()
		}()

		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method != "node.update.confirm" {
				return origHandler(c, method, params)
			}
			m.mu.Lock()
			capturedRun := m.deployRun
			workerOwned := m.deploying && capturedRun != nil
			m.mu.Unlock()
			if workerOwned {
				confirmMu.Lock()
				if workerRun == nil {
					workerRun = capturedRun
				}
				confirmMu.Unlock()
			}
			attempt := confirmAttempt{
				run:         capturedRun,
				workerOwned: workerOwned,
			}
			if peerSwitchedDuringConfirm {
				m.mu.Lock()
				m.online = false
				m.mu.Unlock()
				attempt.disconnected = true
			}
			if concurrentDeploy && !workerOwned {
				// On synchronous reconciliation paths, the caller does not own m.deploying;
				// flipping it to true models a competing deploy starting during confirm.
				// On resumed post-commit worker paths, the worker already owns m.deploying,
				// so flipping it again does not start a second deploy.
				m.mu.Lock()
				m.deploying = true
				m.mu.Unlock()
				attempt.competing = true
			}
			if confirmErr {
				attempt.err = errors.New("confirm refused")
				confirmMu.Lock()
				attempts = append(attempts, attempt)
				confirmMu.Unlock()
				return nil, attempt.err
			}
			res, err := origHandler(c, method, params)
			select {
			case <-peer.Done():
				attempt.connClosedBeforeAck = true
			default:
			}
			attempt.err = err
			attempt.acked = err == nil && !attempt.connClosedBeforeAck
			confirmMu.Lock()
			attempts = append(attempts, attempt)
			confirmMu.Unlock()
			return res, err
		}

		m.nodeUpdateConnected(trialCtx, peer, info)

		// Capture the worker handle from either m.deployRun (if still running) or the
		// node.update.confirm handler (if the worker already finished and cleared m.deployRun).
		m.mu.Lock()
		run := m.deployRun
		m.mu.Unlock()
		confirmMu.Lock()
		if run == nil {
			run = workerRun
		}
		confirmMu.Unlock()
		if run != nil {
			_ = m.waitDeploy(trialCtx, run)
		}

		// Snapshot per-call confirm records after the worker finishes.
		confirmMu.Lock()
		gotAttempts := append([]confirmAttempt(nil), attempts...)
		if run == nil {
			run = workerRun
		}
		confirmMu.Unlock()

		var saved nodeDeployRecord
		found, err := store.Setting(trialCtx, m.deployRecordKey(), &saved)
		if err != nil || !found {
			rt.Fatalf("load saved record: found=%v err=%v", found, err)
		}

		// Transition invariants when saved moved to "succeeded":
		if saved.State == "succeeded" {
			if sameInst {
				rt.Fatalf("converged to succeeded on unreplaced previous instance: initial=%+v info=%+v saved=%+v", initialRec, info, saved)
			}
			if confirmErr {
				rt.Fatalf("converged to succeeded despite confirm refusal: initial=%+v info=%+v saved=%+v", initialRec, info, saved)
			}
			if run == nil {
				if peerSwitchedDuringConfirm || concurrentDeploy {
					rt.Fatalf("converged to succeeded despite peer disconnect or concurrent deploy: peerSwitched=%v concurrent=%v saved=%+v",
						peerSwitchedDuringConfirm, concurrentDeploy, saved)
				}
				for _, a := range gotAttempts {
					if a.workerOwned {
						rt.Fatalf("synchronous path saw worker-owned confirm attempt: attempt=%+v saved=%+v", a, saved)
					}
				}
			} else {
				// Resumed post-commit workers own m.deploying themselves and converge only
				// when the SAME worker-owned confirm call returned nil on an open connection
				// (not a lost reply).
				hasOwnedAck := false
				for _, a := range gotAttempts {
					if a.workerOwned && a.run == run && a.acked && !a.connClosedBeforeAck && a.err == nil {
						hasOwnedAck = true
						break
					}
				}
				if !hasOwnedAck {
					rt.Fatalf("resumed worker converged to succeeded without worker-owned acknowledged confirm: run=%p attempts=%+v saved=%+v",
						run, gotAttempts, saved)
				}
			}
			if recTarget != infoVer && (infoVer != hubVer || devHold) {
				rt.Fatalf("superseded convergence violated authoritative target or dev hold: infoVer=%q devHold=%v initial=%+v",
					infoVer, devHold, initialRec)
			}
			if recState == "queued" {
				if recPhase == "draining" || recPhase == "restarting" || recPhase == "confirming" || recPhase == "switching" {
					// Post-commit resume is only valid when replacementProcessReady passed on recTarget.
					if !replacementProcessReady(info, &initialRec, nil, peer, "") {
						rt.Fatalf("post-commit queued record converged without replacementProcessReady: initial=%+v info=%+v saved=%+v", initialRec, info, saved)
					}
				} else if !recAuto || recTxID != "" {
					rt.Fatalf("pre-commit queued convergence fired for non-auto or tx-bound record: initial=%+v saved=%+v", initialRec, saved)
				}
			}
			if recTarget != infoVer || (recState == "queued" && recPhase != "draining" && !isPostCommitPhase(recPhase)) {
				if !outOfBandConvergedHealthy(info, &initialRec) {
					rt.Fatalf("out-of-band convergence succeeded despite unhealthy info: initial=%+v info=%+v", initialRec, info)
				}
			}
			if recHot {
				if info.RunnersBefore == nil || info.RunnersReattached == nil ||
					*info.RunnersBefore < 0 || *info.RunnersBefore != *info.RunnersReattached ||
					*info.RunnersBefore < recRunners {
					rt.Fatalf("HotUpdate predecessor converged without valid non-dropping runner evidence: initial=%+v info=%+v", initialRec, info)
				}
			}
		}
	})
}

func TestReconnectConfirmOwnershipRegression(t *testing.T) {
	origConfirmTimeout, origConfirmPoll := nodeUpdateConfirmTimeout, nodeUpdateConfirmPoll
	nodeUpdateConfirmTimeout = 30 * time.Millisecond
	nodeUpdateConfirmPoll = 5 * time.Millisecond
	t.Cleanup(func() {
		nodeUpdateConfirmTimeout, nodeUpdateConfirmPoll = origConfirmTimeout, origConfirmPoll
	})

	t.Run("resumed switching worker owns deploy and converges on acknowledged confirm", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		h.cfg.HubVersion = "v2-current"
		h.cfg.AutoUpdateNodes = false
		h.cfg.DevelopmentHold = true
		n.target = "v1-older"
		origHandler := n.peer.OnRequest

		validDigest := sessionhost.DigestPrefix + strings.Repeat("a", 64)
		info := proto.NodeInfo{
			OS:           "linux",
			Arch:         "amd64",
			Version:      "v1-older",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-new", PID: 202, StartedAt: time.Now().UTC()},
			Handover: &sessionhost.Report{
				Generation:   1,
				Before:       2,
				Reattached:   2,
				DigestBefore: validDigest,
				DigestAfter:  validDigest,
				Outcome:      sessionhost.OutcomeCommitted,
			},
		}
		initialRec := nodeDeployRecord{
			Target:           "v1-older",
			From:             "v0-base",
			State:            "queued",
			Phase:            "switching",
			TransactionID:    "tx-live",
			Auto:             true,
			HotUpdate:        false,
			RunnersBefore:    1,
			SessionHost:      false,
			PreviousInstance: "inst-prev",
			At:               time.Now().UTC().Add(-time.Minute),
		}
		m.mu.Lock()
		m.info = info
		m.online = true
		peer := m.peer
		m.mu.Unlock()
		if err := m.saveDeployRecord(ctx, initialRec); err != nil {
			t.Fatal(err)
		}

		var (
			mu          sync.Mutex
			confirms    int
			workerOwned bool
			capturedRun *deployRun
			confirmAck  bool
		)
		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.confirm" {
				m.mu.Lock()
				run := m.deployRun
				owned := m.deploying && run != nil
				m.online = false
				m.mu.Unlock()
				res, err := origHandler(c, method, params)
				mu.Lock()
				confirms++
				workerOwned = owned
				if capturedRun == nil {
					capturedRun = run
				}
				confirmAck = err == nil
				mu.Unlock()
				return res, err
			}
			return origHandler(c, method, params)
		}

		m.nodeUpdateConnected(ctx, peer, info)

		m.mu.Lock()
		run := m.deployRun
		m.mu.Unlock()
		mu.Lock()
		if run == nil {
			run = capturedRun
		}
		mu.Unlock()
		if run == nil {
			t.Fatal("expected resumed post-commit deploy worker")
		}
		if err := m.waitDeploy(ctx, run); err != nil {
			t.Fatalf("waitDeploy = %v, want nil", err)
		}

		mu.Lock()
		gotConfirms, gotOwned, gotAck := confirms, workerOwned, confirmAck
		mu.Unlock()
		if gotConfirms != 1 || !gotOwned || !gotAck {
			t.Fatalf("confirms=%d workerOwned=%v ack=%v, want 1/true/true", gotConfirms, gotOwned, gotAck)
		}
		var saved nodeDeployRecord
		found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
		if err != nil || !found || saved.State != "succeeded" || saved.Phase != "" || saved.TransactionID != "" {
			t.Fatalf("saved = %+v (found=%v err=%v), want succeeded with cleared phase/tx", saved, found, err)
		}
	})

	t.Run("resumed switching worker stays failed when confirm is refused", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		store := newMemStore()
		h.opts.Store = store
		h.cfg.HubVersion = "v2-current"
		h.cfg.AutoUpdateNodes = false
		h.cfg.DevelopmentHold = true
		n.target = "v1-older"
		origHandler := n.peer.OnRequest

		info := proto.NodeInfo{
			OS:           "linux",
			Arch:         "amd64",
			Version:      "v1-older",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-new", PID: 202, StartedAt: time.Now().UTC()},
		}
		initialRec := nodeDeployRecord{
			Target:           "v1-older",
			From:             "v0-base",
			State:            "queued",
			Phase:            "switching",
			TransactionID:    "tx-live",
			Auto:             true,
			RunnersBefore:    1,
			PreviousInstance: "inst-prev",
			At:               time.Now().UTC().Add(-time.Minute),
		}
		m.mu.Lock()
		m.info = info
		m.online = true
		peer := m.peer
		m.mu.Unlock()
		if err := m.saveDeployRecord(ctx, initialRec); err != nil {
			t.Fatal(err)
		}

		var (
			mu          sync.Mutex
			confirms    int
			workerOwned bool
			capturedRun *deployRun
		)
		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.confirm" {
				m.mu.Lock()
				run := m.deployRun
				owned := m.deploying && run != nil
				m.mu.Unlock()
				mu.Lock()
				confirms++
				workerOwned = workerOwned || owned
				if capturedRun == nil {
					capturedRun = run
				}
				mu.Unlock()
				return nil, errors.New("confirm refused")
			}
			return origHandler(c, method, params)
		}

		m.nodeUpdateConnected(ctx, peer, info)

		m.mu.Lock()
		run := m.deployRun
		m.mu.Unlock()
		mu.Lock()
		if run == nil {
			run = capturedRun
		}
		mu.Unlock()
		if run == nil {
			t.Fatal("expected resumed post-commit deploy worker")
		}
		if err := m.waitDeploy(ctx, run); err == nil {
			t.Fatal("waitDeploy = nil, want failure on refused confirm")
		}
		mu.Lock()
		gotConfirms, gotOwned := confirms, workerOwned
		mu.Unlock()
		if gotConfirms == 0 || !gotOwned {
			t.Fatalf("confirms=%d workerOwned=%v, want >=1/true", gotConfirms, gotOwned)
		}
		var saved nodeDeployRecord
		found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
		if err != nil || !found || saved.State != "failed" || !strings.Contains(saved.Error, "confirm refused") {
			t.Fatalf("saved = %+v (found=%v err=%v), want failed with confirm refusal", saved, found, err)
		}
	})

	t.Run("resumed switching worker stays failed when connection drops before confirm ack", func(t *testing.T) {
		ctx := t.Context()
		_, store, m, n, dropPeer, closeConn := newReconnectTrialFixture("v2-current", true)
		defer closeConn()
		n.target = "v1-older"
		origHandler := n.peer.OnRequest

		info := proto.NodeInfo{
			OS:           "linux",
			Arch:         "amd64",
			Version:      "v1-older",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-new", PID: 202, StartedAt: time.Now().UTC()},
		}
		initialRec := nodeDeployRecord{
			Target:           "v1-older",
			From:             "v0-base",
			State:            "queued",
			Phase:            "switching",
			TransactionID:    "tx-live",
			Auto:             true,
			RunnersBefore:    1,
			PreviousInstance: "inst-prev",
			At:               time.Now().UTC().Add(-time.Minute),
		}
		m.mu.Lock()
		m.info = info
		m.online = true
		peer := m.peer
		m.mu.Unlock()
		if err := m.saveDeployRecord(ctx, initialRec); err != nil {
			t.Fatal(err)
		}

		var (
			mu          sync.Mutex
			confirms    int
			workerOwned bool
			capturedRun *deployRun
		)
		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.confirm" {
				m.mu.Lock()
				run := m.deployRun
				owned := m.deploying && run != nil
				m.online = false
				m.mu.Unlock()
				mu.Lock()
				confirms++
				workerOwned = workerOwned || owned
				if capturedRun == nil {
					capturedRun = run
				}
				mu.Unlock()
				// Drop the underlying transport before returning so the RPC reply is
				// genuinely lost instead of returning a synthetic error response.
				go dropPeer()
				<-peer.Done()
				return origHandler(c, method, params)
			}
			return origHandler(c, method, params)
		}

		m.nodeUpdateConnected(ctx, peer, info)

		m.mu.Lock()
		run := m.deployRun
		m.mu.Unlock()
		mu.Lock()
		if run == nil {
			run = capturedRun
		}
		mu.Unlock()
		if run == nil {
			t.Fatal("expected resumed post-commit deploy worker")
		}
		if err := m.waitDeploy(ctx, run); err == nil {
			t.Fatal("waitDeploy = nil, want failure when peer disconnected before confirm ack")
		}
		mu.Lock()
		gotConfirms, gotOwned := confirms, workerOwned
		mu.Unlock()
		if gotConfirms != 1 || !gotOwned {
			t.Fatalf("confirms=%d workerOwned=%v, want 1/true", gotConfirms, gotOwned)
		}
		var saved nodeDeployRecord
		found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
		offlineMsg := i18n.Err("devices-deploy.not_confirmed_offline").Error()
		if err != nil || !found || saved.State != "failed" || !strings.Contains(saved.Error, offlineMsg) {
			t.Fatalf("saved = %+v (found=%v err=%v), want failed containing %q", saved, found, err, offlineMsg)
		}
	})

	t.Run("synchronous failed cleanup refuses to converge on peer loss or competing deploy", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*Machine)
		}{
			{
				name: "peer_disconnected_during_confirm",
				mutate: func(m *Machine) {
					m.mu.Lock()
					m.online = false
					m.mu.Unlock()
				},
			},
			{
				name: "competing_deploy_started_during_confirm",
				mutate: func(m *Machine) {
					m.mu.Lock()
					m.deploying = true
					m.mu.Unlock()
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := t.Context()
				h, m, n, _ := linkedDeployFixture(t, kindLink)
				store := newMemStore()
				h.opts.Store = store
				h.cfg.HubVersion = "v2-current"
				h.cfg.AutoUpdateNodes = false
				n.target = "v2-current"
				origHandler := n.peer.OnRequest

				makeSessionHostNode(m, "inst-new", 0)
				m.mu.Lock()
				m.info.Version = "v2-current"
				m.info.Handover = nil
				info, peer := m.info, m.peer
				m.mu.Unlock()

				staleErr := "older failure"
				if err := m.saveDeployRecord(ctx, nodeDeployRecord{
					Target:           "v1-older",
					State:            "failed",
					Error:            staleErr,
					SessionHost:      true,
					PreviousInstance: "inst-old",
					At:               time.Now().UTC().Add(-time.Minute),
				}); err != nil {
					t.Fatal(err)
				}

				var (
					mu       sync.Mutex
					confirms int
					injected bool
					ownedAny bool
					origErr  error
				)
				n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
					if method == "node.update.confirm" {
						m.mu.Lock()
						owned := m.deploying && m.deployRun != nil
						m.mu.Unlock()
						tc.mutate(m)
						res, err := origHandler(c, method, params)
						mu.Lock()
						confirms++
						injected = true
						ownedAny = ownedAny || owned
						origErr = err
						mu.Unlock()
						return res, err
					}
					return origHandler(c, method, params)
				}

				m.nodeUpdateConnected(ctx, peer, info)

				mu.Lock()
				gotConfirms, gotInjected, gotOwned, gotOrigErr := confirms, injected, ownedAny, origErr
				mu.Unlock()
				if gotConfirms != 1 || !gotInjected || gotOwned || gotOrigErr != nil {
					t.Fatalf("confirms=%d injected=%v owned=%v origErr=%v, want 1/true/false/<nil>",
						gotConfirms, gotInjected, gotOwned, gotOrigErr)
				}
				var saved nodeDeployRecord
				found, err := store.Setting(ctx, m.deployRecordKey(), &saved)
				if err != nil || !found || saved.State != "failed" || saved.Error != staleErr {
					t.Fatalf("saved = %+v (found=%v err=%v), want failed preserved", saved, found, err)
				}
			})
		}
	})
}

func TestAutoConvergeAlreadyRunningTargetRapid(t *testing.T) {
	h, m, n, _ := linkedDeployFixture(t, kindLink)
	store := newMemStore()
	h.opts.Store = store

	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()

		targetVer := "v2-target"
		h.mu.Lock()
		h.cfg.HubVersion = targetVer
		h.cfg.DevelopmentHold = rapid.Bool().Draw(rt, "dev_hold")
		devHold := h.cfg.DevelopmentHold
		h.mu.Unlock()

		auto := rapid.Bool().Draw(rt, "auto")
		resuming := rapid.Bool().Draw(rt, "resuming")
		phase := rapid.SampledFrom([]string{"transferring", "waiting_idle", "switching", "draining", "restarting", "confirming"}).Draw(rt, "phase")
		txID := rapid.SampledFrom([]string{"", "tx-live"}).Draw(rt, "tx_id")
		beginSent := rapid.Bool().Draw(rt, "begin_sent")
		commitSent := rapid.Bool().Draw(rt, "commit_sent")
		priorHot := rapid.Bool().Draw(rt, "prior_hot")
		priorSH := !priorHot && rapid.Bool().Draw(rt, "prior_sh")
		priorRunners := rapid.IntRange(0, 3).Draw(rt, "prior_runners")

		refreshedVer := rapid.SampledFrom([]string{"v1-old", targetVer}).Draw(rt, "refreshed_ver")
		sameBaseline := rapid.Bool().Draw(rt, "same_baseline")
		peerSwitchesBeforeConfirm := rapid.Bool().Draw(rt, "peer_switches_before_confirm")
		confirmFails := rapid.Bool().Draw(rt, "confirm_fails")

		instID := proto.NodeInstanceID("inst-new")
		if sameBaseline {
			instID = "inst-baseline"
		}
		caps := []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance}
		switch rapid.IntRange(0, 2).Draw(rt, "node_cap_mode") {
		case 0:
			caps = append(caps, nodeproto.SessionHost)
		case 1:
			caps = append(caps, nodeproto.NodeHotUpdate)
		}
		refreshedInfo := proto.NodeInfo{
			OS:                "linux",
			Arch:              "amd64",
			Version:           refreshedVer,
			NodeUpdate:        true,
			Protocol:          nodeproto.Version,
			Capabilities:      caps,
			Instance:          &proto.NodeInstance{ID: instID, PID: 303, StartedAt: time.Now().UTC()},
			Handover:          rapidDrawHandover(rt),
			RunnersBefore:     rapidDrawOptionalInt(rt, "refreshed_runners_before"),
			RunnersReattached: rapidDrawOptionalInt(rt, "refreshed_runners_reattached"),
		}

		m.mu.Lock()
		m.online = true
		m.info = proto.NodeInfo{
			OS:           "linux",
			Arch:         "amd64",
			Version:      "v1-old",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: caps,
			Instance:     &proto.NodeInstance{ID: "inst-baseline", PID: 101, StartedAt: time.Now().UTC()},
		}
		peer := m.peer
		m.mu.Unlock()

		n.peer.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case "node.info":
				if peerSwitchesBeforeConfirm {
					m.mu.Lock()
					m.online = false
					m.mu.Unlock()
				}
				return refreshedInfo, nil
			case "node.update.confirm":
				if confirmFails {
					return nil, errors.New("confirm refused: handover incomplete")
				}
				return map[string]any{"ok": true}, nil
			default:
				return nil, errors.New("unexpected method " + method)
			}
		}

		rec := nodeDeployRecord{
			Target:           targetVer,
			From:             "v1-old",
			State:            "queued",
			Phase:            phase,
			TransactionID:    txID,
			Auto:             auto,
			HotUpdate:        priorHot,
			RunnersBefore:    priorRunners,
			SessionHost:      priorSH,
			PreviousInstance: "inst-baseline",
			baselineInstance: "inst-baseline",
			beginSent:        beginSent,
			commitSent:       commitSent,
			At:               time.Now().UTC(),
		}

		err := m.convergeAlreadyRunningTarget(ctx, &rec, &alreadyRunsTargetError{
			peer:  peer,
			cause: errors.New(nodeupdate.AlreadyRunsTargetMessage),
		}, resuming)

		if err == nil {
			if !auto || hasCommittedInstallIntent(rec, resuming) {
				rt.Fatalf("convergeAlreadyRunningTarget succeeded for manual or committed intent: rec=%+v resuming=%v", rec, resuming)
			}
			if devHold || refreshedVer != targetVer || sameBaseline || peerSwitchesBeforeConfirm || confirmFails {
				rt.Fatalf("convergeAlreadyRunningTarget violated fail-closed guard: devHold=%v refreshedVer=%q sameBaseline=%v peerSwitched=%v confirmFails=%v",
					devHold, refreshedVer, sameBaseline, peerSwitchesBeforeConfirm, confirmFails)
			}
			if !outOfBandConvergedHealthy(refreshedInfo, &rec) {
				rt.Fatalf("convergeAlreadyRunningTarget succeeded despite unhealthy info: info=%+v rec=%+v", refreshedInfo, rec)
			}
			if priorHot && (refreshedInfo.RunnersBefore == nil || refreshedInfo.RunnersReattached == nil ||
				*refreshedInfo.RunnersBefore < 0 || *refreshedInfo.RunnersBefore != *refreshedInfo.RunnersReattached ||
				*refreshedInfo.RunnersBefore < priorRunners) {
				rt.Fatalf("convergeAlreadyRunningTarget succeeded without HotUpdate runner evidence: info=%+v rec=%+v", refreshedInfo, rec)
			}
			if !rec.convergedNoOp {
				rt.Fatalf("convergeAlreadyRunningTarget succeeded without marking convergedNoOp")
			}
		} else if confirmFails && auto && !hasCommittedInstallIntent(rec, resuming) &&
			!devHold && refreshedVer == targetVer && !sameBaseline && !peerSwitchesBeforeConfirm &&
			outOfBandConvergedHealthy(refreshedInfo, &rec) {
			if !strings.Contains(err.Error(), "confirm refused: handover incomplete") {
				rt.Fatalf("confirm refusal error was swallowed: got %v", err)
			}
		}
	})
}
