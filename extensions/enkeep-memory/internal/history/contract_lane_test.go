package history

// History lane wiring tests for the lane-specific contract adapter: the dedicated model id
// overrides the route chain via model.Request.Models, effort and the configurable
// max tokens are carried through, and the zero ceiling falls back to the lane
// default. The capture model is a synthetic double; no Hub or network is used.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type laneCaptureModel struct {
	reqs []model.Request
	resp model.Response
	err  error
}

func (m *laneCaptureModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	m.reqs = append(m.reqs, r)
	if m.err != nil {
		return model.Response{}, m.err
	}
	if m.resp.Text != "" || m.resp.Model != "" {
		return m.resp, nil
	}
	return model.Response{Text: `{"observations":[]}`, Model: "synthetic-answer-model"}, nil
}

func TestModelContractCallerLaneChainOverride(t *testing.T) {
	cap := &laneCaptureModel{}
	caller := &ModelContractCaller{
		Model:     cap,
		MaxTokens: 16384,
		LaneModel: "vendor/synth-lane-model",
		Effort:    "low",
	}
	req := ContractRequest{Step: "daily", System: "sys", UserJSON: "{}", MaxTokens: 12000}
	raw, err := caller.CallContract(context.Background(), req)
	if err != nil {
		t.Fatalf("CallContract: %v", err)
	}
	if raw == "" {
		t.Fatal("empty answer")
	}
	if len(cap.reqs) != 1 {
		t.Fatalf("model calls = %d, want 1", len(cap.reqs))
	}
	got := cap.reqs[0]
	if len(got.Models) != 1 || got.Models[0] != "vendor/synth-lane-model" {
		t.Errorf("Models = %v, want [vendor/synth-lane-model] (lane override)", got.Models)
	}
	if got.Effort != "low" {
		t.Errorf("Effort = %q, want low", got.Effort)
	}
	// The adapter's configured ceiling wins over the rendered request's fixed marker.
	if got.MaxTokens != 16384 {
		t.Errorf("MaxTokens = %d, want lane config 16384", got.MaxTokens)
	}
	if got.Step != "daily" || got.System != "sys" || got.User != "{}" {
		t.Errorf("request fields not forwarded: %+v", got)
	}
}

func TestModelContractCallerInheritsRouteWhenNoLaneModel(t *testing.T) {
	cap := &laneCaptureModel{}
	caller := &ModelContractCaller{Model: cap, MaxTokens: 8192}
	if _, err := caller.CallContract(context.Background(), ContractRequest{Step: "daily"}); err != nil {
		t.Fatal(err)
	}
	got := cap.reqs[0]
	if len(got.Models) != 0 {
		t.Errorf("empty LaneModel must leave Models unset (inherit main route), got %v", got.Models)
	}
	if got.MaxTokens != 8192 {
		t.Errorf("MaxTokens = %d, want 8192", got.MaxTokens)
	}
	if got.Effort != "" {
		t.Errorf("unset effort must stay empty, got %q", got.Effort)
	}
}

func TestModelContractCallerDefaultCeilingAndErrors(t *testing.T) {
	cap := &laneCaptureModel{}
	caller := &ModelContractCaller{Model: cap} // MaxTokens zero -> lane default 16384
	if _, err := caller.CallContract(context.Background(), ContractRequest{Step: "daily"}); err != nil {
		t.Fatal(err)
	}
	if got := cap.reqs[0].MaxTokens; got != HistoryLaneDefaultMaxTokens {
		t.Errorf("zero MaxTokens fallback = %d, want %d", got, HistoryLaneDefaultMaxTokens)
	}
	if HistoryLaneDefaultMaxTokens != 16384 {
		t.Fatalf("lane default max tokens constant = %d, want 16384", HistoryLaneDefaultMaxTokens)
	}

	if _, err := (&ModelContractCaller{}).CallContract(context.Background(), ContractRequest{}); !errors.Is(err, ErrContractModelMissing) {
		t.Errorf("nil model error = %v, want ErrContractModelMissing", err)
	}

	wantErr := errors.New("synthetic hub failure")
	errCap := &laneCaptureModel{err: wantErr}
	if _, err := (&ModelContractCaller{Model: errCap}).CallContract(context.Background(), ContractRequest{}); !errors.Is(err, wantErr) {
		t.Errorf("model error not propagated: %v", err)
	}
}

func TestModelContractCallerRecoversSingleMalformedFactThroughHub(t *testing.T) {
	const partialValidReply = `{
	  "summary": [],
	  "facts": [
	    {
	      "claim": "Project Cedar runs nightly integration checks.",
	      "about": "projects/cedar",
	      "kind": "status",
	      "moment": "kb_lookup",
	      "impact": "remember Project Cedar CI cadence",
	      "impact_object": "Project Cedar",
	      "domain": "work",
	      "confidence": "high",
	      "evidence": [{"n": 1, "quote": "Project Cedar runs nightly integration checks.", "speaker": "Me"}]
	    },
	    {"claim": 12345}
	  ],
	  "mentions": [],
	  "assertions": [],
	  "observations": []
	}`

	for _, useRoute := range []bool{true, false} {
		modeName := "legacy_purpose"
		if useRoute {
			modeName = "routed_lane"
		}
		t.Run(modeName, func(t *testing.T) {
			hs, kb, q, items := setupExecutorStore(t, 1)
			kb.addDay(items[0].Chat, items[0].Day, []string{"09:00 我: Project Cedar runs nightly integration checks."}, "")
			now := time.Date(2026, 6, 8, 2, 0, 0, 0, time.UTC)
			hub := model.Hub{
				SupportsCandidateEffort: true,
				TestCall: func(_ context.Context, _ any, _ any) error {
					data, _ := json.Marshal(wire.ModelInvalidOutput{
						Problem: "$.facts[1].claim: expected string",
						Text:    partialValidReply,
						Usage:   wire.ModelUsage{OutputTokens: 256},
					})
					return &ext.Error{
						Code:    wire.ModelErrorCodeInvalidOutput,
						Message: "model.complete: $.facts[1].claim: expected string",
						Data:    data,
					}
				},
			}
			laneModel := ""
			if useRoute {
				hub.Route = &model.Route{
					Short: "synth-lane",
					Long:  "synth-lane",
					Stats: model.OpenStats(t.TempDir(), now),
					Now:   func() time.Time { return now },
				}
				laneModel = "synth-lane"
			}

			sink := &memorySink{}
			cfg := DefaultExecConfig()
			cfg.Mode = ModePilot
			cfg.Now = fixedClock()
			cfg.Model = &ModelContractCaller{Model: hub, LaneModel: laneModel, Effort: "high"}
			cfg.Sink = sink
			cfg.MemorySample = func() int64 { return 100 }

			rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("RunExecute: %v", err)
			}
			if rep.Processed != 1 || rep.Archived != 1 || rep.Acked != 1 || rep.ModelCalls != 1 || rep.EntriesProduced != 1 {
				t.Fatalf("unexpected recovery report: %+v", rep)
			}
			commits := sink.snapshot()
			if len(commits) != 1 || len(commits[0].Entries) != 1 {
				t.Fatalf("commits = %+v, want 1 recovered fact entry", commits)
			}
			got := commits[0].Entries[0]
			if got.Facet != entry.World || got.Subject != "project:cedar" || got.Status != entry.Candidate || got.Count != 0 {
				t.Fatalf("recovered fact wrong: %+v", got)
			}
			if len(got.Evidence) != 1 || got.Evidence[0].Era != entry.EraHistory || got.Evidence[0].Who != entry.WhoSelf {
				t.Fatalf("recovered fact evidence wrong: %+v", got.Evidence)
			}
		})
	}
}

func TestModelContractCallerRejectsTruncatedCompleteJSONAndSchemaInvalidFacts(t *testing.T) {
	t.Run("truncated_complete_json_rejected", func(t *testing.T) {
		const completeButTruncated = `{"summary":[],"facts":[{"claim":"Project Cedar runs nightly integration checks.","about":"projects/cedar","kind":"status","moment":"kb_lookup","impact":"remember CI","domain":"work","confidence":"high","evidence":[{"n":1,"quote":"Project Cedar runs nightly integration checks."}]}],"mentions":[],"assertions":[],"observations":[]}`
		hs, kb, q, items := setupExecutorStore(t, 1)
		kb.addDay(items[0].Chat, items[0].Day, []string{"09:00 我: Project Cedar runs nightly integration checks."}, "")
		now := time.Date(2026, 6, 8, 2, 0, 0, 0, time.UTC)
		hub := model.Hub{
			SupportsCandidateEffort: true,
			Route: &model.Route{
				Short: "synth-lane",
				Long:  "synth-lane",
				Stats: model.OpenStats(t.TempDir(), now),
				Now:   func() time.Time { return now },
			},
			TestCall: func(_ context.Context, _ any, _ any) error {
				data, _ := json.Marshal(wire.ModelInvalidOutput{
					Problem: "$.facts[0].kind: required (the reply was cut off at max_tokens)",
					Text:    completeButTruncated,
					Usage:   wire.ModelUsage{OutputTokens: 16384},
				})
				return &ext.Error{
					Code:    wire.ModelErrorCodeInvalidOutput,
					Message: "model.complete: the reply does not match json_schema: $.facts[0].kind: required (the reply was cut off at max_tokens)",
					Data:    data,
				}
			},
		}
		sink := &memorySink{}
		cfg := DefaultExecConfig()
		cfg.Mode = ModePilot
		cfg.Now = fixedClock()
		cfg.Model = &ModelContractCaller{Model: hub, LaneModel: "synth-lane", Effort: "high"}
		cfg.Sink = sink
		cfg.MemorySample = func() int64 { return 100 }

		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.Archived != 0 || rep.Committed != 0 || rep.PendingOutput != 1 || len(sink.snapshot()) != 0 {
			t.Fatalf("truncated reply must never be recovered or archived: %+v", rep)
		}
	})

	t.Run("missing_required_fact_fields_dropped_in_recovery", func(t *testing.T) {
		const mixedSchemaReply = `{
		  "summary": [],
		  "facts": [
		    {
		      "claim": "Project Cedar runs nightly integration checks.",
		      "about": "projects/cedar",
		      "kind": "status",
		      "moment": "kb_lookup",
		      "impact": "remember CI cadence",
		      "domain": "work",
		      "confidence": "high",
		      "evidence": [{"n": 1, "quote": "Project Cedar runs nightly integration checks."}]
		    },
		    {
		      "claim": "Missing confidence and kind fact.",
		      "moment": "kb_lookup",
		      "impact": "none",
		      "domain": "work",
		      "evidence": [{"n": 1, "quote": "Project Cedar runs nightly integration checks."}]
		    },
		    {
		      "claim": "Invalid moment enum fact.",
		      "kind": "status",
		      "moment": "not_a_moment",
		      "impact": "none",
		      "domain": "work",
		      "confidence": "high",
		      "evidence": [{"n": 1, "quote": "Project Cedar runs nightly integration checks."}]
		    }
		  ],
		  "mentions": [],
		  "assertions": [],
		  "observations": []
		}`
		hs, kb, q, items := setupExecutorStore(t, 1)
		kb.addDay(items[0].Chat, items[0].Day, []string{"09:00 我: Project Cedar runs nightly integration checks."}, "")
		hub := model.Hub{
			TestCall: func(_ context.Context, _ any, _ any) error {
				data, _ := json.Marshal(wire.ModelInvalidOutput{
					Problem: "$.facts[1].kind: required",
					Text:    mixedSchemaReply,
					Usage:   wire.ModelUsage{OutputTokens: 256},
				})
				return &ext.Error{
					Code:    wire.ModelErrorCodeInvalidOutput,
					Message: "model.complete: $.facts[1].kind: required",
					Data:    data,
				}
			},
		}
		sink := &memorySink{}
		cfg := DefaultExecConfig()
		cfg.Mode = ModePilot
		cfg.Now = fixedClock()
		cfg.Model = &ModelContractCaller{Model: hub}
		cfg.Sink = sink
		cfg.MemorySample = func() int64 { return 100 }

		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.Processed != 1 || rep.EntriesProduced != 1 {
			t.Fatalf("expected only 1 schema-valid fact projected, got report=%+v", rep)
		}
		if got := sink.snapshot()[0].Entries[0].Text; got != "Project Cedar runs nightly integration checks." {
			t.Fatalf("projected wrong fact: %q", got)
		}
	})
}
