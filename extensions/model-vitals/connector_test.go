package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestConnectorConformance(t *testing.T) {
	emptyCfg := json.RawMessage(`{"machines":[],"timezone":"UTC"}`)
	exttest.Check(t, manifest, exttest.Serve(t, hubProgram(newApp(""))), emptyCfg)
	exttest.CheckConnectors(t, manifest, exttest.Serve(t, hubProgram(newApp(""))), emptyCfg)

	cfg, _ := json.Marshal(map[string]any{"machines": []string{"m-1"}, "timezone": "UTC"})
	h := exttest.Start(t, manifest, exttest.Serve(t, hubProgram(newApp(""))), cfg)

	var st wire.ConnectorStatus
	if err := h.Call("connector.status", wire.ConnectorParams{Contribution: connectorID}, &st); err != nil {
		t.Fatalf("connector.status: %v", err)
	}
	if st.State != wire.ConnectorStateOk || !strings.Contains(st.Account, "1 configured") {
		t.Fatalf("configured status = %+v", st)
	}
	if len(st.SyncHealth) != 1 || st.SyncHealth[0].State != wire.SyncStateDegraded {
		t.Fatalf("configured sync health = %+v", st.SyncHealth)
	}

	var list wire.ConnectorTools
	if err := h.Call("connector.tools.list", wire.ConnectorParams{Contribution: connectorID}, &list); err != nil {
		t.Fatalf("connector.tools.list: %v", err)
	}
	if len(list.Tools) != 3 {
		t.Fatalf("tools.list returned %d tools", len(list.Tools))
	}
	for _, tool := range list.Tools {
		var res wire.ConnectorCallResult
		params := wire.ConnectorCallParams{Contribution: connectorID, Name: tool.Name, Args: json.RawMessage(`{}`)}
		if err := h.Call("connector.tools.call", params, &res); err != nil {
			t.Fatalf("connector.tools.call %s: %v", tool.Name, err)
		}
		if res.Text == "" {
			t.Fatalf("connector.tools.call %s returned empty text", tool.Name)
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(res.Text), &decoded); err != nil {
			t.Fatalf("connector.tools.call %s text is not JSON: %v", tool.Name, err)
		}
	}

	var callErr error
	callErr = h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: connectorID, Name: toolSummary, Args: json.RawMessage(`{"bogus":true}`)}, nil)
	var extErr *ext.Error
	if !errors.As(callErr, &extErr) || extErr.Code != "invalid_params" || extErr.Message == "" {
		t.Fatalf("unknown field error = %v", callErr)
	}
}

func TestConnectorMethodDispatchAndContributionCheck(t *testing.T) {
	a := newInsightApp(time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC), "UTC", nil, nil, nil)
	h := a.connectorMethods()
	if _, err := h(context.Background(), "status", json.RawMessage(`{"contribution":"other"}`)); err == nil {
		t.Fatalf("wrong contribution must be refused")
	} else {
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != wire.ErrorCodeNoContribution {
			t.Fatalf("wrong contribution error = %v", err)
		}
	}
	if _, err := h(context.Background(), "actions.list", json.RawMessage(`{"contribution":"model"}`)); err == nil {
		t.Fatalf("actions.list must be unknown_method")
	} else {
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != wire.ErrorCodeUnknownMethod {
			t.Fatalf("actions.list error = %v", err)
		}
	}
	res, err := h(context.Background(), "status", json.RawMessage(`{"contribution":"model"}`))
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	st, ok := res.(wire.ConnectorStatus)
	if !ok || st.State != wire.ConnectorStateNotConfigured || st.Error == "" || len(st.Guide) == 0 {
		t.Fatalf("unconfigured status = %#v", res)
	}
	toolsRes, err := h(context.Background(), "tools.list", json.RawMessage(`{"contribution":"model"}`))
	if err != nil {
		t.Fatalf("tools.list: %v", err)
	}
	tools, ok := toolsRes.(wire.ConnectorTools)
	if !ok || len(tools.Tools) != 3 {
		t.Fatalf("tools.list = %#v", toolsRes)
	}
}

func TestConnectorToolArgumentValidation(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Box", row("2026-12-27", RuntimeCodex, "m", "high", Counters{Steps: 1})),
	}
	a := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, records)

	longMachine := strings.Repeat("a", 129)
	longWindow := strings.Repeat("7", 64)
	longRuntime := strings.Repeat("c", 64)
	longSort := strings.Repeat("s", 64)
	largeArgs := `{"window":"7d","machine":"` + strings.Repeat("x", maxToolArgsBytes) + `"}`

	invalid := []struct {
		name string
		args string
	}{
		{"unknown field", `{"bogus":1}`},
		{"unknown field case", `{"Window":"7d"}`},
		{"duplicate key", `{"window":"7d","window":"today"}`},
		{"nested object", `{"window":{"value":"7d"}}`},
		{"nested array", `{"machine":["Box"]}`},
		{"array args", `[]`},
		{"string args", `"7d"`},
		{"number args", `7`},
		{"bool args", `true`},
		{"too large", largeArgs},
		{"window invalid", `{"window":"90d"}`},
		{"window empty", `{"window":""}`},
		{"window wrong case", `{"window":"TODAY"}`},
		{"window too long", `{"window":"` + longWindow + `"}`},
		{"window wrong type", `{"window":7}`},
		{"runtime invalid", `{"runtime":"gpt"}`},
		{"runtime wrong case", `{"runtime":"Codex"}`},
		{"runtime empty", `{"runtime":""}`},
		{"runtime too long", `{"runtime":"` + longRuntime + `"}`},
		{"runtime wrong type", `{"runtime":true}`},
		{"machine path unix", `{"machine":"/home/secret/path"}`},
		{"machine path windows", `{"machine":"C:\\Users\\secret"}`},
		{"machine control char", `{"machine":"Box\u0007"}`},
		{"machine too long", `{"machine":"` + longMachine + `"}`},
		{"machine wrong type", `{"machine":123}`},
		{"sort invalid", `{"sort_by":"speed"}`},
		{"sort empty", `{"sort_by":""}`},
		{"sort wrong case", `{"sort_by":"TTFT"}`},
		{"sort too long", `{"sort_by":"` + longSort + `"}`},
		{"limit zero", `{"limit":0}`},
		{"limit negative", `{"limit":-1}`},
		{"limit too high", `{"limit":51}`},
		{"limit float", `{"limit":1.5}`},
		{"limit string", `{"limit":"10"}`},
		{"limit bool", `{"limit":true}`},
		{"include_offline string", `{"include_offline":"yes"}`},
		{"include_offline number", `{"include_offline":1}`},
	}
	for _, tc := range invalid {
		for _, tool := range []string{toolSummary, toolModels, toolNodes} {
			// Skip fields that belong to another tool? Unknown-field rejection must cover all tools,
			// and every listed case is invalid for at least the tool that declares the field; the
			// summary and nodes schemas reject all of these fields as unknown too.
			_, err := mustToolCall(t, a, tool, tc.args)
			if err == nil {
				t.Fatalf("%s with %s (%s) unexpectedly succeeded", tool, tc.name, tc.args)
			}
			var extErr *ext.Error
			if !errors.As(err, &extErr) || extErr.Code != "invalid_params" {
				t.Fatalf("%s with %s: error = %v, want invalid_params", tool, tc.name, err)
			}
			if extErr.Message == "" {
				t.Fatalf("%s with %s: empty error message", tool, tc.name)
			}
			for _, leaked := range []string{"/home/secret", "C:\\Users", "secret", longMachine, longWindow, longRuntime, longSort} {
				if leaked != "" && strings.Contains(extErr.Message, leaked) {
					t.Fatalf("%s with %s: error leaks input %q: %s", tool, tc.name, leaked, extErr.Message)
				}
			}
		}
	}

	// Valid boundary arguments succeed and return structured JSON.
	valid := []struct {
		tool string
		args string
	}{
		{toolSummary, `{}`},
		{toolSummary, `null`},
		{toolSummary, `{"window":"today"}`},
		{toolSummary, `{"window":"30d","runtime":"agy","machine":"Box"}`},
		{toolSummary, `{"window":"7d","runtime":"claude","machine":"m-1"}`},
		{toolModels, `{}`},
		{toolModels, `{"window":"7d","sort_by":"parallel_tools","limit":1}`},
		{toolModels, `{"window":"30d","sort_by":"reasoning","limit":50}`},
		{toolModels, `{"sort_by":"ttft","limit":10,"runtime":"codex"}`},
		{toolNodes, `{}`},
		{toolNodes, `{"include_offline":false}`},
		{toolNodes, `{"include_offline":true}`},
	}
	for _, tc := range valid {
		text, err := mustToolCall(t, a, tc.tool, tc.args)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.tool, tc.args, err)
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(text), &decoded); err != nil {
			t.Fatalf("%s %s: output not JSON: %v", tc.tool, tc.args, err)
		}
		if len(text) > maxToolTextBytes {
			t.Fatalf("%s %s: output too large: %d", tc.tool, tc.args, len(text))
		}
	}

	// Trailing JSON inside raw args is refused by the strict decoder.
	var summaryParsed summaryArgs
	if err := decodeStrictObject(json.RawMessage(`{} {}`), summaryArgKeys, &summaryParsed); err == nil {
		t.Fatalf("trailing JSON args must be refused")
	} else {
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != "invalid_params" {
			t.Fatalf("trailing JSON error = %v", err)
		}
	}

	// Unknown tool name is refused without echoing the name.
	_, err := mustToolCall(t, a, "model_vitals_delete", `{}`)
	var extErr *ext.Error
	if !errors.As(err, &extErr) || extErr.Code != wire.ErrorCodeUnknownMethod {
		t.Fatalf("unknown tool error = %v", err)
	}
	if strings.Contains(extErr.Message, "model_vitals_delete") {
		t.Fatalf("unknown tool message echoes name: %q", extErr.Message)
	}

	// Unknown machine filter is rejected without echoing the value.
	_, err = mustToolCall(t, a, toolSummary, `{"machine":"No Such Box"}`)
	if !errors.As(err, &extErr) || extErr.Code != "invalid_params" || strings.Contains(extErr.Message, "No Such Box") {
		t.Fatalf("unknown machine error = %v", err)
	}

	// Ambiguous machine name asks for the machine ID.
	ambig := newInsightApp(now, "UTC", []string{"m-1", "m-2"}, []hubMachine{
		{ID: "m-1", Name: "Same", Online: true},
		{ID: "m-2", Name: "Same", Online: true},
	}, nil)
	_, err = mustToolCall(t, ambig, toolSummary, `{"machine":"Same"}`)
	if !errors.As(err, &extErr) || extErr.Code != "invalid_params" || !strings.Contains(extErr.Message, "machine ID") {
		t.Fatalf("ambiguous machine error = %v", err)
	}
}

func TestConnectorUsesFetchedKnownMachinesOnColdCache(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Workstation A", row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: 2})),
		"m-2": recSnap(now, "Laptop B", row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: 1})),
	}
	a := newInsightApp(now, "UTC", []string{"m-1", "m-2"}, nil, records)
	lister := &countingLister{machines: []hubMachine{
		{ID: "m-1", Name: "Workstation A", Online: true},
		{ID: "m-2", Name: "Laptop B", Online: false},
	}}
	a.knownAt = time.Time{}
	a.lister = lister
	a.nodes = panicNodes{}

	nodes := decodeJSONMap(t, callToolOK(t, a, toolNodes, `{}`))
	if numOf(t, nodes, "configured") != 2 || numOf(t, nodes, "online") != 1 || numOf(t, nodes, "synced") != 2 {
		t.Fatalf("cold-cache nodes summary: %v", nodes)
	}
	byID := map[string]map[string]any{}
	for _, item := range nodes["computers"].([]any) {
		m := item.(map[string]any)
		byID[m["id"].(string)] = m
	}
	if byID["m-1"]["name"] != "Workstation A" || byID["m-1"]["status"] != "online" || byID["m-1"]["online"] != true {
		t.Fatalf("cold-cache online entry: %v", byID["m-1"])
	}
	if byID["m-2"]["name"] != "Laptop B" || byID["m-2"]["status"] != "offline" || byID["m-2"]["online"] != false {
		t.Fatalf("cold-cache offline entry: %v", byID["m-2"])
	}
	noOffline := decodeJSONMap(t, callToolOK(t, a, toolNodes, `{"include_offline":false}`))
	comps := noOffline["computers"].([]any)
	if len(comps) != 1 || comps[0].(map[string]any)["id"] != "m-1" {
		t.Fatalf("cold-cache include_offline=false: %v", noOffline)
	}
	// Machine name filtering resolves the fetched display name even when a.known started empty.
	byName := decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today","machine":"Workstation A"}`))
	if numOf(t, subMap(t, byName, "current"), "steps") != 2 {
		t.Fatalf("cold-cache name filter: %v", byName)
	}
	if f := subMap(t, byName, "filters"); f["machine_id"] != "m-1" || f["machine"] != "Workstation A" {
		t.Fatalf("cold-cache name filter metadata: %v", f)
	}
	st := a.connectorStatus(context.Background())
	if !strings.Contains(st.Account, "2 configured, 1 online, 2 synced") {
		t.Fatalf("cold-cache status account: %q", st.Account)
	}
	if len(st.SyncHealth) != 2 {
		t.Fatalf("cold-cache sync health: %+v", st.SyncHealth)
	}
	healthStates := map[wire.SyncState]int{}
	for _, sh := range st.SyncHealth {
		healthStates[sh.State]++
	}
	if healthStates[wire.SyncStateHealthy] != 1 || healthStates[wire.SyncStateDegraded] != 1 {
		t.Fatalf("cold-cache sync health states: %v", healthStates)
	}
	if lister.calls != 1 {
		t.Fatalf("known machines should be fetched once and cached, calls = %d", lister.calls)
	}
}

func TestSanitizeRelativeDotPathBoundaries(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"foo ./secret/a", "foo [path]"},
		{"foo ../secret/a", "foo [path]"},
		{"./secret/a", "[path]"},
		{"../secret/a", "[path]"},
		{"v1.0/beta", "v1.0[path]"},
		{"x../secret", "x..[path]"},
		{"foo. /secret", "foo. [path]"},
	}
	for _, tc := range cases {
		if got := sanitizeDisplayText(tc.in, 200); got != tc.want {
			t.Errorf("sanitizeDisplayText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAccountSummaryHandlesMinInt64(t *testing.T) {
	got := fmtAccountSummary(1, 0, 0, math.MinInt64, math.MinInt64, 0)
	want := "1 configured, 0 online, 0 synced; -9223372036854775808 steps today, -9223372036854775808 steps retained"
	if got != want {
		t.Fatalf("fmtAccountSummary = %q, want %q", got, want)
	}
}

func TestConnectorStatusIsMemoryOnlyAndToolsStillRefreshKnownMachines(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	known := []hubMachine{
		{ID: "m-1", Name: "Workstation A", Online: true},
		{ID: "m-2", Name: "Laptop B", Online: false},
	}
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Workstation A", row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: 2})),
		"m-2": recSnap(now, "Laptop B", row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: 1})),
	}

	// Cold start: known cache is empty and knownAt is zero. Status must not call the lister.
	cold := newInsightApp(now, "UTC", []string{"m-1", "m-2"}, nil, records)
	cold.knownAt = time.Time{}
	coldLister := &countingLister{machines: known}
	cold.lister = coldLister
	cold.nodes = panicNodes{}
	coldStatus := cold.connectorStatus(context.Background())
	if coldLister.calls != 0 {
		t.Fatalf("cold status must be memory-only, lister calls = %d", coldLister.calls)
	}
	if !strings.Contains(coldStatus.Account, "2 configured, 0 online, 2 synced") {
		t.Fatalf("cold status account = %q", coldStatus.Account)
	}

	// Expired cache: knownAt is older than the TTL, but cached known must still be read with zero calls.
	expired := newInsightApp(now, "UTC", []string{"m-1", "m-2"}, known, records)
	expired.knownAt = now.Add(-time.Hour)
	expiredLister := &countingLister{machines: known}
	expired.lister = expiredLister
	expired.nodes = panicNodes{}
	expiredStatus := expired.connectorStatus(context.Background())
	if expiredLister.calls != 0 {
		t.Fatalf("expired status must be memory-only, lister calls = %d", expiredLister.calls)
	}
	if !strings.Contains(expiredStatus.Account, "2 configured, 1 online, 2 synced") {
		t.Fatalf("expired status account = %q", expiredStatus.Account)
	}
	healthStates := map[wire.SyncState]int{}
	for _, sh := range expiredStatus.SyncHealth {
		healthStates[sh.State]++
	}
	if healthStates[wire.SyncStateHealthy] != 1 || healthStates[wire.SyncStateDegraded] != 1 {
		t.Fatalf("expired status sync health states: %v", healthStates)
	}

	// Tools still refresh the known-machine cache through fetchKnownMachines(ctx).
	nodes := decodeJSONMap(t, callToolOK(t, cold, toolNodes, `{}`))
	if coldLister.calls != 1 {
		t.Fatalf("toolNodes should refresh known machines once, lister calls = %d", coldLister.calls)
	}
	if numOf(t, nodes, "online") != 1 || numOf(t, nodes, "configured") != 2 || numOf(t, nodes, "synced") != 2 {
		t.Fatalf("toolNodes after refresh: %v", nodes)
	}
	byID := map[string]map[string]any{}
	for _, item := range nodes["computers"].([]any) {
		m := item.(map[string]any)
		byID[m["id"].(string)] = m
	}
	if byID["m-1"]["name"] != "Workstation A" || byID["m-1"]["status"] != "online" {
		t.Fatalf("toolNodes online entry: %v", byID["m-1"])
	}
	if byID["m-2"]["name"] != "Laptop B" || byID["m-2"]["status"] != "offline" {
		t.Fatalf("toolNodes offline entry: %v", byID["m-2"])
	}
	// Status now reads the refreshed cache without making another lister call.
	refreshedStatus := cold.connectorStatus(context.Background())
	if coldLister.calls != 1 {
		t.Fatalf("status after tool refresh must not call lister, calls = %d", coldLister.calls)
	}
	if !strings.Contains(refreshedStatus.Account, "2 configured, 1 online, 2 synced") {
		t.Fatalf("refreshed status account = %q", refreshedStatus.Account)
	}

	// Summary and models tools also refresh an expired cache.
	expired.knownAt = now.Add(-time.Hour)
	callToolOK(t, expired, toolSummary, `{"window":"today"}`)
	if expiredLister.calls != 1 {
		t.Fatalf("toolSummary should refresh expired known machines, lister calls = %d", expiredLister.calls)
	}
	expired.knownAt = now.Add(-time.Hour)
	callToolOK(t, expired, toolModels, `{"window":"today"}`)
	if expiredLister.calls != 2 {
		t.Fatalf("toolModels should refresh expired known machines, lister calls = %d", expiredLister.calls)
	}
}

func hexEscape(code int) string {
	const digits = "0123456789ABCDEF"
	return string([]byte{'\\', 'u', digits[(code>>12)&0xf], digits[(code>>8)&0xf], digits[(code>>4)&0xf], digits[code&0xf]})
}

func TestConnectorStrictJSONLoneSurrogatesAcrossSeeds(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Box \U0001F600", row("2026-12-27", RuntimeCodex, "gpt-test", "high", Counters{Steps: 1})),
	}
	a := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box \U0001F600", Online: true}}, records)

	out := callToolOK(t, a, toolSummary, `{"window":"today","machine":"Box \uD83D\uDE00"}`)
	if !strings.Contains(out, `"steps": 1`) {
		t.Fatalf("valid surrogate pair failed to match computer: %s", out)
	}

	var parsed summaryArgs
	if err := decodeStrictObject(json.RawMessage(`{"machine":"box\\uD800"}`), summaryArgKeys, &parsed); err != nil {
		t.Fatalf("escaped backslash before uD800 must be accepted by JSON decoder: %v", err)
	}

	loneCases := []struct {
		name string
		raw  string
	}{
		{"lone high end", `{"machine":"Box\uD800"}`},
		{"lone high max", `{"machine":"\uDBFF"}`},
		{"lone low min", `{"machine":"\uDC00"}`},
		{"lone low max", `{"machine":"Box\uDFFF"}`},
		{"high then ascii", `{"machine":"\uD83Da"}`},
		{"high then non-low unicode", `{"machine":"\uD83D\u0041"}`},
		{"high then high then low", `{"machine":"\uD83D\uD83D\uDE00"}`},
		{"valid pair then lone low", `{"machine":"\uD83D\uDE00\uDC00"}`},
		{"odd backslashes before lone high", `{"machine":"box\\\uD800"}`},
		{"lowercase hex lone surrogate", `{"machine":"\ud800"}`},
		{"lone surrogate in window", `{"window":"\uD800"}`},
	}
	for _, tc := range loneCases {
		var dst summaryArgs
		err := decodeStrictObject(json.RawMessage(tc.raw), summaryArgKeys, &dst)
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != "invalid_params" {
			t.Fatalf("decodeStrictObject(%s: %s) = %v, want invalid_params", tc.name, tc.raw, err)
		}
		_, err = mustToolCall(t, a, toolSummary, tc.raw)
		if !errors.As(err, &extErr) || extErr.Code != "invalid_params" {
			t.Fatalf("toolSummary(%s: %s) = %v, want invalid_params", tc.name, tc.raw, err)
		}
	}

	const numSeeds = 16
	var validPairChecks, loneRejected, escapedLiteralAccepted int
	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15+53))
		for i := 0; i < 20; i++ {
			hi := 0xD800 + rng.IntN(0x400)
			lo := 0xDC00 + rng.IntN(0x400)
			prefix := strings.Repeat("a", rng.IntN(5))
			suffix := strings.Repeat("b", rng.IntN(5))

			rawValid := []byte(`{"machine":"` + prefix + hexEscape(hi) + hexEscape(lo) + suffix + `"}`)
			var s summaryArgs
			if err := decodeStrictObject(rawValid, summaryArgKeys, &s); err != nil {
				t.Fatalf("seed %d valid pair rejected: %s -> %v", seed, rawValid, err)
			}
			validPairChecks++

			var rawLone []byte
			if rng.IntN(2) == 0 {
				rawLone = []byte(`{"machine":"` + prefix + hexEscape(hi) + suffix + `"}`)
			} else {
				rawLone = []byte(`{"machine":"` + prefix + hexEscape(lo) + suffix + `"}`)
			}
			var s2 summaryArgs
			if err := decodeStrictObject(rawLone, summaryArgKeys, &s2); err == nil {
				t.Fatalf("seed %d lone surrogate unexpectedly accepted: %s", seed, rawLone)
			}
			loneRejected++

			slashes := strings.Repeat(`\\`, rng.IntN(3)+1)
			rawEsc := []byte(`{"machine":"` + prefix + slashes + hexEscape(hi)[1:] + suffix + `"}`)
			var s3 summaryArgs
			if err := decodeStrictObject(rawEsc, summaryArgKeys, &s3); err != nil {
				t.Fatalf("seed %d escaped literal rejected: %s -> %v", seed, rawEsc, err)
			}
			escapedLiteralAccepted++
		}
	}
	if validPairChecks == 0 || loneRejected == 0 || escapedLiteralAccepted == 0 {
		t.Fatalf("anti-vacuity failed: valid=%d lone=%d escaped=%d", validPairChecks, loneRejected, escapedLiteralAccepted)
	}
}
