package agentexec_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestRapidDynamicModelInvokerAdmissionNeverCrossesRuntime generates independent
// capability and revocation states for several runtimes. A selected runtime may
// use only its own live pair; family-only lookup is the sole path allowed to
// choose among descriptors sharing an alias.
func TestRapidDynamicModelInvokerAdmissionNeverCrossesRuntime(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 4).Draw(rt, "runtimeCount")
		type driverState struct {
			runtime string
			valid   bool
		}
		states := make([]driverState, 0, n)
		valid := map[string]bool{}
		var registry agentexec.Registry

		for i := 0; i < n; i++ {
			runtime := fmt.Sprintf("ext.acme.r%d", i)
			invocation := rapid.Bool().Draw(rt, runtime+" invocation")
			modelRun := rapid.Bool().Draw(rt, runtime+" modelRun")
			descriptorPresent := rapid.Bool().Draw(rt, runtime+" descriptorPresent")
			invokerPresent := rapid.Bool().Draw(rt, runtime+" invokerPresent")
			revokeDescriptor := rapid.Bool().Draw(rt, runtime+" revokeDescriptor")
			revokeInvoker := rapid.Bool().Draw(rt, runtime+" revokeInvoker")

			desc := dynamicModelDescriptor(runtime, invocation, modelRun)
			desc.Presentation.Aliases = []string{"shared-agent"}
			key := agentexec.AdapterKey{Family: agentexec.Family(runtime), Protocol: agentexec.ProtocolCLI}
			if descriptorPresent {
				handle, err := registry.Descriptors.RegisterDynamic(key, desc)
				if err != nil {
					rt.Fatalf("register descriptor %s: %v", runtime, err)
				}
				if revokeDescriptor && !registry.Descriptors.Unregister(handle) {
					rt.Fatalf("revoke descriptor %s failed", runtime)
				}
			}
			if invokerPresent {
				handle, err := registry.ModelInvokers.RegisterDynamic(key, invoker{})
				if err != nil {
					rt.Fatalf("register invoker %s: %v", runtime, err)
				}
				if revokeInvoker && !registry.ModelInvokers.Unregister(handle) {
					rt.Fatalf("revoke invoker %s failed", runtime)
				}
			}
			ok := descriptorPresent && invokerPresent && invocation && modelRun && !revokeDescriptor && !revokeInvoker
			states = append(states, driverState{runtime: runtime, valid: ok})
			valid[runtime] = ok
		}

		for _, state := range states {
			_, _, key, ok := agentexec.LookupDynamicModelInvoker(&registry, state.runtime, "shared-agent")
			if ok != state.valid {
				rt.Fatalf("runtime %s admission = %v, want %v (key %v)", state.runtime, ok, state.valid, key)
			}
			if ok && key.Family != agentexec.Family(state.runtime) {
				rt.Fatalf("runtime %s selected different key %v", state.runtime, key)
			}
		}
		if _, _, key, ok := agentexec.LookupDynamicModelInvoker(&registry, "ext.acme.absent", "shared-agent"); ok {
			rt.Fatalf("absent runtime selected key %v through family fallback", key)
		}

		anyValid := false
		for _, state := range states {
			anyValid = anyValid || state.valid
		}
		_, _, key, ok := agentexec.LookupDynamicModelInvoker(&registry, "", "shared-agent")
		if ok != anyValid {
			rt.Fatalf("family-only admission = %v, want %v", ok, anyValid)
		}
		if ok && !valid[string(key.Family)] {
			rt.Fatalf("family-only lookup selected invalid key %v", key)
		}
	})
}

type stubDynamicInvoker struct {
	mu       sync.Mutex
	lastCtx  context.Context
	lastReq  agentexec.ModelInvokeRequest
	calls    int
	response proto.ModelRunAnswer
}

func (s *stubDynamicInvoker) Invoke(ctx context.Context, req agentexec.ModelInvokeRequest) (proto.ModelRunAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.lastCtx = ctx
	s.lastReq = req
	return s.response, nil
}

func TestRapidInvokeDynamicModelInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var r agentexec.Registry
		inv := &stubDynamicInvoker{response: proto.ModelRunAnswer{Model: "dyn", Text: "ok"}}
		registered := rapid.Bool().Draw(rt, "registered")
		if registered {
			key := agentexec.AdapterKey{Family: "ext.test.dyn", Protocol: agentexec.ProtocolCLI}
			if _, err := r.Descriptors.RegisterDynamic(key, dynamicModelDescriptor("ext.test.dyn", true, true)); err != nil {
				rt.Fatal(err)
			}
			if _, err := r.ModelInvokers.RegisterDynamic(key, inv); err != nil {
				rt.Fatal(err)
			}
		}

		withDeadline := rapid.Bool().Draw(rt, "withDeadline")
		ctx := context.Background()
		if withDeadline {
			ms := rapid.IntRange(-50, 5000).Draw(rt, "deadlineMS")
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, time.Now().Add(time.Duration(ms)*time.Millisecond))
			defer cancel()
		}

		effort := rapid.SampledFrom([]string{"", "auto", "high", "low", "invalid"}).Draw(rt, "effort")
		hasOrch := rapid.Bool().Draw(rt, "hasOrch")
		params := proto.ModelRunParams{
			Launcher: "dyn",
			Model:    "dyn-m",
			Prompt:   "hello",
			Effort:   effort,
		}
		if hasOrch {
			params.Orchestrator = &proto.OrchestratorConfig{Planner: "gemini-pro"}
		}

		driver, desc, _, handled := agentexec.LookupDynamicModelInvoker(&r, "ext.test.dyn", "dyn")
		var ans proto.ModelRunAnswer
		var err error
		if handled {
			ans, err = agentexec.InvokeDynamicModel(ctx, driver, desc, agentexec.ModelInvokeRequest{Params: params})
		}
		if !registered {
			if handled || err != nil {
				rt.Fatalf("unregistered InvokeDynamicModel = (handled=%v, err=%v), want (false, nil)", handled, err)
			}
			return
		}
		if !handled {
			rt.Fatal("registered InvokeDynamicModel returned handled=false")
		}
		validEffort := effort == "" || effort == "auto" || effort == "high"
		wantErr := hasOrch || !validEffort
		if (err != nil) != wantErr {
			rt.Fatalf("InvokeDynamicModel(hasOrch=%v effort=%q) err=%v, wantErr=%v", hasOrch, effort, err, wantErr)
		}
		if !wantErr {
			if ans.Text != "ok" || inv.calls != 1 || inv.lastCtx == nil {
				rt.Fatalf("successful InvokeDynamicModel got ans=%+v calls=%d ctx=%v", ans, inv.calls, inv.lastCtx)
			}
			if withDeadline && inv.lastReq.Params.TimeoutMS < 1 {
				rt.Fatalf("deadline TimeoutMS = %d, want >= 1", inv.lastReq.Params.TimeoutMS)
			}
		} else if inv.calls != 0 {
			rt.Fatalf("rejected InvokeDynamicModel still invoked driver (%d calls)", inv.calls)
		}
	})
}
