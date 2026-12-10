package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// ST4 (#23568) protocol-layer acceptance and the reproducible measured-impact harness. The manager-side ST4 rule
// (server/internal/assistant/foldadapt + toolfold.BaselineDenied) is applied here exactly as the root wiring does:
// the reply body the fake node returns is the post-baseline manager list with the real toolfold marks, and the
// production mcpserver handle builds the advertised core+meta list and the search snapshot from it. The table lines
// prefixed ST4IMPACT are emitted through t.Log so the CI cluster's go test -json group log carries the numbers for the
// sanitized PR Measured Impact section; no private tool names, machines or conversations appear: the catalog is the
// shipped English prompt definitions, the checked-in synthetic phone fixture and generated generic extension tools.

// st4Catalog is one synthetic desensitized extension tool in the impact catalog.
type st4CatalogTool struct {
	name        string
	description string
	schema      json.RawMessage
	sensitivity string // manifest declaration: "" (default normal) | outward | high
}

// st4HeavyExtensions builds 120 generic extension tools at a realistic ~1.2 KB compact definition each, including
// six declared S2 credential/ops tools and four outward send tools. Names are generic and carry no real product data.
func st4HeavyExtensions() []st4CatalogTool {
	pad := strings.Repeat("x", 900)
	schema := json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"` + pad + `"}},"required":["query"]}`)
	var out []st4CatalogTool
	for i := 0; i < 120; i++ {
		name := fmt.Sprintf("ext_generic_%03d", i)
		sens := ""
		switch {
		case i < 6:
			name = fmt.Sprintf("ext_vault_op_%02d", i)
			sens = toolfold.SensitivityHigh.String()
		case i >= 6 && i < 10:
			name = fmt.Sprintf("ext_outward_send_%02d", i-6)
			sens = toolfold.SensitivityOutward.String()
		}
		out = append(out, st4CatalogTool{
			name:        name,
			description: "Synthetic desensitized extension capability " + name + " for the ST4 impact harness.",
			schema:      schema,
			sensitivity: sens,
		})
	}
	return out
}

// st4BaseCatalog loads the real shipped built-in definitions (English render, excluding the two meta-tools the
// server synthesizes) plus the checked-in representative phone catalog.
func st4BaseCatalog(t *testing.T) []foldNodeTool {
	t.Helper()
	var catalog []foldNodeTool
	for _, name := range prompts.ToolNames() {
		if name == foldSearchTool || name == foldCallTool {
			continue // meta-tools are synthesized by listToolsOnce, never sent by the manager
		}
		tool := prompts.Tool(name, "en")
		catalog = append(catalog, foldNodeTool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
	}
	phoneRaw, err := os.ReadFile("testdata/main_phone_tools.json")
	if err != nil {
		t.Fatalf("read phone fixture: %v", err)
	}
	var phone []struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"input_schema"`
	}
	if err := json.Unmarshal(phoneRaw, &phone); err != nil {
		t.Fatal(err)
	}
	for _, p := range phone {
		catalog = append(catalog, foldNodeTool{Name: p.Name, Description: p.Description, InputSchema: p.InputSchema})
	}
	return catalog
}

// st4DeclCallback builds the toolfold sensitivity callback from the synthetic manifest declarations composed with
// the hub's exact built-in table (SensitivityOf takes the stronger class, so built-in S2 can never be downgraded).
func st4DeclCallback(exts []st4CatalogTool) func(string) toolfold.Sensitivity {
	decl := map[string]string{}
	for _, e := range exts {
		if e.sensitivity != "" {
			decl[e.name] = e.sensitivity
		}
	}
	return func(name string) toolfold.Sensitivity {
		var declared func(string) toolfold.Sensitivity
		if raw, ok := decl[name]; ok {
			class, _ := toolfold.ParseSensitivity(raw)
			declared = func(string) toolfold.Sensitivity { return class }
		}
		return toolfold.SensitivityOf(name, declared)
	}
}

// st4MeasureRow is one scene x catalog configuration measurement.
type st4MeasureRow struct {
	scene        toolfold.Scene
	config       string
	offTools     int
	offBytes     int
	onTools      int
	onBytes      int
	reductionPct float64
	s2Advertised int
	stable       bool
}

// st4BuildManagerReply reproduces the root manager ST4 wiring for one scene: the S2 baseline filter (exclude mode
// unless modeFold) with the effective allowlist, then the real toolfold folding plan marks. It returns the reply
// tools in catalog order and the kept names.
func st4BuildManagerReply(t *testing.T, scene toolfold.Scene, catalog []foldNodeTool, exts []st4CatalogTool, mode string, allowlist []string, opts ...toolfold.Option) ([]foldNodeTool, []string) {
	t.Helper()
	decl := st4DeclCallback(exts)
	kept := make([]foldNodeTool, 0, len(catalog)+len(exts))
	names := make([]string, 0, len(catalog)+len(exts))
	add := func(name, desc string, schema json.RawMessage) {
		if toolfold.BaselineDenied(scene, mode, name, decl, allowlist) {
			return
		}
		kept = append(kept, foldNodeTool{Name: name, Description: desc, InputSchema: schema})
		names = append(names, name)
	}
	for _, c := range catalog {
		add(c.Name, c.Description, c.InputSchema)
	}
	for _, e := range exts {
		add(e.name, e.description, e.schema)
	}
	sizes := map[string]int{}
	for _, c := range kept {
		sizes[c.Name] = toolfold.DefinitionBytes(c.Name, c.Description, c.InputSchema)
	}
	opts = append(opts, toolfold.WithFolding(true), toolfold.WithSizes(sizes), toolfold.WithSensitivity(decl))
	plan := toolfold.Decide(toolfold.NewInput(scene, names, opts...))
	for i := range kept {
		kept[i].DeferLoading = plan.DeferAt(i)
	}
	return kept, names
}

// st4OffReply builds the pre-ST4 rollback reply: folding=false with the migrated legacy marks (deferring for
// assistant scenes, none for agent scenes), every tool present.
func st4OffReply(catalog []foldNodeTool, exts []st4CatalogTool, assistantScene bool) []foldNodeTool {
	all := slices.Clone(catalog)
	for _, e := range exts {
		all = append(all, foldNodeTool{Name: e.name, Description: e.description, InputSchema: e.schema})
	}
	names := make([]string, len(all))
	sizes := map[string]int{}
	for i, c := range all {
		names[i] = c.Name
		sizes[c.Name] = toolfold.DefinitionBytes(c.Name, c.Description, c.InputSchema)
	}
	plan := toolfold.Decide(toolfold.NewInput(toolfold.SceneMain, names,
		toolfold.WithDeferring(assistantScene), toolfold.WithSizes(sizes)))
	for i := range all {
		all[i].DeferLoading = plan.DeferAt(i)
	}
	return all
}

func st4ListBytes(t *testing.T, body []byte) (int, []map[string]any) {
	t.Helper()
	installFoldRecorder(t, body, nil)
	res, rerr := handle(context.Background(), "test", listRequest())
	if rerr != nil {
		t.Fatalf("list: %+v", rerr)
	}
	tools := res.(map[string]any)["tools"].([]map[string]any)
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return len(raw), tools
}

func st4IsS2(name string, decl func(string) toolfold.Sensitivity) bool {
	return toolfold.SensitivityOf(name, decl) == toolfold.SensitivityHigh
}

// TestST4MeasuredImpact runs the reproducible multi-scene measurement through the real mcpserver list path and
// asserts the ST4 acceptance line (>= 70% fixed-declaration reduction in every scene/config, zero S2 advertised in
// the excluded scenes, canonical stability across shuffled reply order). The ST4IMPACT log lines are the source for
// the PR Measured Impact table.
func TestST4MeasuredImpact(t *testing.T) {
	base := st4BaseCatalog(t)
	exts := st4HeavyExtensions()
	decl := st4DeclCallback(exts)
	scenes := []toolfold.Scene{
		toolfold.SceneMain, toolfold.SceneLeader, toolfold.SceneOrdinary,
		toolfold.SceneSpace, toolfold.SceneAgent, toolfold.SceneAgentLeader,
	}
	assistantScenes := map[toolfold.Scene]bool{
		toolfold.SceneMain: true, toolfold.SceneLeader: true,
		toolfold.SceneOrdinary: true, toolfold.SceneSpace: true,
	}
	var rows []st4MeasureRow
	for _, scene := range scenes {
		for _, config := range []string{"builtin_phone", "heavy_extensions"} {
			catalog := base
			var ext []st4CatalogTool
			if config == "heavy_extensions" {
				ext = exts
			}
			if assistantScenes[scene] {
				t.Setenv("PERSONA_ASSISTANT", "1")
			} else {
				t.Setenv("PERSONA_ASSISTANT", "")
			}
			offTools := st4OffReply(catalog, ext, assistantScenes[scene])
			offBody := foldReplyBody(t, "st4-off", false, offTools)
			offBytes, _ := st4ListBytes(t, offBody)

			onReply, _ := st4BuildManagerReply(t, scene, catalog, ext, toolfold.SensitiveModeExclude, nil)
			onBody := foldReplyBody(t, "st4-on", true, onReply)
			onBytes, advertised := st4ListBytes(t, onBody)

			// Stability: shuffled manager reply must produce the identical canonical advertisement.
			shuffled := slices.Clone(onReply)
			slices.Reverse(shuffled)
			shuffleBody := foldReplyBody(t, "st4-on-shuf", true, shuffled)
			shufBytes, _ := st4ListBytes(t, shuffleBody)
			stable := shufBytes == onBytes

			s2Advertised := 0
			for _, tool := range advertised {
				if st4IsS2(tool["name"].(string), decl) {
					s2Advertised++
				}
			}
			row := st4MeasureRow{
				scene: scene, config: config,
				offTools: len(offTools), offBytes: offBytes,
				onTools: len(advertised), onBytes: onBytes,
				reductionPct: 100 * (1 - float64(onBytes)/float64(offBytes)),
				s2Advertised: s2Advertised, stable: stable,
			}
			rows = append(rows, row)
			// Tokens use the design's compact-JSON estimate (~3.5 bytes/token); integer for the %d log verb.
			offTokens := int(float64(row.offBytes) / 3.5)
			onTokens := int(float64(row.onBytes) / 3.5)
			t.Logf("ST4IMPACT scene=%s config=%s off_tools=%d off_bytes=%d off_tokens~%d on_tools=%d on_bytes=%d on_tokens~%d reduction_pct=%.2f s2_advertised=%d stable=%t",
				scene.Name(), config, row.offTools, row.offBytes, offTokens,
				row.onTools, row.onBytes, onTokens, row.reductionPct, row.s2Advertised, row.stable)
			if row.reductionPct < 70 {
				t.Errorf("%s/%s reduction %.2f%% below the 70%% target (off=%d on=%d)", scene.Name(), config, row.reductionPct, offBytes, onBytes)
			}
			if !stable {
				t.Errorf("%s/%s advertised bytes changed with reply order", scene.Name(), config)
			}
			if s2Advertised != 0 {
				t.Errorf("%s/%s advertised %d S2 tools; S2 must never be in the core advertisement", scene.Name(), config, s2Advertised)
			}
		}
	}
	// Summary line for the PR table: worst (smallest) reduction across rows.
	worst := 100.0
	for _, r := range rows {
		worst = min(worst, r.reductionPct)
	}
	t.Logf("ST4IMPACT_SUMMARY rows=%d worst_reduction_pct=%.2f", len(rows), worst)
}

func TestST4AssistantTaskToolsStayDirect(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	catalog := st4BaseCatalog(t)
	for _, scene := range []toolfold.Scene{toolfold.SceneMain, toolfold.SceneOrdinary, toolfold.SceneSpace} {
		t.Run(scene.Name(), func(t *testing.T) {
			reply, _ := st4BuildManagerReply(t, scene, catalog, nil,
				toolfold.SensitiveModeExclude, nil, toolfold.WithTaskKernel(true))
			body := foldReplyBody(t, "st4-task-tools", true, reply)
			listBytes, advertised := st4ListBytes(t, body)
			t.Logf("%s with Task Kernel: %d declarations, %d compact JSON bytes", scene, len(advertised), listBytes)
			var names []string
			for _, tool := range advertised {
				names = append(names, tool["name"].(string))
			}
			if !slices.Contains(names, "task_plan") || !slices.Contains(names, "task_review") || slices.Contains(names, "agent_start") {
				t.Errorf("expected direct task_plan and task_review and deferred agent_start, got %v", names)
			}

			res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldSearchTool,
				map[string]any{"names": []string{"agent_start", "task_plan", "task_review"}}))
			if rerr != nil {
				t.Fatalf("search: %+v", rerr)
			}
			text, isError := foldResultText(t, res)
			if isError {
				t.Fatalf("search error: %s", text)
			}
			var found struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			}
			if err := json.Unmarshal([]byte(text), &found); err != nil {
				t.Fatalf("decode search reply: %v", err)
			}
			if len(found.Tools) != 1 || found.Tools[0].Name != "agent_start" {
				t.Errorf("discovery must return agent_start alone, got %v", found.Tools)
			}
		})
	}
}

func TestST4AssistantConversationRelayTools(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	catalog := st4BaseCatalog(t)
	for _, scene := range []toolfold.Scene{toolfold.SceneMain, toolfold.SceneLeader, toolfold.SceneOrdinary, toolfold.SceneSpace} {
		t.Run(scene.Name(), func(t *testing.T) {
			for _, override := range []struct {
				label  string
				folded []string
			}{
				{label: "default"},
				{label: "explicit fold", folded: []string{"conversation_send"}},
			} {
				t.Run(override.label, func(t *testing.T) {
					reply, _ := st4BuildManagerReply(t, scene, catalog, nil, toolfold.SensitiveModeExclude, nil,
						toolfold.WithPinOverrides(nil, override.folded))
					body := foldReplyBody(t, "st4-conversation-relay", true, reply)
					_, advertised := st4ListBytes(t, body)
					for _, name := range []string{"conversation_send", "conversation_new", "ask_escalate", foldSearchTool, foldCallTool} {
						want := name == foldSearchTool || name == foldCallTool || (name == "conversation_send" && len(override.folded) == 0)
						got := slices.ContainsFunc(advertised, func(tool map[string]any) bool { return tool["name"] == name })
						if got != want {
							t.Errorf("%s advertised directly = %v, want %v", name, got, want)
						}
					}
					res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldSearchTool,
						map[string]any{"names": []string{"ask_escalate", "conversation_new", "conversation_send"}}))
					if rerr != nil {
						t.Fatalf("search: %+v", rerr)
					}
					text, isError := foldResultText(t, res)
					if isError {
						t.Fatalf("search error: %s", text)
					}
					var found struct {
						Tools []struct {
							Name string `json:"name"`
						} `json:"tools"`
					}
					if err := json.Unmarshal([]byte(text), &found); err != nil {
						t.Fatalf("decode search reply: %v", err)
					}
					want := append([]string{"ask_escalate", "conversation_new"}, override.folded...)
					var names []string
					for _, tool := range found.Tools {
						names = append(names, tool.Name)
					}
					slices.Sort(names)
					if !slices.Equal(names, want) {
						t.Errorf("discovery returned %v, want %v", names, want)
					}
				})
			}
		})
	}
}

// TestST4S2SearchAndCallMatrix drives the meta-tools against manager-shaped replies for the ST4 scenes: excluded
// scenes expose no S2 in search and reject an S2 meta-call at the fold edge; Main discovers and dispatches S2; an
// explicit allowlist grant restores search/call without putting S2 in the core; fold mode keeps S2 discoverable.
func TestST4S2SearchAndCallMatrix(t *testing.T) {
	base := st4BaseCatalog(t)
	exts := st4HeavyExtensions()
	decl := st4DeclCallback(exts)
	const s2Builtin = "secret_run"
	const s2Declared = "ext_vault_op_00"

	searchNames := func(t *testing.T, body []byte, args map[string]any) []string {
		t.Helper()
		installFoldRecorder(t, body, nil)
		res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldSearchTool, args))
		if rerr != nil {
			t.Fatalf("search: %+v", rerr)
		}
		text, isError := foldResultText(t, res)
		if isError {
			t.Fatalf("search error: %s", text)
		}
		var reply struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		if err := json.Unmarshal([]byte(text), &reply); err != nil {
			t.Fatalf("search reply: %v\n%s", err, text)
		}
		names := make([]string, 0, len(reply.Tools))
		for _, tool := range reply.Tools {
			names = append(names, tool.Name)
		}
		return names
	}

	t.Run("excluded scenes hide S2 from search and reject meta call", func(t *testing.T) {
		for _, scene := range []toolfold.Scene{toolfold.SceneOrdinary, toolfold.SceneSpace, toolfold.SceneAgent} {
			t.Setenv("PERSONA_ASSISTANT", "")
			reply, _ := st4BuildManagerReply(t, scene, base, exts, toolfold.SensitiveModeExclude, nil)
			body := foldReplyBody(t, "st4-matrix", true, reply)
			// Exact-name fetch for the built-in and declared S2 must return neither (absent from snapshot).
			names := searchNames(t, body, map[string]any{"names": []string{s2Builtin, s2Declared}, "limit": 10})
			if slices.Contains(names, s2Builtin) || slices.Contains(names, s2Declared) {
				t.Errorf("%s search returned excluded S2: %v", scene.Name(), names)
			}
			// Query search also must not surface them.
			q := searchNames(t, body, map[string]any{"query": "secret credential vault privileged", "limit": 10})
			for _, n := range q {
				if st4IsS2(n, decl) {
					t.Errorf("%s query search surfaced excluded S2 %s", scene.Name(), n)
				}
			}
			// A meta-call naming the excluded S2 is rejected at the fold edge without reaching the node.
			rec := installFoldRecorder(t, body, nil)
			res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool,
				map[string]any{"name": s2Builtin, "arguments": map[string]any{}}))
			if rerr != nil {
				t.Fatalf("meta call: %+v", rerr)
			}
			text, isError := foldResultText(t, res)
			if !isError || !strings.Contains(text, "Unknown folded tool") {
				t.Errorf("%s: excluded S2 meta-call must be an isError unknown-guidance rejection, got isError=%v text=%q", scene.Name(), isError, text)
			}
			if calls := rec.callRequests(); len(calls) != 0 {
				t.Errorf("%s: excluded S2 meta-call must not reach the node, got %d calls", scene.Name(), len(calls))
			}
		}
	})

	t.Run("main keeps S2 folded and discoverable and dispatches it", func(t *testing.T) {
		t.Setenv("PERSONA_ASSISTANT", "1")
		reply, _ := st4BuildManagerReply(t, toolfold.SceneMain, base, exts, toolfold.SensitiveModeExclude, nil)
		body := foldReplyBody(t, "st4-main", true, reply)
		names := searchNames(t, body, map[string]any{"names": []string{s2Builtin, s2Declared}, "limit": 10})
		if !slices.Contains(names, s2Builtin) || !slices.Contains(names, s2Declared) {
			t.Fatalf("Main search must return folded S2 tools, got %v", names)
		}
		// The S2 names are not in the advertised core.
		_, advertised := st4ListBytes(t, body)
		for _, tool := range advertised {
			if tool["name"] == s2Builtin || tool["name"] == s2Declared {
				t.Fatal("S2 must never be advertised directly in the core list")
			}
		}
		// The meta-call unpacks and reaches the node under the original name.
		rec := installFoldRecorder(t, body, nil)
		res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool,
			map[string]any{"name": s2Builtin, "arguments": map[string]any{}}))
		if rerr != nil {
			t.Fatalf("main S2 meta call: %+v", rerr)
		}
		if _, isError := foldResultText(t, res); isError {
			t.Fatal("Main S2 meta-call should dispatch through the fold chain")
		}
		calls := rec.callRequests()
		if len(calls) != 1 || calls[0]["name"] != s2Builtin {
			t.Fatalf("Main S2 call must unpack to original name, got %+v", calls)
		}
	})

	t.Run("allowlist grant restores search and call but not core", func(t *testing.T) {
		t.Setenv("PERSONA_ASSISTANT", "1")
		reply, _ := st4BuildManagerReply(t, toolfold.SceneOrdinary, base, exts, toolfold.SensitiveModeExclude, []string{s2Builtin})
		body := foldReplyBody(t, "st4-allow", true, reply)
		names := searchNames(t, body, map[string]any{"names": []string{s2Builtin}, "limit": 10})
		if !slices.Contains(names, s2Builtin) {
			t.Fatal("allowlisted S2 must be searchable")
		}
		_, advertised := st4ListBytes(t, body)
		for _, tool := range advertised {
			if tool["name"] == s2Builtin {
				t.Fatal("allowlisted S2 still must not enter the fixed core advertisement")
			}
		}
		rec := installFoldRecorder(t, body, nil)
		res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool,
			map[string]any{"name": s2Builtin, "arguments": map[string]any{}}))
		if rerr != nil {
			t.Fatalf("allowlisted S2 meta call: %+v", rerr)
		}
		if _, isError := foldResultText(t, res); isError {
			t.Fatal("allowlisted S2 call should dispatch")
		}
		if calls := rec.callRequests(); len(calls) != 1 || calls[0]["name"] != s2Builtin {
			t.Fatalf("allowlisted S2 call must reach the node by original name: %+v", calls)
		}
		// A non-granted declared S2 stays excluded.
		other := searchNames(t, body, map[string]any{"names": []string{s2Declared}, "limit": 10})
		if slices.Contains(other, s2Declared) {
			t.Fatal("un-granted declared S2 must remain excluded")
		}
	})

	t.Run("fold mode keeps S2 discoverable in ordinary scene", func(t *testing.T) {
		t.Setenv("PERSONA_ASSISTANT", "1")
		reply, _ := st4BuildManagerReply(t, toolfold.SceneOrdinary, base, exts, toolfold.SensitiveModeFold, nil)
		body := foldReplyBody(t, "st4-fold", true, reply)
		names := searchNames(t, body, map[string]any{"names": []string{s2Builtin, s2Declared}, "limit": 10})
		if !slices.Contains(names, s2Builtin) || !slices.Contains(names, s2Declared) {
			t.Fatalf("fold mode must keep S2 searchable, got %v", names)
		}
	})
}
