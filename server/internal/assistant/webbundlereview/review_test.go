package webbundlereview_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/webbundlereview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

type reviewFleet struct {
	pending []string
	err     error
	call    func(machine, method string, params json.RawMessage) (json.RawMessage, error)
}

func (*reviewFleet) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: id}, id == "fixture-computer"
}

func (n *reviewFleet) PendingMachineIDs(context.Context) ([]string, error) { return n.pending, n.err }

func (n *reviewFleet) CallNode(_ context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	return n.call(machine, method, params)
}

func TestWebBundleReviewUsesConfiguredAgentAndBoundComputer(t *testing.T) {
	ctx := t.Context()
	const manager, computer = "fixture-manager", "fixture-computer"
	fleet := &reviewFleet{pending: []string{computer}}
	resolve := func(_ context.Context, purpose string) (assistantwire.ModelBinding, error) {
		if purpose != "assistant" {
			t.Fatalf("review resolved model for %q", purpose)
		}
		return assistantwire.ModelBinding{Provider: "launcher.fixture-launcher", Model: "fixture-model"}, nil
	}
	if _, _, err := webbundlereview.Select(ctx, fleet, manager, computer, resolve, "en"); err == nil {
		t.Fatal("an unconfirmed computer could receive the snapshot")
	}
	fleet.pending = nil
	machine, run, err := webbundlereview.Select(ctx, fleet, manager, computer, resolve, "en")
	if err != nil || machine != computer {
		t.Fatalf("configured reviewer: %q %v", machine, err)
	}
	binding := extwire.WebBundleReviewBinding{Identity: extwire.PageSnapshotIdentity{PageSnapshotRef: extwire.PageSnapshotRef{
		Manager: manager,
	}}, MachineID: wireids.MachineID(machine), JobID: "review-job", SessionID: extwire.WebBundleReviewSessionID([10]byte{3}), RunID: "review-run"}
	var otherRun bool
	fleet.call = func(mid, method string, raw json.RawMessage) (json.RawMessage, error) {
		var p extwire.WebBundleNodeReview
		if err := json.Unmarshal(raw, &p); err != nil || p.Launcher != "fixture-launcher" || p.Model != "fixture-model" ||
			mid != machine || method != extwire.DeviceWebBundleReview || p.Run.Job.Binding != binding {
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
	job := extwire.WebBundleReviewRun{Job: extwire.WebBundleReviewJob{Binding: binding, ExpiresAt: time.Now().Add(time.Minute)}}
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
