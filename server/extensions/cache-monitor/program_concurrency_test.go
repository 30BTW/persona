package cachemonitor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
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
