package cachemonitor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func assertNoJSONLeak(t *testing.T, raw []byte, values ...string) {
	t.Helper()
	text := string(raw)
	for _, value := range values {
		if value == "" {
			continue
		}
		if strings.Contains(text, value) {
			t.Fatalf("view leaked %q: %s", value, text)
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			continue
		}
		escaped := strings.Trim(string(encoded), `"`)
		if escaped != value && strings.Contains(text, escaped) {
			t.Fatalf("view leaked escaped %q: %s", value, text)
		}
	}
}

func waitForWorkers(t *testing.T, wg *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("timed out waiting for concurrent workers")
	}
}

func TestProgramHubContractRedactionAndActionFallback(t *testing.T) {
	const machineID = "team.host-01_usage"
	config, err := json.Marshal(map[string]string{"usage_machine": machineID})
	if err != nil {
		t.Fatal(err)
	}
	host := exttest.StartWith(t, Manifest, exttest.Serve(t, Program()), func(p *wire.InitializeParams) {
		p.Config = config
	})
	var seen, mismatches atomic.Int64
	host.Answer("machines.usage_snapshot", func(raw json.RawMessage) (any, error) {
		var params wire.MachineUsageParams
		if err := json.Unmarshal(raw, &params); err != nil {
			mismatches.Add(1)
			return nil, err
		}
		seen.Add(1)
		if params.MachineID != machineID {
			mismatches.Add(1)
		}
		return nil, &ext.Error{Code: "usage_unavailable", Message: "failed to read /srv/example/usage.db at https://usage.example.com/private secret=example"}
	})
	var failed wire.View
	if err := host.Call("ui.render", wire.UIParams{Contribution: PageID, Locale: "en"}, &failed); err != nil {
		t.Fatalf("render on hub error: %v", err)
	}
	failedRaw := mustCheckView(t, &failed)
	if failed.Sections[0].Items[0].Text != messages["en"]["unavailable"] {
		t.Fatalf("hub error text = %q, want unavailable", failed.Sections[0].Items[0].Text)
	}
	assertNoJSONLeak(t, failedRaw, machineID, "/srv/example", "usage.example.com", "secret=example", "failed to read")
	if seen.Load() != 1 || mismatches.Load() != 0 {
		t.Fatalf("first hub call seen=%d mismatches=%d", seen.Load(), mismatches.Load())
	}

	gap := int64(60_000)
	snapshot := wire.MachineUsageSnapshot{
		AsOf: time.Now().UTC(),
		Entries: []wire.MachineUsageEntry{
			{Engine: "codex", Model: "gpt-5", AgeMs: 1000, GapMs: &gap, Input: 100, CacheRead: 900},
		},
	}
	host.Answer("machines.usage_snapshot", func(raw json.RawMessage) (any, error) {
		var params wire.MachineUsageParams
		if err := json.Unmarshal(raw, &params); err != nil {
			mismatches.Add(1)
			return nil, err
		}
		seen.Add(1)
		if params.MachineID != machineID {
			mismatches.Add(1)
		}
		return snapshot, nil
	})
	var okView wire.View
	if err := host.Call("ui.render", wire.UIParams{Contribution: PageID, Locale: "en"}, &okView); err != nil {
		t.Fatalf("render with snapshot: %v", err)
	}
	okRaw := mustCheckView(t, &okView)
	if okView.Sections[0].Items[0].Value != "90.0%" {
		t.Fatalf("summary value = %q, want 90.0%%", okView.Sections[0].Items[0].Value)
	}
	assertNoJSONLeak(t, okRaw, machineID)

	var cardRes wire.ActionResult
	if err := host.Call("ui.action", wire.UIParams{Contribution: OverviewID, Locale: "en", Action: "detail"}, &cardRes); err != nil {
		t.Fatalf("overview action fallback: %v", err)
	}
	if cardRes.View == nil {
		t.Fatal("overview action returned no view")
	}
	mustCheckView(t, cardRes.View)
	if cardRes.View.Title != messages["en"]["overview"] || cardRes.View.State != "24h" || cardRes.View.Tabs != nil {
		t.Fatalf("overview fallback view = %+v", cardRes.View)
	}
	if seen.Load() != 3 || mismatches.Load() != 0 {
		t.Fatalf("hub calls seen=%d mismatches=%d", seen.Load(), mismatches.Load())
	}
}

func TestProgramPermissionAndMachineGating(t *testing.T) {
	t.Run("ungranted renders review access without calling hub", func(t *testing.T) {
		host := exttest.StartWith(t, Manifest, exttest.Serve(t, Program()), func(p *wire.InitializeParams) {
			p.Config = json.RawMessage(`{"usage_machine":"team/host"}`)
			p.Granted = wire.Permissions{}
		})
		var calls atomic.Int64
		host.Answer("machines.usage_snapshot", func(json.RawMessage) (any, error) {
			calls.Add(1)
			return wire.MachineUsageSnapshot{}, nil
		})
		var page wire.View
		if err := host.Call("ui.render", wire.UIParams{Contribution: PageID, Locale: "en"}, &page); err != nil {
			t.Fatal(err)
		}
		mustCheckView(t, &page)
		if page.Sections[0].Items[0].Text != messages["en"]["review_access"] {
			t.Fatalf("page text = %q", page.Sections[0].Items[0].Text)
		}
		var card wire.View
		if err := host.Call("ui.render", wire.UIParams{Contribution: OverviewID, Locale: "en"}, &card); err != nil {
			t.Fatal(err)
		}
		mustCheckView(t, &card)
		if card.Title != messages["en"]["overview"] || card.Sections[0].Items[0].Text != messages["en"]["review_access"] {
			t.Fatalf("card = %+v", card)
		}
		if calls.Load() != 0 {
			t.Fatalf("ungranted program called the hub %d times", calls.Load())
		}
	})

	for _, config := range []json.RawMessage{
		json.RawMessage(`{}`),
		json.RawMessage(`{"usage_machine":"   "}`),
		json.RawMessage(`{"usage_machine":"\t\n"}`),
	} {
		t.Run("no machine "+string(config), func(t *testing.T) {
			host := exttest.StartWith(t, Manifest, exttest.Serve(t, Program()), func(p *wire.InitializeParams) {
				p.Config = config
			})
			var calls atomic.Int64
			host.Answer("machines.usage_snapshot", func(json.RawMessage) (any, error) {
				calls.Add(1)
				return wire.MachineUsageSnapshot{}, nil
			})
			var v wire.View
			if err := host.Call("ui.render", wire.UIParams{Contribution: PageID, Locale: "en"}, &v); err != nil {
				t.Fatal(err)
			}
			mustCheckView(t, &v)
			if v.Sections[0].Items[0].Text != messages["en"]["choose_machine"] {
				t.Fatalf("text = %q, want choose_machine", v.Sections[0].Items[0].Text)
			}
			if calls.Load() != 0 {
				t.Fatalf("program without machine called the hub %d times", calls.Load())
			}
		})
	}
}

func TestProgramInitErrorPreservesConfig(t *testing.T) {
	prog := Program()
	ctx := t.Context()
	valid := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{"usage_machine":"team/host"}`),
		Granted: wire.Permissions{Hub: []string{"machines.usage.read"}},
	}}
	if _, err := prog.Init(ctx, valid, nil); err != nil {
		t.Fatalf("valid init: %v", err)
	}
	invalid := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{"usage_machine":123}`),
		Granted: wire.Permissions{Hub: []string{"machines.usage.read"}},
	}}
	if _, err := prog.Init(ctx, invalid, nil); err == nil {
		t.Fatal("invalid config init unexpectedly succeeded")
	}
	req := &ext.UIRequest{UIParams: wire.UIParams{Contribution: PageID, Locale: "en"}}
	v, err := prog.UI[PageID].Render(ctx, req)
	if err != nil {
		t.Fatalf("render after invalid init: %v", err)
	}
	mustCheckView(t, v)
	if v.Sections[0].Items[0].Text != messages["en"]["unavailable"] {
		t.Fatalf("render after invalid init = %q, want previous config preserved (unavailable)", v.Sections[0].Items[0].Text)
	}

	blank := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{"usage_machine":"   "}`),
		Granted: wire.Permissions{Hub: []string{"machines.usage.read"}},
	}}
	if _, err := prog.Init(ctx, blank, nil); err != nil {
		t.Fatalf("blank init: %v", err)
	}
	if _, err := prog.Init(ctx, invalid, nil); err == nil {
		t.Fatal("invalid config init unexpectedly succeeded after blank init")
	}
	v, err = prog.UI[PageID].Render(ctx, req)
	if err != nil {
		t.Fatalf("render after second invalid init: %v", err)
	}
	mustCheckView(t, v)
	if v.Sections[0].Items[0].Text != messages["en"]["choose_machine"] {
		t.Fatalf("render after second invalid init = %q, want choose_machine", v.Sections[0].Items[0].Text)
	}
}

func TestProgramConcurrentHubRenders(t *testing.T) {
	const machineID = "team.host-01"
	config, err := json.Marshal(map[string]string{"usage_machine": machineID})
	if err != nil {
		t.Fatal(err)
	}
	host := exttest.StartWith(t, Manifest, exttest.Serve(t, Program()), func(p *wire.InitializeParams) {
		p.Config = config
	})
	gap := int64(60_000)
	snapshot := wire.MachineUsageSnapshot{
		AsOf: time.Now().UTC(),
		Entries: []wire.MachineUsageEntry{
			{Engine: "codex", Model: "gpt-5", AgeMs: 1000, GapMs: &gap, Input: 100, CacheRead: 900},
			{Engine: "agy", Model: "gemini-2.5-pro", AgeMs: 2000, Input: coldInput, CacheRead: 0},
		},
	}
	var calls, mismatches atomic.Int64
	host.Answer("machines.usage_snapshot", func(raw json.RawMessage) (any, error) {
		var params wire.MachineUsageParams
		if err := json.Unmarshal(raw, &params); err != nil {
			mismatches.Add(1)
			return nil, err
		}
		calls.Add(1)
		if params.MachineID != machineID {
			mismatches.Add(1)
		}
		return snapshot, nil
	})

	type request struct {
		method string
		params wire.UIParams
	}
	requests := []request{
		{"ui.render", wire.UIParams{Contribution: PageID, Locale: "en"}},
		{"ui.render", wire.UIParams{Contribution: PageID, Locale: "zh-Hans", State: "7d"}},
		{"ui.render", wire.UIParams{Contribution: PageID, Locale: "ja", State: "24h:detail"}},
		{"ui.render", wire.UIParams{Contribution: OverviewID, Locale: "en", State: "7d:detail"}},
		{"ui.action", wire.UIParams{Contribution: PageID, Locale: "en", Action: "window", Values: map[string]string{"window": "1h"}}},
		{"ui.action", wire.UIParams{Contribution: PageID, Locale: "en", State: "24h", Action: "detail"}},
		{"ui.action", wire.UIParams{Contribution: PageID, Locale: "en", State: "7d:detail", Action: "back"}},
	}
	expected := make([][]byte, len(requests))
	for i, req := range requests {
		var raw json.RawMessage
		if err := host.Call(req.method, req.params, &raw); err != nil {
			t.Fatalf("baseline %s: %v", req.method, err)
		}
		if err := wire.CheckViewJSON(raw); err != nil {
			if req.method != "ui.action" {
				t.Fatalf("baseline render view invalid: %v", err)
			}
			var res wire.ActionResult
			if uerr := json.Unmarshal(raw, &res); uerr != nil || res.View == nil {
				t.Fatalf("baseline action decode: %v %+v", uerr, res)
			}
			viewRaw, merr := json.Marshal(res.View)
			if merr != nil || wire.CheckViewJSON(viewRaw) != nil {
				t.Fatalf("baseline action view invalid: %v", merr)
			}
		}
		expected[i] = append([]byte(nil), raw...)
	}
	baselineCalls := calls.Load()

	const workers = 6
	const iterations = 15
	var wg sync.WaitGroup
	errCh := make(chan error, workers*iterations)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				idx := (id + i) % len(requests)
				req := requests[idx]
				var raw json.RawMessage
				if err := host.Call(req.method, req.params, &raw); err != nil {
					errCh <- fmt.Errorf("%s: %w", req.method, err)
					return
				}
				if !bytes.Equal(raw, expected[idx]) {
					errCh <- fmt.Errorf("%s non-deterministic response", req.method)
					return
				}
				if req.method == "ui.render" {
					if err := wire.CheckViewJSON(raw); err != nil {
						errCh <- fmt.Errorf("render view invalid: %w", err)
						return
					}
				} else {
					var res wire.ActionResult
					if err := json.Unmarshal(raw, &res); err != nil || res.View == nil {
						errCh <- fmt.Errorf("action decode: %w", err)
						return
					}
					viewRaw, merr := json.Marshal(res.View)
					if merr != nil || wire.CheckViewJSON(viewRaw) != nil {
						errCh <- fmt.Errorf("action view invalid: %v", merr)
						return
					}
				}
			}
		}(w)
	}
	waitForWorkers(t, &wg)
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if mismatches.Load() != 0 {
		t.Fatalf("machine ID mismatches = %d", mismatches.Load())
	}
	if calls.Load() <= baselineCalls {
		t.Fatalf("concurrent renders did not call the hub: baseline=%d total=%d", baselineCalls, calls.Load())
	}
}

func TestProgramSeededConcurrentConfigProperty(t *testing.T) {
	const seeds = 12
	type configCase struct {
		raw     json.RawMessage
		granted bool
		invalid bool
	}
	cases := []configCase{
		{raw: json.RawMessage(`{"usage_machine":"team/host"}`), granted: true},
		{raw: json.RawMessage(`{"usage_machine":"   "}`), granted: true},
		{raw: json.RawMessage(`{}`), granted: true},
		{raw: json.RawMessage(`{}`), granted: false},
		{raw: json.RawMessage(`{"usage_machine":123}`), granted: true, invalid: true},
	}
	for seed := 1; seed <= seeds; seed++ {
		prog := Program()
		if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cases[0].raw,
			Granted: wire.Permissions{Hub: []string{"machines.usage.read"}},
		}}, nil); err != nil {
			t.Fatalf("seed %d seed init: %v", seed, err)
		}
		rng := rand.New(rand.NewPCG(uint64(seed)*0x9e3779b97f4a7c15, uint64(seed)^0x243f6a8885a308d3))
		type op struct {
			kind   int // 0=init, 1=render, 2=action
			cfg    int
			cancel bool
		}
		const workers = 4
		const iterations = 6
		schedules := make([][]op, workers)
		for w := 0; w < workers; w++ {
			schedules[w] = make([]op, iterations)
			for i := range iterations {
				schedules[w][i] = op{
					kind:   rng.IntN(3),
					cfg:    rng.IntN(len(cases)),
					cancel: rng.IntN(6) == 0,
				}
			}
		}
		schedules[0][0] = op{kind: 0, cfg: 0}
		schedules[0][1] = op{kind: 1}
		schedules[0][2] = op{kind: 0, cfg: 4}
		schedules[0][3] = op{kind: 1}
		schedules[0][4] = op{kind: 2}
		schedules[1][0] = op{kind: 1, cancel: true}
		schedules[1][1] = op{kind: 2}
		schedules[1][2] = op{kind: 0, cfg: 3}
		schedules[1][3] = op{kind: 1}
		schedules[1][4] = op{kind: 0, cfg: 2}
		schedules[1][5] = op{kind: 1}

		var (
			initOK, initErr, renders, actions, canceled, review, choose, unavailable atomic.Int64
			errCh                                                                    = make(chan error, workers*iterations)
		)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(ops []op) {
				defer wg.Done()
				<-start
				for _, o := range ops {
					switch o.kind {
					case 0:
						c := cases[o.cfg]
						init := &ext.Init{InitializeParams: wire.InitializeParams{Config: c.raw}}
						if c.granted {
							init.Granted = wire.Permissions{Hub: []string{"machines.usage.read"}}
						}
						_, err := prog.Init(t.Context(), init, nil)
						if c.invalid {
							if err == nil {
								errCh <- errors.New("expected error for invalid config JSON")
								return
							}
							initErr.Add(1)
						} else {
							if err != nil {
								errCh <- fmt.Errorf("unexpected init error: %w", err)
								return
							}
							initOK.Add(1)
						}
					case 1, 2:
						ctx := t.Context()
						if o.cancel {
							var stop context.CancelFunc
							ctx, stop = context.WithCancel(ctx)
							stop()
						}
						req := &ext.UIRequest{UIParams: wire.UIParams{Contribution: PageID, Locale: "en"}}
						var v *wire.View
						var err error
						if o.kind == 1 {
							renders.Add(1)
							v, err = prog.UI[PageID].Render(ctx, req)
						} else {
							actions.Add(1)
							var res *wire.ActionResult
							res, err = prog.UI[PageID].Action(ctx, req)
							if res != nil {
								v = res.View
							}
						}
						if o.cancel {
							if !errors.Is(err, context.Canceled) || v != nil {
								errCh <- fmt.Errorf("expected (nil, context.Canceled), got (%+v, %v)", v, err)
								return
							}
							canceled.Add(1)
							continue
						}
						if err != nil {
							errCh <- fmt.Errorf("unexpected render/action error: %w", err)
							return
						}
						raw, merr := json.Marshal(v)
						if merr != nil {
							errCh <- fmt.Errorf("marshal view: %w", merr)
							return
						}
						if cerr := wire.CheckViewJSON(raw); cerr != nil {
							errCh <- fmt.Errorf("invalid view under concurrency: %w", cerr)
							return
						}
						switch v.Sections[0].Items[0].Text {
						case messages["en"]["review_access"]:
							review.Add(1)
						case messages["en"]["choose_machine"]:
							choose.Add(1)
						case messages["en"]["unavailable"]:
							unavailable.Add(1)
						default:
							errCh <- fmt.Errorf("unexpected view text %q for nil hub", v.Sections[0].Items[0].Text)
							return
						}
					}
				}
			}(schedules[w])
		}
		close(start)
		waitForWorkers(t, &wg)
		close(errCh)
		for err := range errCh {
			t.Fatalf("seed %d: %v", seed, err)
		}

		// Deterministic post-check guarantees all three nil-hub branches are
		// reachable regardless of the interleaving above.
		postCheck := []struct {
			cfg     int
			wantKey string
			counter *atomic.Int64
		}{
			{3, "review_access", &review},
			{2, "choose_machine", &choose},
			{0, "unavailable", &unavailable},
		}
		for _, pc := range postCheck {
			c := cases[pc.cfg]
			init := &ext.Init{InitializeParams: wire.InitializeParams{Config: c.raw}}
			if c.granted {
				init.Granted = wire.Permissions{Hub: []string{"machines.usage.read"}}
			}
			if _, err := prog.Init(t.Context(), init, nil); err != nil {
				t.Fatalf("seed %d post-check init %s: %v", seed, pc.wantKey, err)
			}
			v, err := prog.UI[PageID].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: PageID, Locale: "en"}})
			if err != nil {
				t.Fatalf("seed %d post-check render %s: %v", seed, pc.wantKey, err)
			}
			mustCheckView(t, v)
			if v.Sections[0].Items[0].Text != messages["en"][pc.wantKey] {
				t.Fatalf("seed %d post-check %s: got %q", seed, pc.wantKey, v.Sections[0].Items[0].Text)
			}
			pc.counter.Add(1)
		}
		if initOK.Load() == 0 || initErr.Load() == 0 || renders.Load() == 0 || actions.Load() == 0 ||
			canceled.Load() == 0 || review.Load() == 0 || choose.Load() == 0 || unavailable.Load() == 0 {
			t.Fatalf("seed %d vacuous concurrency coverage: initOK=%d initErr=%d renders=%d actions=%d canceled=%d review=%d choose=%d unavailable=%d",
				seed, initOK.Load(), initErr.Load(), renders.Load(), actions.Load(), canceled.Load(),
				review.Load(), choose.Load(), unavailable.Load())
		}
	}
}

// TestProgramOpaqueMachineIDPassthrough drives the stdio protocol directly so
// an opaque machine ID containing slash, space and backslash reaches the hub
// call unchanged. The extension must not add its own character validation even
// though the published schema pattern is narrower than the hub's IDs.
func TestProgramOpaqueMachineIDPassthrough(t *testing.T) {
	const machineID = `team/host 01:usage\path`
	config, err := json.Marshal(map[string]string{"usage_machine": machineID})
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	serveCtx, stopServe := context.WithCancel(t.Context())
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- ext.Serve(serveCtx, inR, outW, Program())
	}()
	defer func() {
		stopServe()
		_ = inW.Close()
		_ = outR.Close()
		waitCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		select {
		case <-serveDone:
		case <-waitCtx.Done():
			t.Fatal("timed out waiting for ext.Serve to exit")
		}
	}()
	dec := json.NewDecoder(outR)
	type rpcFrame struct {
		ID     string          `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  *ext.Error      `json:"error"`
	}
	writeFrame := func(v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal frame: %v", err)
		}
		if _, err := inW.Write(append(raw, '\n')); err != nil {
			t.Fatalf("write frame: %v", err)
		}
	}
	readFrame := func() rpcFrame {
		t.Helper()
		var f rpcFrame
		if err := dec.Decode(&f); err != nil {
			t.Fatalf("decode frame: %v", err)
		}
		return f
	}
	writeFrame(map[string]any{
		"id": "1", "method": "initialize",
		"params": map[string]any{
			"protocol": ext.Protocol,
			"config":   json.RawMessage(config),
			"granted":  map[string]any{"hub": []string{"machines.usage.read"}},
		},
	})
	if f := readFrame(); f.ID != "1" || f.Error != nil {
		t.Fatalf("initialize failed: %+v", f)
	}

	// First render: the hub fails with a sensitive-looking message; the exact
	// opaque ID must be sent and the view must not leak the error details.
	writeFrame(map[string]any{
		"id": "2", "method": "ui.render",
		"params": map[string]any{"contribution": PageID, "locale": "en"},
	})
	hubCall := readFrame()
	if hubCall.Method != "machines.usage_snapshot" {
		t.Fatalf("expected machines.usage_snapshot call, got %+v", hubCall)
	}
	var params wire.MachineUsageParams
	if err := json.Unmarshal(hubCall.Params, &params); err != nil {
		t.Fatalf("decode hub params: %v", err)
	}
	if params.MachineID != machineID {
		t.Fatalf("machine_id = %q, want exact opaque %q", params.MachineID, machineID)
	}
	writeFrame(map[string]any{
		"id": hubCall.ID,
		"error": map[string]any{
			"code":    "usage_unavailable",
			"message": "failed to read /srv/example/usage.db at https://usage.example.com/private secret=example",
		},
	})
	reply := readFrame()
	if reply.ID != "2" || reply.Error != nil {
		t.Fatalf("render error reply = %+v", reply)
	}
	var failed wire.View
	if err := json.Unmarshal(reply.Result, &failed); err != nil {
		t.Fatalf("decode failed view: %v", err)
	}
	failedRaw := mustCheckView(t, &failed)
	if failed.Sections[0].Items[0].Text != messages["en"]["unavailable"] {
		t.Fatalf("unavailable text = %q", failed.Sections[0].Items[0].Text)
	}
	assertNoJSONLeak(t, failedRaw, machineID, "/srv/example", "usage.example.com", "secret=example", "failed to read")

	// Second render: valid snapshot.
	gap := int64(60_000)
	snapshot := wire.MachineUsageSnapshot{
		AsOf: time.Now().UTC(),
		Entries: []wire.MachineUsageEntry{
			{Engine: "codex", Model: "gpt-5", AgeMs: 1000, GapMs: &gap, Input: 100, CacheRead: 900},
		},
	}
	writeFrame(map[string]any{
		"id": "3", "method": "ui.render",
		"params": map[string]any{"contribution": PageID, "locale": "en"},
	})
	hubCall = readFrame()
	if hubCall.Method != "machines.usage_snapshot" {
		t.Fatalf("expected second machines.usage_snapshot call, got %+v", hubCall)
	}
	params = wire.MachineUsageParams{}
	if err := json.Unmarshal(hubCall.Params, &params); err != nil {
		t.Fatalf("decode second hub params: %v", err)
	}
	if params.MachineID != machineID {
		t.Fatalf("second machine_id = %q, want exact opaque %q", params.MachineID, machineID)
	}
	writeFrame(map[string]any{"id": hubCall.ID, "result": snapshot})
	reply = readFrame()
	if reply.ID != "3" || reply.Error != nil {
		t.Fatalf("render snapshot reply = %+v", reply)
	}
	var okView wire.View
	if err := json.Unmarshal(reply.Result, &okView); err != nil {
		t.Fatalf("decode ok view: %v", err)
	}
	okRaw := mustCheckView(t, &okView)
	if okView.Sections[0].Items[0].Value != "90.0%" {
		t.Fatalf("summary value = %q, want 90.0%%", okView.Sections[0].Items[0].Value)
	}
	assertNoJSONLeak(t, okRaw, machineID)
}

func waitForWaiters(t *testing.T, svc *monitor, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		svc.mu.Lock()
		total := 0
		for _, f := range svc.flights {
			total += f.waiters
		}
		svc.mu.Unlock()
		if total == want {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("timed out waiting for %d coalesced waiters", want)
}

func TestProgramCoalescesConcurrentSnapshotsAndHandlesPartialCancellation(t *testing.T) {
	const machineID = "local.host-01"
	config, err := json.Marshal(map[string]string{"usage_machine": machineID})
	if err != nil {
		t.Fatal(err)
	}
	gap := int64(60_000)
	snap90 := wire.MachineUsageSnapshot{
		AsOf: time.Now().UTC(),
		Entries: []wire.MachineUsageEntry{
			{Engine: "codex", Model: "gpt-5", AgeMs: 1000, GapMs: &gap, Input: 100, CacheRead: 900},
		},
	}

	t.Run("coalesces concurrent page and overview renders without triggering hub TryLock collision", func(t *testing.T) {
		svc := &monitor{}
		host := exttest.StartWith(t, Manifest, exttest.Serve(t, svc.program()), func(p *wire.InitializeParams) {
			p.Config = config
		})
		var (
			inFlight   atomic.Int32
			collisions atomic.Int32
			hubCalls   atomic.Int32
			entered    = make(chan struct{}, 1)
			release    = make(chan struct{})
		)
		host.Answer("machines.usage_snapshot", func(raw json.RawMessage) (any, error) {
			hubCalls.Add(1)
			if !inFlight.CompareAndSwap(0, 1) {
				collisions.Add(1)
				return nil, &ext.Error{Code: "usage_unavailable", Message: "concurrent TryLock collision"}
			}
			defer inFlight.Store(0)
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			return snap90, nil
		})

		requests := []wire.UIParams{
			{Contribution: PageID, Locale: "en"},
			{Contribution: PageID, Locale: "zh-Hans", State: "7d"},
			{Contribution: PageID, Locale: "ja", State: "24h:detail"},
			{Contribution: OverviewID, Locale: "en"},
			{Contribution: PageID, Locale: "en", State: "1h"},
		}
		var wg sync.WaitGroup
		errCh := make(chan error, len(requests))
		for _, params := range requests {
			wg.Add(1)
			go func(p wire.UIParams) {
				defer wg.Done()
				var v wire.View
				if err := host.Call("ui.render", p, &v); err != nil {
					errCh <- fmt.Errorf("render %+v: %w", p, err)
					return
				}
				raw, merr := json.Marshal(&v)
				if merr != nil {
					errCh <- merr
					return
				}
				if cerr := wire.CheckViewJSON(raw); cerr != nil {
					errCh <- fmt.Errorf("invalid view %+v: %w", p, cerr)
					return
				}
				if p.State != "24h:detail" && v.Sections[0].Items[0].Value != "90.0%" {
					errCh <- fmt.Errorf("render %+v got value %q (text %q), want 90.0%%",
						p, v.Sections[0].Items[0].Value, v.Sections[0].Items[0].Text)
				}
			}(params)
		}

		<-entered
		waitForWaiters(t, svc, len(requests))
		close(release)
		waitForWorkers(t, &wg)
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
		if collisions.Load() != 0 {
			t.Fatalf("hub TryLock collisions = %d, want 0", collisions.Load())
		}
		if hubCalls.Load() != 1 {
			t.Fatalf("coalesced hub calls = %d, want 1", hubCalls.Load())
		}

		snap50 := wire.MachineUsageSnapshot{
			AsOf: time.Now().UTC(),
			Entries: []wire.MachineUsageEntry{
				{Engine: "codex", Model: "gpt-5", AgeMs: 1000, Input: 500, CacheRead: 500},
			},
		}
		host.Answer("machines.usage_snapshot", func(json.RawMessage) (any, error) {
			hubCalls.Add(1)
			return snap50, nil
		})
		var fresh wire.View
		if err := host.Call("ui.render", wire.UIParams{Contribution: PageID, Locale: "en"}, &fresh); err != nil {
			t.Fatalf("sequential render: %v", err)
		}
		mustCheckView(t, &fresh)
		if fresh.Sections[0].Items[0].Value != "50.0%" {
			t.Fatalf("sequential render value = %q, want 50.0%% (no stale cache)", fresh.Sections[0].Items[0].Value)
		}
		if hubCalls.Load() != 2 {
			t.Fatalf("total hub calls = %d, want 2", hubCalls.Load())
		}
	})

	t.Run("canceling one waiter leaves sibling waiter uninterrupted and canceling last waiter detaches flight", func(t *testing.T) {
		svc := &monitor{}
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		serveCtx, stopServe := context.WithCancel(t.Context())
		serveDone := make(chan error, 1)
		go func() {
			serveDone <- ext.Serve(serveCtx, inR, outW, svc.program())
		}()
		defer func() {
			stopServe()
			_ = inW.Close()
			_ = outR.Close()
			waitCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			select {
			case <-serveDone:
			case <-waitCtx.Done():
				t.Fatal("timed out waiting for ext.Serve to exit")
			}
		}()

		dec := json.NewDecoder(outR)
		type rpcFrame struct {
			ID     string          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *ext.Error      `json:"error"`
		}
		writeFrame := func(v any) {
			t.Helper()
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("marshal frame: %v", err)
			}
			if _, err := inW.Write(append(raw, '\n')); err != nil {
				t.Fatalf("write frame: %v", err)
			}
		}
		readFrame := func() rpcFrame {
			t.Helper()
			var f rpcFrame
			if err := dec.Decode(&f); err != nil {
				t.Fatalf("decode frame: %v", err)
			}
			return f
		}

		writeFrame(map[string]any{
			"id": "init", "method": "initialize",
			"params": map[string]any{
				"protocol": ext.Protocol,
				"config":   json.RawMessage(config),
				"granted":  map[string]any{"hub": []string{"machines.usage.read"}},
			},
		})
		if f := readFrame(); f.ID != "init" || f.Error != nil {
			t.Fatalf("initialize failed: %+v", f)
		}

		writeFrame(map[string]any{"id": "r1", "method": "ui.render", "params": map[string]any{"contribution": PageID, "locale": "en"}})
		hubCall := readFrame()
		if hubCall.Method != "machines.usage_snapshot" {
			t.Fatalf("expected machines.usage_snapshot, got %+v", hubCall)
		}
		writeFrame(map[string]any{"id": "r2", "method": "ui.render", "params": map[string]any{"contribution": OverviewID, "locale": "en"}})
		waitForWaiters(t, svc, 2)

		writeFrame(map[string]any{"event": "rpc.cancel", "params": map[string]any{"id": "r1"}})
		r1Reply := readFrame()
		if r1Reply.ID != "r1" || r1Reply.Error == nil {
			t.Fatalf("expected r1 cancellation error, got %+v", r1Reply)
		}
		waitForWaiters(t, svc, 1)

		writeFrame(map[string]any{"id": hubCall.ID, "result": snap90})
		r2Reply := readFrame()
		if r2Reply.ID != "r2" || r2Reply.Error != nil {
			t.Fatalf("expected r2 success after r1 cancel, got %+v", r2Reply)
		}
		var card wire.View
		if err := json.Unmarshal(r2Reply.Result, &card); err != nil {
			t.Fatalf("decode r2 card: %v", err)
		}
		mustCheckView(t, &card)
		if card.Sections[0].Items[0].Value != "90.0%" {
			t.Fatalf("r2 overview value = %q, want 90.0%%", card.Sections[0].Items[0].Value)
		}

		writeFrame(map[string]any{"id": "r3", "method": "ui.render", "params": map[string]any{"contribution": PageID, "locale": "en"}})
		hubCall2 := readFrame()
		if hubCall2.Method != "machines.usage_snapshot" {
			t.Fatalf("expected second machines.usage_snapshot, got %+v", hubCall2)
		}
		writeFrame(map[string]any{"event": "rpc.cancel", "params": map[string]any{"id": "r3"}})
		r3Reply := readFrame()
		if r3Reply.ID != "r3" || r3Reply.Error == nil {
			t.Fatalf("expected r3 cancellation error, got %+v", r3Reply)
		}
		waitForWaiters(t, svc, 0)

		writeFrame(map[string]any{"id": "r4", "method": "ui.render", "params": map[string]any{"contribution": PageID, "locale": "en"}})
		hubCall3 := readFrame()
		if hubCall3.Method != "machines.usage_snapshot" || hubCall3.ID == hubCall2.ID {
			t.Fatalf("expected fresh hub call for r4 after r3 canceled, got %+v", hubCall3)
		}
		writeFrame(map[string]any{"id": hubCall3.ID, "result": snap90})
		r4Reply := readFrame()
		if r4Reply.ID != "r4" || r4Reply.Error != nil {
			t.Fatalf("expected r4 success, got %+v", r4Reply)
		}
	})
}

type codedPermissionError struct {
	msg string
}

func (e codedPermissionError) Error() string { return e.msg }
func (e codedPermissionError) WireError() (string, json.RawMessage) {
	return wire.ErrorCodePermissionDenied, nil
}

func TestProgramPermissionDeniedMapsToReviewAccessWithoutLeaks(t *testing.T) {
	const (
		machineID = "remote.host-02"
		rawSecret = "denied /srv/private/usage.db token=secret-value"
	)
	config, err := json.Marshal(map[string]string{"usage_machine": machineID})
	if err != nil {
		t.Fatal(err)
	}
	host := exttest.StartWith(t, Manifest, exttest.Serve(t, Program()), func(p *wire.InitializeParams) {
		p.Config = config
	})
	host.Answer("machines.usage_snapshot", func(json.RawMessage) (any, error) {
		return nil, &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: rawSecret}
	})

	for _, tc := range []struct {
		name     string
		params   wire.UIParams
		wantBack bool
	}{
		{"page", wire.UIParams{Contribution: PageID, Locale: "en"}, false},
		{"detail keeps back", wire.UIParams{Contribution: PageID, Locale: "en", State: "7d:detail"}, true},
		{"overview card", wire.UIParams{Contribution: OverviewID, Locale: "en"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var v wire.View
			if err := host.Call("ui.render", tc.params, &v); err != nil {
				t.Fatalf("render %s: %v", tc.name, err)
			}
			raw := mustCheckView(t, &v)
			if got := v.Sections[0].Items[0].Text; got != messages["en"]["review_access"] {
				t.Fatalf("text = %q, want %q", got, messages["en"]["review_access"])
			}
			if gotBack := hasAction(&v, "back"); gotBack != tc.wantBack {
				t.Fatalf("back button = %v, want %v", gotBack, tc.wantBack)
			}
			assertNoJSONLeak(t, raw, machineID, rawSecret, "/srv/private", "secret-value")
		})
	}

	if !isPermissionDenied(codedPermissionError{msg: rawSecret}) {
		t.Fatal("isPermissionDenied did not recognize ext.Coded permission_denied error")
	}
	if isPermissionDenied(&ext.Error{Code: "usage_unavailable", Message: "busy"}) {
		t.Fatal("isPermissionDenied misclassified usage_unavailable")
	}
	if isPermissionDenied(errors.New("plain error")) {
		t.Fatal("isPermissionDenied misclassified plain error")
	}
}

func TestProgramFetchSnapshotPreCancelAndPanicRecovery(t *testing.T) {
	const (
		machineID   = "local.host-panic"
		panicSecret = "panic: failed reading /srv/private/usage.db token=secret-panic-value"
	)

	t.Run("pre-canceled context never triggers hub fetch or creates flight", func(t *testing.T) {
		var calls atomic.Int64
		svc := &monitor{
			fetch: func(context.Context, *ext.Hub, wire.UsageMachineID) (wire.MachineUsageSnapshot, error) {
				calls.Add(1)
				return wire.MachineUsageSnapshot{}, nil
			},
		}
		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := svc.fetchSnapshot(canceledCtx, &ext.Hub{}, machineID); !errors.Is(err, context.Canceled) {
			t.Fatalf("fetchSnapshot(canceled) err = %v, want context.Canceled", err)
		}
		expiredCtx, expireCancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer expireCancel()
		if _, err := svc.fetchSnapshot(expiredCtx, &ext.Hub{}, machineID); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("fetchSnapshot(expired) err = %v, want context.DeadlineExceeded", err)
		}
		if calls.Load() != 0 {
			t.Fatalf("pre-canceled contexts triggered %d hub fetches, want 0", calls.Load())
		}
		svc.mu.Lock()
		remaining := len(svc.flights)
		svc.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("flights left behind after pre-canceled calls = %d, want 0", remaining)
		}
	})

	t.Run("panic inside snapshot fetch recovers cleanly, redacts details, and allows recovery", func(t *testing.T) {
		var shouldPanic atomic.Bool
		shouldPanic.Store(true)
		var calls atomic.Int64
		gap := int64(60_000)
		svc := &monitor{
			fetch: func(context.Context, *ext.Hub, wire.UsageMachineID) (wire.MachineUsageSnapshot, error) {
				calls.Add(1)
				if shouldPanic.Load() {
					panic(panicSecret)
				}
				return wire.MachineUsageSnapshot{
					AsOf: time.Now().UTC(),
					Entries: []wire.MachineUsageEntry{
						{Engine: "codex", Model: "gpt-5", AgeMs: 1000, GapMs: &gap, Input: 100, CacheRead: 900},
					},
				}, nil
			},
		}
		prog := svc.program()
		config, err := json.Marshal(map[string]string{"usage_machine": machineID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  config,
			Granted: wire.Permissions{Hub: []string{"machines.usage.read"}},
		}}, nil); err != nil {
			t.Fatalf("init: %v", err)
		}
		hub := &ext.Hub{}
		for _, tc := range []struct {
			name     string
			params   wire.UIParams
			wantBack bool
		}{
			{"page", wire.UIParams{Contribution: PageID, Locale: "en"}, false},
			{"detail keeps back", wire.UIParams{Contribution: PageID, Locale: "en", State: "7d:detail"}, true},
			{"overview card", wire.UIParams{Contribution: OverviewID, Locale: "en"}, false},
		} {
			v, err := prog.UI[tc.params.Contribution].Render(t.Context(), &ext.UIRequest{UIParams: tc.params, Hub: hub})
			if err != nil {
				t.Fatalf("render %s on fetch panic returned error: %v", tc.name, err)
			}
			raw := mustCheckView(t, v)
			if got := v.Sections[0].Items[0].Text; got != messages["en"]["unavailable"] {
				t.Fatalf("render %s text = %q, want %q", tc.name, got, messages["en"]["unavailable"])
			}
			if gotBack := hasAction(v, "back"); gotBack != tc.wantBack {
				t.Fatalf("render %s back button = %v, want %v", tc.name, gotBack, tc.wantBack)
			}
			assertNoJSONLeak(t, raw, machineID, panicSecret, "/srv/private", "secret-panic-value")
		}
		svc.mu.Lock()
		remaining := len(svc.flights)
		svc.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("flights map not empty after panic recovery: %d", remaining)
		}

		// Subsequent fetch after panic succeeds without wedging the key.
		shouldPanic.Store(false)
		v, err := prog.UI[PageID].Render(t.Context(), &ext.UIRequest{
			UIParams: wire.UIParams{Contribution: PageID, Locale: "en"},
			Hub:      hub,
		})
		if err != nil {
			t.Fatalf("render after panic recovery: %v", err)
		}
		mustCheckView(t, v)
		if got := v.Sections[0].Items[0].Value; got != "90.0%" {
			t.Fatalf("post-panic recovery value = %q, want 90.0%%", got)
		}
		if calls.Load() != 4 {
			t.Fatalf("fetch calls = %d, want 4", calls.Load())
		}
	})
}

// TestFetchSnapshotCoalescingStateMachineProperty is a 20-seed deterministic
// model-based state-machine property test for monitor.fetchSnapshot's refcount
// coalescing protocol (REVIEW.md: New-FSM anti-rot). It compares randomized
// concurrent waiter joins, partial/all cancellations, pre-canceled contexts,
// post-completion rebuilds, multi-(hub,machine) isolation, and panic recovery
// against a reference model and checks post-condition and anti-vacuity gates.
func TestFetchSnapshotCoalescingStateMachineProperty(t *testing.T) {
	const (
		seeds        = 20
		stepsPerSeed = 40
	)
	type fetchOutcome struct {
		snapshot wire.MachineUsageSnapshot
		err      error
		doPanic  bool
		panicVal any
	}
	type attempt struct {
		id          int
		key         snapshotKey
		release     chan fetchOutcome
		canceledCh  chan struct{}
		ctxCanceled atomic.Bool
	}
	type waiterResult struct {
		snapshot wire.MachineUsageSnapshot
		err      error
	}
	type waiterHandle struct {
		cancel context.CancelFunc
		resCh  chan waiterResult
	}
	type modelFlight struct {
		att       *attempt
		flightPtr *snapshotFlight
		waiters   []*waiterHandle
	}

	waitForKeyWaiters := func(t *testing.T, svc *monitor, key snapshotKey, want int) *snapshotFlight {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			svc.mu.Lock()
			f := svc.flights[key]
			got := 0
			if f != nil {
				got = f.waiters
			}
			svc.mu.Unlock()
			if got == want {
				return f
			}
			runtime.Gosched()
		}
		t.Fatalf("timed out waiting for key %+v to reach %d waiters", key, want)
		return nil
	}

	waitForFlightWaitersZero := func(t *testing.T, svc *monitor, f *snapshotFlight) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			svc.mu.Lock()
			w := f.waiters
			svc.mu.Unlock()
			if w == 0 {
				return
			}
			runtime.Gosched()
		}
		t.Fatalf("timed out waiting for flight waiters to reach 0")
	}

	var (
		preCanceledCalls       int
		coalescedJoins         int
		partialCancels         int
		allCancels             int
		rebuildsAfterDone      int
		rebuildsAfterAllCancel int
		multiMachineOverlaps   int
		panicRecoveries        int
	)

	for seed := 1; seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(uint64(seed)*0x9e3779b97f4a7c15, uint64(seed)^0x243f6a8885a308d3))
		hubA, hubB := &ext.Hub{}, &ext.Hub{}
		keys := []snapshotKey{
			{hub: hubA, machine: "host-a"},
			{hub: hubA, machine: "host-b"},
			{hub: hubB, machine: "host-a"},
		}

		var (
			attMu      sync.Mutex
			nextAttID  int
			startedChs = make(map[snapshotKey]chan *attempt, len(keys))
		)
		for _, k := range keys {
			startedChs[k] = make(chan *attempt, 64)
		}

		svc := &monitor{}
		svc.fetch = func(fctx context.Context, hub *ext.Hub, machine wire.UsageMachineID) (wire.MachineUsageSnapshot, error) {
			attMu.Lock()
			nextAttID++
			att := &attempt{
				id:         nextAttID,
				key:        snapshotKey{hub: hub, machine: machine},
				release:    make(chan fetchOutcome, 1),
				canceledCh: make(chan struct{}),
			}
			attMu.Unlock()
			startedChs[att.key] <- att
			select {
			case out := <-att.release:
				if out.doPanic {
					panic(out.panicVal)
				}
				return out.snapshot, out.err
			case <-fctx.Done():
				att.ctxCanceled.Store(true)
				close(att.canceledCh)
				return wire.MachineUsageSnapshot{}, fctx.Err()
			}
		}

		model := make(map[snapshotKey]*modelFlight, len(keys))
		everCompleted := make(map[snapshotKey]bool, len(keys))
		everAllCanceled := make(map[snapshotKey]bool, len(keys))
		var allFlights []*snapshotFlight
		var wg sync.WaitGroup

		countActiveKeys := func() int {
			n := 0
			for _, mf := range model {
				if mf != nil {
					n++
				}
			}
			return n
		}

		joinKey := func(k snapshotKey) {
			wctx, wcancel := context.WithCancel(t.Context())
			resCh := make(chan waiterResult, 1)
			wg.Add(1)
			go func() {
				defer wg.Done()
				snap, err := svc.fetchSnapshot(wctx, k.hub, k.machine)
				resCh <- waiterResult{snapshot: snap, err: err}
			}()
			handle := &waiterHandle{cancel: wcancel, resCh: resCh}
			mf := model[k]
			if mf == nil {
				var att *attempt
				select {
				case att = <-startedChs[k]:
				case <-time.After(5 * time.Second):
					t.Fatalf("seed %d: timed out waiting for new flight on %+v", seed, k)
				}
				flightPtr := waitForKeyWaiters(t, svc, k, 1)
				if flightPtr == nil {
					t.Fatalf("seed %d: missing flight pointer for %+v", seed, k)
				}
				allFlights = append(allFlights, flightPtr)
				model[k] = &modelFlight{att: att, flightPtr: flightPtr, waiters: []*waiterHandle{handle}}
				if everCompleted[k] {
					rebuildsAfterDone++
				}
				if everAllCanceled[k] {
					rebuildsAfterAllCancel++
				}
				if countActiveKeys() >= 2 {
					multiMachineOverlaps++
				}
			} else {
				wantWaiters := len(mf.waiters) + 1
				flightPtr := waitForKeyWaiters(t, svc, k, wantWaiters)
				if flightPtr != mf.flightPtr {
					t.Fatalf("seed %d: coalesced waiter saw different flight pointer for %+v", seed, k)
				}
				select {
				case extra := <-startedChs[k]:
					t.Fatalf("seed %d: unexpected duplicate fetch attempt %d while flight %d active for %+v",
						seed, extra.id, mf.att.id, k)
				default:
				}
				mf.waiters = append(mf.waiters, handle)
				coalescedJoins++
			}
		}

		cancelOne := func(k snapshotKey) {
			mf := model[k]
			if mf == nil || len(mf.waiters) == 0 {
				return
			}
			idx := rng.IntN(len(mf.waiters))
			w := mf.waiters[idx]
			mf.waiters = append(mf.waiters[:idx], mf.waiters[idx+1:]...)
			w.cancel()
			res := <-w.resCh
			if !errors.Is(res.err, context.Canceled) {
				t.Fatalf("seed %d: canceled waiter got err=%v, want context.Canceled", seed, res.err)
			}
			if len(mf.waiters) > 0 {
				flightPtr := waitForKeyWaiters(t, svc, k, len(mf.waiters))
				if flightPtr != mf.flightPtr {
					t.Fatalf("seed %d: partial cancel detached active flight for %+v", seed, k)
				}
				if mf.att.ctxCanceled.Load() {
					t.Fatalf("seed %d: partial cancel prematurely canceled underlying flight for %+v", seed, k)
				}
				partialCancels++
			} else {
				select {
				case <-mf.att.canceledCh:
				case <-time.After(5 * time.Second):
					t.Fatalf("seed %d: all-waiter cancel did not cancel underlying fetch for %+v", seed, k)
				}
				svc.mu.Lock()
				stillPresent := svc.flights[k] == mf.flightPtr
				wCount := mf.flightPtr.waiters
				svc.mu.Unlock()
				if stillPresent || wCount != 0 {
					t.Fatalf("seed %d: all-waiter cancel left flight attached=%v waiters=%d for %+v",
						seed, stillPresent, wCount, k)
				}
				model[k] = nil
				everAllCanceled[k] = true
				allCancels++
			}
		}

		completeKey := func(k snapshotKey, mode int) {
			mf := model[k]
			if mf == nil {
				return
			}
			var out fetchOutcome
			const panicMarker = "secret-fsm-panic-payload"
			switch mode {
			case 0:
				out.snapshot = wire.MachineUsageSnapshot{
					Entries: []wire.MachineUsageEntry{
						{Engine: "codex", Model: "gpt-5", AgeMs: int64(mf.att.id), Input: int64(len(k.machine)), CacheRead: int64(mf.att.id * 10)},
					},
				}
			case 1:
				out.err = &ext.Error{Code: "usage_unavailable", Message: "busy"}
			case 2:
				out.err = &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "denied"}
			default:
				out.doPanic = true
				out.panicVal = panicMarker
			}
			mf.att.release <- out
			for _, w := range mf.waiters {
				res := <-w.resCh
				w.cancel()
				switch mode {
				case 0:
					if res.err != nil || len(res.snapshot.Entries) != 1 || res.snapshot.Entries[0].AgeMs != int64(mf.att.id) ||
						res.snapshot.Entries[0].Input != int64(len(k.machine)) {
						t.Fatalf("seed %d: waiter got wrong snapshot (%+v, %v) for attempt %d key %+v",
							seed, res.snapshot, res.err, mf.att.id, k)
					}
				case 1, 2:
					if res.err != out.err {
						t.Fatalf("seed %d: waiter got err=%v, want %v", seed, res.err, out.err)
					}
				default:
					if res.err == nil || strings.Contains(res.err.Error(), panicMarker) {
						t.Fatalf("seed %d: panic recovery returned unsafe err=%v", seed, res.err)
					}
				}
			}
			if mode == 3 {
				panicRecoveries++
			}
			if mf.att.ctxCanceled.Load() {
				t.Fatalf("seed %d: completed flight %d unexpectedly observed ctxCanceled", seed, mf.att.id)
			}
			waitForFlightWaitersZero(t, svc, mf.flightPtr)
			svc.mu.Lock()
			stillPresent := svc.flights[k] == mf.flightPtr
			svc.mu.Unlock()
			if stillPresent {
				t.Fatalf("seed %d: completed flight still present in map for %+v", seed, k)
			}
			model[k] = nil
			everCompleted[k] = true
		}

		for step := 0; step < stepsPerSeed; step++ {
			k := keys[rng.IntN(len(keys))]
			switch rng.IntN(10) {
			case 0:
				// Pre-canceled context must never trigger a hub fetch or mutate active flight state.
				attMu.Lock()
				beforeAttempts := nextAttID
				attMu.Unlock()
				pctx, pcancel := context.WithCancel(t.Context())
				pcancel()
				if _, err := svc.fetchSnapshot(pctx, k.hub, k.machine); !errors.Is(err, context.Canceled) {
					t.Fatalf("seed %d step %d: pre-canceled err=%v, want context.Canceled", seed, step, err)
				}
				attMu.Lock()
				afterAttempts := nextAttID
				attMu.Unlock()
				if afterAttempts != beforeAttempts {
					t.Fatalf("seed %d step %d: pre-canceled ctx started attempt (%d -> %d)", seed, step, beforeAttempts, afterAttempts)
				}
				preCanceledCalls++
			case 1, 2, 3, 4:
				joinKey(k)
			case 5, 6:
				if model[k] != nil {
					cancelOne(k)
				} else {
					joinKey(k)
				}
			default:
				if model[k] != nil {
					completeKey(k, rng.IntN(4))
				} else {
					joinKey(k)
				}
			}
		}

		// Drain every remaining active flight cleanly.
		for _, k := range keys {
			if model[k] != nil {
				if rng.IntN(2) == 0 {
					completeKey(k, 0)
				} else {
					for model[k] != nil {
						cancelOne(k)
					}
				}
			}
		}
		waitForWorkers(t, &wg)

		// Strict post-conditions per seed: flights map empty and every historical flight has waiters == 0.
		svc.mu.Lock()
		remainingFlights := len(svc.flights)
		svc.mu.Unlock()
		if remainingFlights != 0 {
			t.Fatalf("seed %d: flights map not empty at end: %d", seed, remainingFlights)
		}
		for i, f := range allFlights {
			svc.mu.Lock()
			w := f.waiters
			svc.mu.Unlock()
			if w != 0 {
				t.Fatalf("seed %d: historical flight %d ended with waiters=%d, want 0", seed, i, w)
			}
		}
		for _, k := range keys {
			select {
			case extra := <-startedChs[k]:
				t.Fatalf("seed %d: leaked unhandled fetch attempt %d on %+v", seed, extra.id, k)
			default:
			}
		}
	}

	if preCanceledCalls == 0 || coalescedJoins == 0 || partialCancels == 0 || allCancels == 0 ||
		rebuildsAfterDone == 0 || rebuildsAfterAllCancel == 0 || multiMachineOverlaps == 0 || panicRecoveries == 0 {
		t.Fatalf("vacuous coalescing FSM property: preCanceled=%d joins=%d partialCancel=%d allCancel=%d rebuildDone=%d rebuildCancel=%d overlap=%d panic=%d",
			preCanceledCalls, coalescedJoins, partialCancels, allCancels,
			rebuildsAfterDone, rebuildsAfterAllCancel, multiMachineOverlaps, panicRecoveries)
	}
}
