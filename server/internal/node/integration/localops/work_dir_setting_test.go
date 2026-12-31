package localops_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func startWorkDirNode(t *testing.T, home, state string) (*rpc.Peer, func()) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PERSONA_HOME", state)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
	_ = os.Unsetenv(identity.WorkDirEnv)
	_ = os.Unsetenv("JARVIS_WORK_DIR")

	n, err := node.New("0.15.0-test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	nodeEnd, mgrEnd := net.Pipe()
	serveErr := make(chan error, 1)
	go func() { serveErr <- n.Serve(ctx, nodeEnd, nodeEnd, nil) }()

	manager := rpc.New("manager", mgrEnd)
	manager.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	go func() { _ = manager.Serve(ctx, mgrEnd) }()
	cleanup := func() {
		cancel()
		_ = mgrEnd.Close()
		_ = nodeEnd.Close()
		<-serveErr
	}
	return manager, cleanup
}

func TestWorkDirDegradedStartupRefusesWorkspacesAndRecovers(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		payload  func(base string) []byte
		wantCode proto.WorkDirErrorCode
	}{
		{
			name: "missing directory",
			payload: func(b string) []byte {
				raw, _ := json.Marshal(map[string]string{"path": filepath.Join(b, "missing-work")})
				return raw
			},
			wantCode: proto.WorkDirErrNotFound,
		},
		{
			name:     "corrupt json",
			payload:  func(string) []byte { return []byte("{corrupt") },
			wantCode: proto.WorkDirErrInvalidConfig,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(base, tc.name)
			home := filepath.Join(root, "home")
			state := filepath.Join(home, ".persona")
			if err := os.MkdirAll(state, 0o700); err != nil {
				t.Fatal(err)
			}
			cfgPath := filepath.Join(state, identity.WorkDirSettingFile)
			if err := os.WriteFile(cfgPath, tc.payload(root), 0o600); err != nil {
				t.Fatal(err)
			}

			// 1. Node must still start so the owner can inspect error_code and reset remotely.
			peer, stop := startWorkDirNode(t, home, state)
			var st proto.MachineWorkDirState
			if err := peer.Call(context.Background(), proto.MethodMachineWorkDirGet, struct{}{}, &st); err != nil {
				stop()
				t.Fatalf("machine.work_dir.get: %v", err)
			}
			if st.Source != proto.WorkDirSourceSetting || st.Effective != "" || st.Pending != "" || st.ErrorCode != tc.wantCode {
				stop()
				t.Fatalf("degraded get = %+v, want source=setting effective=\"\" pending=\"\" error_code=%q", st, tc.wantCode)
			}

			// 2. Creating a managed scratch workspace must fail closed instead of falling back to state.
			var scratchReply map[string]any
			if err := peer.Call(context.Background(), nodeproto.MethodWorkspaceScratchPrepare, nodeproto.ScratchWorkspaceRequest{TodoID: "todo_degraded1"}, &scratchReply); err == nil {
				stop()
				t.Fatalf("scratch prepare unexpectedly succeeded in degraded mode: %v", scratchReply)
			}
			if _, err := os.Stat(filepath.Join(state, "scratch", "todo_degraded1")); !os.IsNotExist(err) {
				stop()
				t.Fatalf("degraded scratch prepare fell back to state dir: %v", err)
			}

			// 3. Remote reset clears work-dir.json and reports pending=state.
			var resetSt proto.MachineWorkDirState
			if err := peer.Call(context.Background(), proto.MethodMachineWorkDirSet, proto.MachineWorkDirSetParams{Path: ""}, &resetSt); err != nil {
				stop()
				t.Fatalf("machine.work_dir.set(\"\"): %v", err)
			}
			if resetSt.Pending != state {
				stop()
				t.Fatalf("reset pending = %q, want %q", resetSt.Pending, state)
			}
			stop()

			// 4. Restart recovers cleanly to default.
			peer2, stop2 := startWorkDirNode(t, home, state)
			defer stop2()
			var recovered proto.MachineWorkDirState
			if err := peer2.Call(context.Background(), proto.MethodMachineWorkDirGet, struct{}{}, &recovered); err != nil {
				t.Fatalf("recovered get: %v", err)
			}
			if recovered.Source != proto.WorkDirSourceDefault || recovered.Effective != state || recovered.Pending != "" || recovered.ErrorCode != "" {
				t.Fatalf("recovered state = %+v, want default effective=%q", recovered, state)
			}
		})
	}
}

func TestWorkDirOffLimitsSavedDegradesAndEnvFails(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	t.Run("saved path degrades and recovers", func(t *testing.T) {
		root := filepath.Join(base, "saved")
		home := filepath.Join(root, "home")
		state := filepath.Join(home, ".persona")
		secret := filepath.Join(home, ".ssh")
		for _, dir := range []string{state, secret} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(secret, identity.WorkDirMarkerFile), []byte("persona-work-root\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(map[string]string{"path": secret})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(state, identity.WorkDirSettingFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}

		// 1. The node still starts degraded so the remote recovery API stays reachable.
		peer, stop := startWorkDirNode(t, home, state)
		var st proto.MachineWorkDirState
		if err := peer.Call(context.Background(), proto.MethodMachineWorkDirGet, struct{}{}, &st); err != nil {
			stop()
			t.Fatalf("machine.work_dir.get: %v", err)
		}
		if st.Source != proto.WorkDirSourceSetting || st.Effective != "" || st.Pending != "" || st.ErrorCode != proto.WorkDirErrInvalidPath {
			stop()
			t.Fatalf("degraded get = %+v, want source=setting effective=\"\" error_code=%q", st, proto.WorkDirErrInvalidPath)
		}

		// 2. Remote reset clears work-dir.json and reports pending=state.
		var reset proto.MachineWorkDirState
		if err := peer.Call(context.Background(), proto.MethodMachineWorkDirSet, proto.MachineWorkDirSetParams{Path: ""}, &reset); err != nil {
			stop()
			t.Fatalf("machine.work_dir.set(\"\"): %v", err)
		}
		if reset.Pending != state {
			stop()
			t.Fatalf("reset pending = %q, want %q", reset.Pending, state)
		}
		stop()

		// 3. Restart recovers cleanly to default.
		peer2, stop2 := startWorkDirNode(t, home, state)
		defer stop2()
		var recovered proto.MachineWorkDirState
		if err := peer2.Call(context.Background(), proto.MethodMachineWorkDirGet, struct{}{}, &recovered); err != nil {
			t.Fatalf("recovered get: %v", err)
		}
		if recovered.Source != proto.WorkDirSourceDefault || recovered.Effective != state || recovered.Pending != "" || recovered.ErrorCode != "" {
			t.Fatalf("recovered state = %+v, want default effective=%q", recovered, state)
		}
	})

	t.Run("environment path fails node.New", func(t *testing.T) {
		root := filepath.Join(base, "env")
		home := filepath.Join(root, "home")
		state := filepath.Join(home, ".persona")
		secret := filepath.Join(home, ".ssh")
		for _, dir := range []string{state, secret} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("PERSONA_HOME", state)
		t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
		_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
		_ = os.Unsetenv("JARVIS_WORK_DIR")
		t.Setenv(identity.WorkDirEnv, secret)
		if _, err := node.New("0.15.0-test"); err == nil {
			t.Fatal("node.New accepted off-limits PERSONA_WORK_DIR")
		}
	})
}
