package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type fakeNodes struct {
	workers map[string]*nodeWorker
	offline map[string]bool
}

func (f *fakeNodes) Call(ctx context.Context, machine, method string, params, out any) error {
	if f.offline[machine] {
		return errors.New("machine offline")
	}
	w := f.workers[machine]
	if w == nil {
		return errors.New("unknown machine")
	}
	sub, ok := strings.CutPrefix(method, "vitals.")
	if !ok {
		return ext.UnknownMethod(method)
	}
	rawParams, _ := json.Marshal(params)
	res, err := w.rpc(ctx, sub, rawParams)
	if err != nil {
		return err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

type fakeLister struct {
	machines []hubMachine
}

func (f *fakeLister) Machines(context.Context) ([]hubMachine, error) {
	return f.machines, nil
}

func writeCodexSample(t *testing.T, home string, tsISO, sessionID, model, effort string, output, reasoning int64, ttft int64) {
	t.Helper()
	p := filepath.Join(home, ".codex", "sessions", "2026", "12", "27", sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatalf("mkdir codex: %v", err)
	}
	records := []map[string]any{
		codexSessionMeta(sessionID),
		codexTurnContext("t1", model, effort),
		codexRec("event_msg", map[string]any{
			"type": "token_count",
			"info": map[string]any{
				"last_token_usage": map[string]any{
					"input_tokens":            100,
					"output_tokens":           output,
					"reasoning_output_tokens": reasoning,
					"total_tokens":            100 + output,
				},
				"total_token_usage": map[string]any{
					"input_tokens":            100,
					"output_tokens":           output,
					"reasoning_output_tokens": reasoning,
					"total_tokens":            100 + output,
				},
			},
		}, tsISO),
		codexRec("event_msg", map[string]any{
			"type":                   "task_complete",
			"turn_id":                "t1",
			"time_to_first_token_ms": ttft,
		}, tsISO),
	}
	var buf []byte
	for _, r := range records {
		b, _ := json.Marshal(r)
		buf = append(buf, b...)
		buf = append(buf, '\n')
	}
	if err := os.WriteFile(p, buf, 0o600); err != nil {
		t.Fatalf("write codex sample: %v", err)
	}
}

func TestHubNodeMultiComputerSyncMergeAndOfflineRetention(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)

	homeA := t.TempDir()
	homeB := t.TempDir()
	dataA := filepath.Join(t.TempDir(), "node-a")
	dataB := filepath.Join(t.TempDir(), "node-b")
	hubDir := filepath.Join(t.TempDir(), "hub")

	writeCodexSample(t, homeA, "2026-12-27T12:00:00Z", "s-a", "model-alpha", "high", 120, 40, 900)
	writeCodexSample(t, homeB, "2026-12-27T13:00:00Z", "s-b", "model-alpha", "high", 80, 0, 1100)

	workerA := newNodeWorker(homeA, dataA, configSpec{Timezone: "UTC"})
	workerB := newNodeWorker(homeB, dataB, configSpec{Timezone: "UTC"})
	workerA.now = func() time.Time { return now }
	workerB.now = func() time.Time { return now }

	nodes := &fakeNodes{
		workers: map[string]*nodeWorker{"m-a": workerA, "m-b": workerB},
		offline: map[string]bool{},
	}
	lister := &fakeLister{
		machines: []hubMachine{
			{ID: "m-a", Name: "Workstation A", Online: true},
			{ID: "m-b", Name: "Laptop B", Online: true},
		},
	}

	a := newApp(hubDir)
	a.now = func() time.Time { return now }
	a.cfg = configSpec{Machines: []string{"m-a", "m-b"}, Timezone: "UTC"}
	a.nodes = nodes
	a.lister = lister

	// Query snapshot triggers on-demand sync and returns merged multi-computer metrics
	res, err := a.querySnapshot(context.Background(), &ext.QueryRequest{
		UIQueryParams: wire.UIQueryParams{Contribution: overviewUI, Query: "snapshot"},
	})
	if err != nil {
		t.Fatalf("querySnapshot: %v", err)
	}

	var snap Snapshot
	if err := json.Unmarshal(res.Data, &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if snap.ConfiguredMachines != 2 || len(snap.Machines) != 2 {
		t.Fatalf("expected 2 configured machines, got %+v", snap.Machines)
	}
	if len(snap.Rows) != 1 {
		t.Fatalf("expected 1 merged row for model-alpha/high, got %d", len(snap.Rows))
	}
	row := snap.Rows[0]
	if row.Steps != 2 || row.Out != 200 || row.ReasonN != 2 || row.Active != 1 || row.Reason != 40 || row.TTFTN != 2 || row.TTFTMs != 2000 {
		t.Fatalf("unexpected merged multi-machine row: %+v", row)
	}
	if snap.Zone != "UTC" {
		t.Fatalf("expected zone UTC, got %q", snap.Zone)
	}

	// Laptop B goes offline -> cached aggregates persist across reload
	lister.machines[1].Online = false
	nodes.offline["m-b"] = true

	reloaded := newApp(hubDir)
	reloaded.now = func() time.Time { return now.Add(time.Minute) }
	reloaded.cfg = configSpec{Machines: []string{"m-a", "m-b"}, Timezone: "UTC"}
	reloaded.state = loadHubState(hubDir)
	reloaded.nodes = nodes
	reloaded.lister = lister

	merged := reloaded.mergedSnapshot(context.Background())
	if len(merged.Rows) != 1 || merged.Rows[0].Steps != 2 {
		t.Fatalf("offline computer cached rows should persist, got %+v", merged.Rows)
	}
	if merged.Machines[1].Status != machineStatusCached {
		t.Fatalf("expected cached status for offline Laptop B, got %q", merged.Machines[1].Status)
	}

	// Removing Laptop B from config prunes its data immediately
	pruneHubState(reloaded.state, []string{"m-a"}, now, "UTC")
	reloaded.cfg.Machines = []string{"m-a"}
	pruned := reloaded.mergedSnapshot(context.Background())
	if len(pruned.Rows) != 1 || pruned.Rows[0].Steps != 1 {
		t.Fatalf("expected 1 step after removing Laptop B, got %+v", pruned.Rows)
	}
}

func TestDeclarativeSummaryCardAndLocales(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	a := newApp(t.TempDir())
	a.now = func() time.Time { return now }

	// Unconfigured state across all 3 locales
	for _, tc := range []struct {
		locale string
		title  string
	}{
		{"en-US", "Model Vitals"},
		{"zh-Hans", "模型体检"},
		{"ja-JP", "モデルバイタル"},
	} {
		v, err := a.renderSummary(context.Background(), &ext.UIRequest{
			UIParams: wire.UIParams{Contribution: summaryUI, Locale: tc.locale},
		})
		if err != nil {
			t.Fatalf("renderSummary(%s): %v", tc.locale, err)
		}
		if v.Title != tc.title {
			t.Fatalf("locale %s: expected title %q, got %q", tc.locale, tc.title, v.Title)
		}
		if err := wire.Validate("View", v); err != nil {
			t.Fatalf("renderSummary(%s) failed wire.Validate: %v", tc.locale, err)
		}

		card, err := a.renderCard(context.Background(), &ext.UIRequest{
			UIParams: wire.UIParams{Contribution: cardUI, Locale: tc.locale},
		})
		if err != nil {
			t.Fatalf("renderCard(%s): %v", tc.locale, err)
		}
		if err := wire.Validate("View", card); err != nil {
			t.Fatalf("renderCard(%s) failed wire.Validate: %v", tc.locale, err)
		}
	}

	// Populated state renders metrics cleanly and validates against wire schema
	a.cfg = configSpec{Machines: []string{"m-1"}, Timezone: "UTC"}
	a.state.Machines["m-1"] = machineRecord{
		ID:       "m-1",
		Name:     "Dev Machine",
		SyncedAt: now,
		Snapshot: Snapshot{
			Version:     1,
			GeneratedAt: now.Format(time.RFC3339),
			Today:       "2026-12-27",
			Zone:        "UTC",
			Days:        30,
			Rows: []AggRow{
				{
					Date:    "2026-12-27",
					Runtime: RuntimeCodex,
					Model:   "model-alpha",
					Effort:  "high",
					Counters: Counters{
						Steps: 12, ReasonN: 12, Active: 6, Reason: 3600,
						EstimateN: 12, EstimateTokens: 1200, EstimateMs: 24000,
						TTFTN: 4, TTFTMs: 4800, ToolN: 12, ToolSteps: 6, Tools: 15, Multi: 3, Peak: 4,
					},
				},
			},
		},
	}

	v, err := a.renderSummary(context.Background(), &ext.UIRequest{
		UIParams: wire.UIParams{Contribution: summaryUI, Locale: "en"},
	})
	if err != nil {
		t.Fatalf("populated renderSummary: %v", err)
	}
	if err := wire.Validate("View", v); err != nil {
		t.Fatalf("populated renderSummary wire.Validate: %v", err)
	}
	if len(v.Sections) != 1 || len(v.Sections[0].Items) < 3 {
		t.Fatalf("expected header + model row + footnote, got %+v", v.Sections)
	}
	if !strings.Contains(v.Sections[0].Items[1].Text, "model-alpha") {
		t.Fatalf("expected model-alpha in summary output: %q", v.Sections[0].Items[1].Text)
	}

	card, err := a.renderCard(context.Background(), &ext.UIRequest{
		UIParams: wire.UIParams{Contribution: cardUI, Locale: "en"},
	})
	if err != nil {
		t.Fatalf("populated renderCard: %v", err)
	}
	if err := wire.Validate("View", card); err != nil {
		t.Fatalf("populated renderCard wire.Validate: %v", err)
	}

	// Unsupported query rejected cleanly
	_, err = a.querySnapshot(context.Background(), &ext.QueryRequest{
		UIQueryParams: wire.UIQueryParams{Contribution: overviewUI, Query: "delete"},
	})
	if err == nil {
		t.Fatalf("expected unsupported query to return error")
	}
}
