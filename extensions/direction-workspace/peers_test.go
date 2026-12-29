package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func createPeer(t *testing.T, s store, id, project string) {
	t.Helper()
	command(t, s, "create", id, `{"title":`+jsonString(id+" title")+`}`)
	command(t, s, "bind", id, `{"project_id":`+jsonString(project)+`}`)
}

func publishPeer(t *testing.T, s store, id, project, brief string, decisions, artifacts []string, share bool) {
	t.Helper()
	selection := map[string]any{"brief": brief}
	if len(decisions) > 0 {
		selection["decision_ids"] = decisions
	}
	if len(artifacts) > 0 {
		selection["artifact_ids"] = artifacts
	}
	selection["project_id"] = project
	selection["binding_revision"] = 1
	if share {
		selection["share_with_kb"] = true
	}
	command(t, s, "publish", id, string(encoded(t, selection)))
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestProjectPeersFiltersAndShape(t *testing.T) {
	s := store(t.TempDir())

	// Create beta first so the result must sort by workspace_id.
	createPeer(t, s, "beta", "parks")
	command(t, s, "decision", "beta", `{"id":"b-d","text":"Beta confirmed decision","reason":"ok","status":"confirmed"}`)
	command(t, s, "artifact", "beta", `{"id":"b-a","summary":"Beta public map","source":"public-notes","status":"ready","date":"2026-02-01","public":true}`)
	publishPeer(t, s, "beta", "parks", "Beta shared brief", []string{"b-d"}, []string{"b-a"}, true)

	// Private candidate and private artifact must never appear.
	worker := command(t, s, "handoff", "beta", `{"scope":"worker","brief":"Beta task"}`).(access)
	check(t, s.update("beta", false, func(w *workspace) error {
		return w.submit(worker, candidate{ID: "draft", Kind: "draft", Text: "PRIVATE BETA DRAFT"})
	}))
	command(t, s, "artifact", "beta", `{"id":"b-private","summary":"Private beta notes","source":"secret/path","status":"new","date":"2026-02-02"}`)

	createPeer(t, s, "alpha", "parks")
	command(t, s, "decision", "alpha", `{"id":"a-d","text":"Alpha confirmed decision","reason":"ok","status":"confirmed"}`)
	command(t, s, "artifact", "alpha", `{"id":"a-a","summary":"Alpha public map","source":"public-notes","status":"ready","date":"2026-02-03","public":true}`)
	publishPeer(t, s, "alpha", "parks", "Alpha shared brief", []string{"a-d"}, []string{"a-a"}, true)

	// Bound but not shared with KB: excluded.
	createPeer(t, s, "gamma", "parks")
	publishPeer(t, s, "gamma", "parks", "Gamma bearer brief", nil, nil, false)
	// Different project: excluded.
	createPeer(t, s, "delta", "lake")
	publishPeer(t, s, "delta", "lake", "Delta brief", nil, nil, true)

	a := &app{store: s}
	rows, err := a.projectPeers(context.Background(), "parks", "")
	check(t, err)
	if len(rows) != 2 || rows[0].WorkspaceID != "alpha" || rows[1].WorkspaceID != "beta" {
		t.Fatalf("rows = %+v", rows)
	}
	alpha := rows[0]
	if alpha.Title != "alpha title" || alpha.Brief != "Alpha shared brief" ||
		len(alpha.Decisions) != 1 || alpha.Decisions[0] != "Alpha confirmed decision" ||
		len(alpha.Artifacts) != 1 || alpha.Artifacts[0] != "Alpha public map" {
		t.Fatal(alpha)
	}
	beta := rows[1]
	if len(beta.Decisions) != 1 || len(beta.Artifacts) != 1 {
		t.Fatal(beta)
	}

	// Exclude self explicitly.
	rows, err = a.projectPeers(context.Background(), "parks", "alpha")
	check(t, err)
	if len(rows) != 1 || rows[0].WorkspaceID != "beta" {
		t.Fatalf("exclude alpha: %+v", rows)
	}
	rows, err = a.projectPeers(context.Background(), "parks", "missing")
	check(t, err)
	if len(rows) != 2 {
		t.Fatalf("unknown exclude changed result: %+v", rows)
	}

	// The wire JSON is an allowlist: no reasons, ids, sources, grants or drafts.
	raw := string(encoded(t, rows))
	for _, bad := range []string{
		"PRIVATE BETA DRAFT", "secret/path", "reason", "source", "digest", "grant",
		"binding_revision", "workspace.json", "candidates", "b-private",
	} {
		if strings.Contains(raw, bad) {
			t.Fatalf("peer JSON contains %q: %s", bad, raw)
		}
	}
	var keys map[string]json.RawMessage
	if err = json.Unmarshal(encoded(t, rows[0]), &keys); err != nil {
		t.Fatal(err)
	}
	wantKeys := map[string]bool{"workspace_id": true, "title": true, "brief": true, "decisions": true, "artifacts": true}
	if len(keys) != len(wantKeys) {
		t.Fatalf("unexpected keys %v", keys)
	}
	for k := range keys {
		if !wantKeys[k] {
			t.Fatalf("unexpected peer key %q", k)
		}
	}

	// MCP call path: missing project_id is a coded refusal, not no_contribution.
	params := wire.MCPToolCallParams{
		Contribution: peersTool,
		Args:         wire.MCPToolArguments(`{}`),
	}
	_, err = a.call(context.Background(), mustJSON(t, params))
	var e *ext.Error
	if !errors.As(err, &e) || e.Code == "" || e.Code == "no_contribution" {
		t.Fatalf("missing project: %v", err)
	}

	params.Args = wire.MCPToolArguments(`{"project_id":"parks","exclude_workspace_id":"alpha"}`)
	var result wire.MCPToolCallResult
	if err = callInto(t, a, params, &result); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Text, `"workspace_id":"beta"`) || strings.Contains(result.Text, "alpha") {
		t.Fatal(result.Text)
	}

	// Invalid project grammar is refused.
	params.Args = wire.MCPToolArguments(`{"project_id":"bad project"}`)
	if _, err = a.call(context.Background(), mustJSON(t, params)); err == nil {
		t.Fatal("invalid project accepted")
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	return encoded(t, v)
}

func callInto(t *testing.T, a *app, params wire.MCPToolCallParams, out *wire.MCPToolCallResult) error {
	t.Helper()
	raw, err := a.call(context.Background(), mustJSON(t, params))
	if err != nil {
		return err
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}
