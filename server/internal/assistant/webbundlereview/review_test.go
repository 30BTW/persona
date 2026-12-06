package webbundlereview_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/webbundlereview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type reviewFleet struct {
	pending []string
	err     error
	call    func(machine, method string, params json.RawMessage) (json.RawMessage, error)
}

func (*reviewFleet) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: id, Online: true}, id == "fixture-computer"
}

func (*reviewFleet) ConnectedNodeIDs() []string { return []string{"fixture-computer"} }

func (n *reviewFleet) PendingMachineIDs(context.Context) ([]string, error) { return n.pending, n.err }

func (n *reviewFleet) CallNode(_ context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	return n.call(machine, method, params)
}

func TestWebBundleReviewUsesConfiguredAgentAndBoundComputer(t *testing.T) {
	ctx := t.Context()
	const manager, computer = "fixture-manager", "fixture-computer"
	fleet := &reviewFleet{pending: []string{computer}}
	if _, ok := webbundlereview.TrustedMachine(ctx, fleet, computer); ok {
		t.Fatal("an unconfirmed computer could receive the snapshot")
	}
	fleet.pending = nil
	model := extwire.WebBundleReviewerSelection{Provider: "launcher.codex", Model: "fixture-model", Effort: "high"}
	machine, run, err := webbundlereview.LocalReviewer(fleet, manager, computer, "codex", nil, model, "en")
	if err != nil || machine != computer {
		t.Fatalf("configured reviewer: %q %v", machine, err)
	}
	job := reviewJob(manager, machine)
	binding := job.Job.Binding
	var otherRun bool
	fleet.call = func(mid, method string, raw json.RawMessage) (json.RawMessage, error) {
		var p extwire.WebBundleNodeReview
		if err := json.Unmarshal(raw, &p); err != nil || p.Launcher != "codex" || p.Model != model.Model || p.Effort != model.Effort ||
			mid != string(machine) || method != extwire.DeviceWebBundleReview || p.Run.Job.Binding != binding {
			t.Fatalf("dispatched review: %s %s %+v %v", mid, method, p, err)
		}
		done := extwire.WebBundleReviewCompletion{Binding: p.Run.Job.Binding, Result: extwire.WebBundleReviewResult{
			Verdict: extwire.WebBundlePass, Summary: "Review complete.", Findings: []string{},
		}}
		if otherRun {
			done.Binding.RunID = "different-run"
		}
		return json.Marshal(done)
	}
	if got := run(ctx, job); got.Verdict != extwire.WebBundlePass {
		t.Fatalf("bound completion: %+v", got)
	}
	otherRun = true
	if got := run(ctx, job); got.Verdict != extwire.WebBundleIncomplete {
		t.Fatalf("a different run issued a verdict: %+v", got)
	}
	fleet.call = func(string, string, json.RawMessage) (json.RawMessage, error) {
		t.Fatal("snapshot sent without a live job and confirmed computer")
		return nil, nil
	}
	expired := job
	expired.Job.ExpiresAt = time.Now().Add(-time.Minute)
	if got := run(ctx, expired); got.Verdict != extwire.WebBundleIncomplete || got.Failure != extwire.ReviewTimeout {
		t.Fatalf("expired review: %+v", got)
	}
	fleet.err = errors.New("unknown trust")
	if got := run(ctx, job); got.Verdict != extwire.WebBundleIncomplete {
		t.Fatalf("unknown node trust: %+v", got)
	}
}

func reviewJob(manager string, machine wireids.MachineID) extwire.WebBundleReviewRun {
	const html = "<main>Sealed page.</main>"
	snapshot := extwire.PageSnapshot{Identity: extwire.PageSnapshotIdentity{PageSnapshotRef: extwire.PageSnapshotRef{
		Owner: "fixture-owner", Manager: manager, ExtensionID: "fixture-extension", PageID: "example",
	}, InstallID: "fixture-install"}, Digest: extwire.PageDigest(strings.Repeat("a", 64)),
		Tier: extwire.WebBundleStatic, Entry: "index.html", ActionContract: extwire.NewPageActionContract(nil),
		Files:    []extwire.PageSnapshotFile{{Path: "index.html", Bytes: len(html), SHA256: extwire.PageDigest(fmt.Sprintf("%x", sha256.Sum256([]byte(html))))}},
		Contents: map[string][]byte{"index.html": []byte(html)},
	}
	return extwire.WebBundleReviewRun{Snapshot: snapshot, Job: extwire.WebBundleReviewJob{ExpiresAt: time.Now().Add(time.Minute),
		Binding: extwire.WebBundleReviewBinding{Identity: snapshot.Identity, ActivationID: "active", Digest: snapshot.Digest,
			MachineID: machine, SessionID: extwire.WebBundleReviewSessionID([10]byte{2}), JobID: "job", RunID: "run"},
	}}
}

func TestWebBundleReviewerCatalogPrefersAssistantAndFallsBack(t *testing.T) {
	const machine = "fixture-computer"
	ctx := t.Context()
	fleet := &reviewFleet{}
	for _, tc := range []struct {
		preferred assistantwire.ModelBinding
		want      string
		machine   wireids.MachineID
	}{
		{assistantwire.ModelBinding{Provider: "launcher.codex", Model: "chosen-model", Effort: "ultra"}, "launcher.codex", machine},
		{assistantwire.ModelBinding{Provider: "launcher.external"}, "launcher.api", ""},
	} {
		c := webbundlereview.NewCatalog(tc.preferred)
		c.Offer(extwire.WebBundleReviewOption{
			WebBundleReviewerSelection: extwire.WebBundleReviewerSelection{Provider: "launcher.codex", Model: "codex-default"},
			Label:                      "Codex", Agent: "codex", MachineID: machine,
			Models: []extwire.WebBundleReviewModel{{ID: "codex-default"}, {ID: "chosen-model"}},
		},
			func(b extwire.WebBundleReviewerSelection) (wireids.MachineID, webbundlereview.Run, error) {
				return webbundlereview.LocalReviewer(fleet, "fixture-manager", machine, "codex",
					[]proto.ProviderModel{{ID: "codex-default", Efforts: []string{"high"}}}, b, "en")
			})
		c.Offer(extwire.WebBundleReviewOption{WebBundleReviewerSelection: extwire.WebBundleReviewerSelection{Provider: "launcher.api", Model: "api-default"}, Label: "API provider", Direct: true},
			func(b extwire.WebBundleReviewerSelection) (wireids.MachineID, webbundlereview.Run, error) {
				return webbundlereview.APIReviewer(ctx, nil, "fixture-manager", b, "en", func(context.Context) (ai.Config, error) {
					return ai.Config{BaseURL: "https://fixture.example", Model: b.Model, APIKey: "fixture-key", ReasoningEffort: b.Effort}, nil
				}, ai.New)
			})
		opts := c.Options()
		i := slices.IndexFunc(opts, func(o extwire.WebBundleReviewOption) bool { return o.Default })
		if i < 0 || opts[i].Provider != tc.want || len(opts) != 2 || tc.want == "launcher.codex" && (opts[i].Model != "chosen-model" || opts[i].Effort != "ultra") {
			t.Fatalf("catalog for %+v: %+v", tc.preferred, opts)
		}
		if local := opts[0]; local.Agent != "codex" || local.Direct || local.MachineID != machine || len(local.Models) != 2 ||
			local.Models[0].Default != (local.Model == "codex-default") || local.Models[1].Default != (local.Model == "chosen-model") {
			t.Fatalf("catalog lost the local metadata or its effective default: %+v", local)
		}
		if api := opts[1]; !api.Direct || api.MachineID != "" || len(api.Models) != 1 || api.Models[0].ID != "api-default" || !api.Models[0].Default {
			t.Fatalf("catalog lost the direct metadata or its fallback model: %+v", api)
		}
		if mid, run, err := c.Select(nil); err != nil || run == nil || mid != tc.machine {
			t.Fatalf("automatic reviewer: %q %v", mid, err)
		}
		if mid, run, err := c.Select(&extwire.WebBundleReviewerSelection{Provider: "launcher.codex", Model: "codex-default", Effort: "high"}); err != nil || run == nil || mid != machine {
			t.Fatalf("explicit reviewer: %q %v", mid, err)
		}
		for _, invalid := range []extwire.WebBundleReviewerSelection{
			{}, {Provider: "launcher.unconfigured"}, {Provider: "launcher.codex", Model: "--help"},
			{Provider: "launcher.codex", Model: "codex-default", Effort: "ultra"},
			{Provider: "launcher.api", Effort: "bypassPermissions"},
		} {
			_, _, err := c.Select(&invalid)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != extwire.CodeWebBundleInvalidReviewer {
				t.Errorf("selection %+v: %v", invalid, err)
			}
		}
	}
}

func TestWebBundleReviewDispatchesExplicitLocalSelection(t *testing.T) {
	const manager, computer = "fixture-manager", "fixture-computer"
	for _, tc := range []struct {
		agent, model, effort, defaultEffort string
	}{
		{"codex", "gpt-5.4", "high", "medium"},
		{"claude", "opus", "max", "high"},
		{"agy", "gemini-4-neon-high", "", "low"},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			provider := "launcher." + tc.agent
			job := reviewJob(manager, computer)
			fleet := &reviewFleet{call: func(machine, method string, params json.RawMessage) (json.RawMessage, error) {
				var p extwire.WebBundleNodeReview
				if err := json.Unmarshal(params, &p); err != nil || p.Launcher != tc.agent || p.Model != tc.model || p.Effort != tc.effort ||
					machine != computer || method != extwire.DeviceWebBundleReview {
					t.Fatalf("dispatched review: %s %s %+v %v", machine, method, p, err)
				}
				return json.Marshal(extwire.WebBundleReviewCompletion{Binding: p.Run.Job.Binding, Result: extwire.WebBundleReviewResult{
					Verdict: extwire.WebBundlePass, Summary: "Reviewed.", Findings: []string{},
				}})
			}}
			models := []proto.ProviderModel{{ID: "fixture-default", Efforts: []string{tc.defaultEffort}}}
			if tc.effort != "" {
				models = append(models, proto.ProviderModel{ID: tc.model, Efforts: []string{tc.effort}})
			} else {
				models = append(models, proto.ProviderModel{ID: tc.model, NoEffort: true})
			}
			catalog := webbundlereview.NewCatalog(assistantwire.ModelBinding{})
			catalog.Offer(extwire.WebBundleReviewOption{WebBundleReviewerSelection: extwire.WebBundleReviewerSelection{
				Provider: provider, Model: "fixture-default", Effort: tc.defaultEffort,
			}}, func(b extwire.WebBundleReviewerSelection) (wireids.MachineID, webbundlereview.Run, error) {
				return webbundlereview.LocalReviewer(fleet, manager, computer, tc.agent, models, b, "en")
			})
			machine, run, err := catalog.Select(&extwire.WebBundleReviewerSelection{Provider: provider, Model: tc.model, Effort: tc.effort})
			if err != nil || machine != computer {
				t.Fatalf("selected reviewer = %q, %v", machine, err)
			}
			if result := run(t.Context(), job); result.Verdict != extwire.WebBundlePass {
				t.Fatalf("review result: %+v", result)
			}
			if tc.agent == "agy" {
				_, _, err := catalog.Select(&extwire.WebBundleReviewerSelection{Provider: provider, Model: "gemini-orchestrator"})
				var rpcErr *rpc.Error
				if !errors.As(err, &rpcErr) || rpcErr.Code != extwire.CodeWebBundleInvalidReviewer {
					t.Fatalf("Orchestrator review accepted: %v", err)
				}
			}
		})
	}
}

func TestWebBundleReviewRejectsEffortOutsideAPIProtocol(t *testing.T) {
	selection := extwire.WebBundleReviewerSelection{Provider: "launcher.api", Model: "fixture-model", Effort: "ultra"}
	_, _, err := webbundlereview.APIReviewer(t.Context(), nil, "fixture-manager", selection, "en",
		func(context.Context) (ai.Config, error) {
			return ai.Config{API: "messages", BaseURL: "https://fixture.example", APIKey: "fixture-key",
				Model: selection.Model, ReasoningEffort: selection.Effort, ModelEfforts: []string{"low", "ultra"}}, nil
		}, ai.New)
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != extwire.CodeWebBundleInvalidReviewer {
		t.Fatalf("Messages cannot encode %q, got %v", selection.Effort, err)
	}
}

func TestWebBundleReviewDirectAPIUsesOnlyTheBoundEvidenceAndPrompt(t *testing.T) {
	const pass = `{"verdict":"PASS","summary":"Reviewed.","findings":[]}`
	for _, tc := range []struct {
		name, answer, stop string
		want               extwire.WebBundleReviewFailure
	}{
		{"pass", pass, "end_turn", ""},
		{"unknown field", strings.TrimSuffix(pass, "}") + `,"other":true}`, "end_turn", extwire.ReviewTruncated},
		{"truncated reply", pass, "max_tokens", extwire.ReviewTruncated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := reviewJob("fixture-manager", "")
			evidence, _ := extwire.WebBundleReviewData(job.Snapshot)
			calls := make(chan struct{}, 2)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls <- struct{}{}
				var input struct {
					System     string          `json:"system"`
					Messages   []ai.Message    `json:"messages"`
					Tools      json.RawMessage `json:"tools"`
					ToolChoice json.RawMessage `json:"tool_choice"`
				}
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil || r.URL.Path != "/v1/messages" ||
					len(input.Tools) != 0 || len(input.ToolChoice) != 0 ||
					!strings.Contains(input.System, "trusted_host_context") || !strings.Contains(input.System, "untrusted_bundle_files") ||
					!strings.Contains(input.System, "Japanese") ||
					!slices.Equal(input.Messages, []ai.Message{{Role: ai.RoleUser, Content: string(evidence)}}) {
					t.Errorf("review request: %+v, %v", input, err)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"model":"fixture-model","stop_reason":%q,"content":[{"type":"text","text":%q}]}`, tc.stop, tc.answer)
			}))
			defer srv.Close()
			mid, run, err := webbundlereview.APIReviewer(t.Context(), nil, "fixture-manager", extwire.WebBundleReviewerSelection{Provider: "launcher.api"}, "ja",
				func(context.Context) (ai.Config, error) {
					return ai.Config{BaseURL: srv.URL, Model: "fixture-model", APIKey: "fixture-key"}, nil
				}, ai.New)
			if err != nil || mid != "" {
				t.Fatalf("manager-local reviewer: %q %v", mid, err)
			}
			if got := run(t.Context(), job); got.Failure != tc.want || tc.want == "" && got.Verdict != extwire.WebBundlePass {
				t.Fatalf("review result: %+v", got)
			}
			missing := job
			missing.Snapshot.Contents = maps.Clone(job.Snapshot.Contents)
			delete(missing.Snapshot.Contents, "index.html")
			if got := run(t.Context(), missing); got.Failure != extwire.ReviewMissing {
				t.Errorf("missing evidence: %+v", got)
			}
			other := job
			other.Job.Binding.MachineID = "some-node"
			if got := run(t.Context(), other); got.Failure != extwire.ReviewUnavailable {
				t.Errorf("unbound manager review: %+v", got)
			}
			if len(calls) != 1 {
				t.Fatalf("expected one tool-free API request, sent %d", len(calls))
			}
		})
	}
}

type reviewHub struct{ assistant.Hub }

func (reviewHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Locale: "en"}, nil
}

func TestWebBundleReviewSessionCannotUseOrdinaryAssistantActions(t *testing.T) {
	s := assistant.New(assistant.Options{Hub: reviewHub{}})
	ctx := t.Context()
	const machine = "fixture-computer"
	sid := string(extwire.WebBundleReviewSessionID([10]byte{10}))
	if out, handled, err := s.NodeRequest(ctx, machine, assistantwire.NodeMCPTools, json.RawMessage(fmt.Sprintf(`{"session_id":%q}`, sid))); out != nil || !handled || err == nil {
		t.Fatalf("review tool listing: %+v %v %v", out, handled, err)
	}
	for _, tool := range []string{"extension_install", "agent_start", "secret_store", "workspace_read"} {
		raw := json.RawMessage(fmt.Sprintf(`{"session_id":%q,"name":%q,"args":{}}`, sid, tool))
		if out, handled, err := s.NodeRequest(ctx, machine, "mcp.call", raw); out != nil || !handled || err == nil {
			t.Fatalf("review could call %s: %+v %v %v", tool, out, handled, err)
		}
		if got := s.Tool(ctx, assistantwire.ToolCall{Name: tool, MachineID: machine, SessionID: sid}); !got.IsError {
			t.Fatalf("review could address %s directly: %+v", tool, got)
		}
	}
	if _, err := s.SendParams(ctx, assistant.SendParams{MachineID: machine, SessionID: sid, Params: map[string]any{"text": "Hello"}}); err == nil {
		t.Fatal("ordinary conversation send accepted the review session")
	}
	if _, err := s.AgentResumeParams(ctx, assistant.AgentResumeParams{MachineID: machine, SessionID: sid}); err == nil {
		t.Fatal("ordinary Agent resume accepted the review session")
	}
	for _, key := range []string{"session_id", "resume_session_id", "new_session_id"} {
		if err := s.Call(ctx, machine, assistantwire.DeviceSessionStart, map[string]any{key: sid}, nil); err == nil {
			t.Fatalf("session start accepted a review session in %s", key)
		}
	}
}
