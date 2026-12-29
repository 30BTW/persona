package devices

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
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
