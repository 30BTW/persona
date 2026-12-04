//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A computer whose shell defines another Claude launcher omits plain "claude" from launchers.list while reporting
// claude_version in node.info (#4660). The execution layer must still expose native:claude and the "claude" alias,
// allow starting an Agent on plain claude, and omit native:claude on computers that do not report claude_version.
func TestNativeClaudeChannelFromClaudeVersion(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	f.devices = []Device{
		{ID: "box-alias", Name: "Workstation", Online: true, Reachable: true, ClaudeVersion: "2.1.322"},
		{ID: "box-no-version", Name: "No Claude", Online: true, Reachable: true},
		{ID: "box-empty-synced", Name: "Fresh Synced", Online: true, Reachable: true, ClaudeVersion: "2.1.322"},
		{ID: "box-unsynced", Name: "Fresh Unsynced", Online: true, Reachable: true, ClaudeVersion: "2.1.322"},
		{ID: "box-listed", Name: "Plain Listed", Online: true, Reachable: true, ClaudeVersion: "2.1.322"},
	}
	for _, dev := range f.devices {
		f.sessions[dev.ID] = nil
	}
	f.zshrc = map[string][]proto.Launcher{
		"box-alias": {
			{Name: "work-claude", BaseURL: "https://gw.example.com", Source: "zshrc"},
			{Name: "agy", Agent: "agy", Source: "agy"},
		},
		"box-no-version": {
			{Name: "work-claude", BaseURL: "https://gw.example.com", Source: "zshrc"},
		},
		"box-empty-synced": {},
		"box-listed": {
			{Name: "claude", Agent: "claude", Model: "claude-sonnet-4-6"},
		},
	}
	s.models.zshrcMu.Lock()
	s.models.zshrc = map[string][]proto.Launcher{
		"box-alias":        f.zshrc["box-alias"],
		"box-no-version":   f.zshrc["box-no-version"],
		"box-empty-synced": {},
		"box-listed":       f.zshrc["box-listed"],
	}
	s.models.zshrcSync = map[string]LauncherSync{
		"box-alias":        {Machine: "box-alias", Name: "Workstation", State: "ok", SyncedAt: &now},
		"box-no-version":   {Machine: "box-no-version", Name: "No Claude", State: "ok", SyncedAt: &now},
		"box-empty-synced": {Machine: "box-empty-synced", Name: "Fresh Synced", State: "ok", SyncedAt: &now},
		"box-listed":       {Machine: "box-listed", Name: "Plain Listed", State: "ok", SyncedAt: &now},
	}
	s.models.zshrcMu.Unlock()

	f.answerNode(assistantwire.DeviceLaunchersModels, func(machine string, raw json.RawMessage) (any, error) {
		var req struct{ Name string }
		_ = json.Unmarshal(raw, &req)
		if machine == "box-alias" && req.Name == "claude" {
			return proto.LauncherModels{
				Agent: "claude",
				Models: []proto.AgentModel{
					{ID: "claude-opus-4-6", Name: "Claude Opus 4.6", Efforts: []string{"low", "high"}},
				},
			}, nil
		}
		return proto.LauncherModels{}, nil
	})
	if _, err := s.askLauncherModels(ctx, "box-alias", "claude", false); err != nil {
		t.Fatal(err)
	}

	d := s.execDecl(ctx)

	// 1. Computer with another Claude alias + claude_version gets native:claude and hydrated models.
	nativeCh, ok := d.channels[proto.NativeChannel("claude")]
	if !ok || nativeCh.Kind != proto.ChannelNative || nativeCh.Runtime != "claude" {
		t.Fatalf("native:claude channel = %+v (ok=%v)", nativeCh, ok)
	}
	if len(nativeCh.Models) != 1 || nativeCh.Models[0].Canonical != "claude-opus-4-6" {
		t.Fatalf("native:claude hydrated models = %+v", nativeCh.Models)
	}
	mrAlias := d.machines["box-alias"]
	if !mrAlias.Known || !slices.Contains(mrAlias.Runtimes, "claude") || !slices.Contains(mrAlias.Channels, proto.NativeChannel("claude")) ||
		!slices.Contains(mrAlias.Channels, proto.ShellChannel("work-claude")) {
		t.Fatalf("box-alias readiness = %+v", mrAlias)
	}

	// Validate route accepts native:claude on box-alias (both default and assistant purpose).
	for _, body := range []string{
		`{"spec":{"runtime":"claude","channel":"native:claude"},"machine":"box-alias"}`,
		`{"spec":{"runtime":"claude","channel":"native:claude"},"machine":"box-alias","purpose":"assistant"}`,
	} {
		code, resp := launcherCall(t, s, "POST", "/api/v1/execution/validate", body)
		if code != 200 {
			t.Fatalf("validate(%s) = %d %s", body, code, resp)
		}
		var v proto.CombinationVerdict
		if err := json.Unmarshal([]byte(resp), &v); err != nil {
			t.Fatal(err)
		}
		if v.Level != proto.CombinationAllowed {
			t.Fatalf("validate(%s) = %+v, want allowed", body, v)
		}
	}

	// Catalog route lists native:claude, the "claude" alias, and an allowed verdict on box-alias.
	code, catBody := launcherCall(t, s, "GET", "/api/v1/execution/catalog?machine=box-alias", "")
	if code != 200 {
		t.Fatalf("catalog = %d %s", code, catBody)
	}
	var cat proto.ExecutionCatalog
	if err := json.Unmarshal([]byte(catBody), &cat); err != nil {
		t.Fatal(err)
	}
	claudeAliases := 0
	for _, a := range cat.Aliases {
		if a.Launcher == "claude" {
			claudeAliases++
		}
	}
	if claudeAliases != 1 {
		t.Fatalf("claude alias count = %d, want 1 (%+v)", claudeAliases, cat.Aliases)
	}
	foundAllowed := false
	for _, v := range cat.Verdicts {
		if v.Spec.Runtime == "claude" && v.Spec.Channel == proto.NativeChannel("claude") && v.Level == proto.CombinationAllowed {
			foundAllowed = true
			break
		}
	}
	if !foundAllowed {
		t.Fatalf("catalog verdicts missing allowed native:claude on box-alias: %+v", cat.Verdicts)
	}

	// AgentStartParams with launcher="claude" succeeds on box-alias even though node's launchers.list omits claude.
	startParams, err := s.AgentStartParams(ctx, AgentStartParams{
		MachineID: "box-alias",
		Params:    map[string]any{"cwd": "/home/me/project", "launcher": "claude"},
		Lang:      "en",
	})
	if err != nil {
		t.Fatalf("AgentStartParams(box-alias, claude): %v", err)
	}
	if startParams["launcher"] != "claude" {
		t.Fatalf("AgentStartParams launcher = %v, want claude", startParams["launcher"])
	}

	// 2. Computer without claude_version (only a shell alias) does NOT get native:claude.
	mrNoVer := d.machines["box-no-version"]
	if slices.Contains(mrNoVer.Channels, proto.NativeChannel("claude")) {
		t.Fatalf("box-no-version unexpectedly has native:claude: %+v", mrNoVer)
	}
	vNoVer := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: proto.NativeChannel("claude")}, "box-no-version")
	if !vNoVer.blocked() || !slices.Contains(reasonCodes(vNoVer), proto.ReasonChannelNotReady) {
		t.Fatalf("box-no-version verdict = %+v, want blocked with channel_not_ready", vNoVer)
	}

	// 3. Computer with no shell launchers at all + claude_version gets native:claude (synced and unsynced alike).
	for _, mid := range []string{"box-empty-synced", "box-unsynced"} {
		mr := d.machines[mid]
		if !slices.Contains(mr.Runtimes, "claude") || !slices.Contains(mr.Channels, proto.NativeChannel("claude")) {
			t.Fatalf("%s readiness = %+v, want claude + native:claude", mid, mr)
		}
		v := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: proto.NativeChannel("claude")}, mid)
		if v.level() != proto.CombinationAllowed {
			t.Fatalf("%s native:claude verdict = %+v, want allowed", mid, v)
		}
	}
	// An unsynced computer still reports readiness_unknown (notice, not blocked) for other runtimes.
	vUnsyncedAgy := d.judge(proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy")}, "box-unsynced")
	if vUnsyncedAgy.blocked() || !slices.Contains(reasonCodes(vUnsyncedAgy), proto.ReasonReadinessUnknown) {
		t.Fatalf("box-unsynced agy verdict = %+v, want notice readiness_unknown", vUnsyncedAgy)
	}

	// 4. Computer that already lists plain "claude" does not duplicate runtime, channel, or alias.
	mrListed := d.machines["box-listed"]
	claudeRuntimes, claudeChannels := 0, 0
	for _, r := range mrListed.Runtimes {
		if r == "claude" {
			claudeRuntimes++
		}
	}
	for _, ch := range mrListed.Channels {
		if ch == proto.NativeChannel("claude") {
			claudeChannels++
		}
	}
	if claudeRuntimes != 1 || claudeChannels != 1 {
		t.Fatalf("box-listed duplicates: runtimes=%v channels=%v", mrListed.Runtimes, mrListed.Channels)
	}
}

// When no computer in the fleet reports claude_version or lists plain claude, native:claude is not declared at all.
func TestNativeClaudeAbsentWithoutClaudeVersion(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	f.devices = []Device{
		{ID: "box", Name: "Workstation", Online: true, Reachable: true},
	}
	s.models.zshrcMu.Lock()
	s.models.zshrc = map[string][]proto.Launcher{
		"box": {{Name: "work-claude", BaseURL: "https://gw.example.com", Source: "zshrc"}},
	}
	s.models.zshrcSync = map[string]LauncherSync{
		"box": {Machine: "box", Name: "Workstation", State: "ok", SyncedAt: &now},
	}
	s.models.zshrcMu.Unlock()

	d := s.execDecl(ctx)
	if _, ok := d.channels[proto.NativeChannel("claude")]; ok {
		t.Fatalf("native:claude declared without claude_version: %+v", d.channels)
	}
	if _, ok := d.alias("claude"); ok {
		t.Fatalf("claude alias declared without claude_version: %+v", d.aliases)
	}
	v := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: proto.NativeChannel("claude")}, "box")
	if !v.blocked() || !slices.Contains(reasonCodes(v), proto.ReasonChannelUnknown) {
		t.Fatalf("verdict without claude_version = %+v, want blocked channel_unknown", v)
	}
}

// withBindingTurn populates exec turn metadata for plain "claude" even when launchers.zshrc only lists shell aliases
// (plain claude comes from Device.ClaudeVersion).
func TestWithBindingTurnPlainClaudeWithShellAliasOnly(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	f.devices = []Device{
		{ID: "box", Name: "Workstation", Online: true, Reachable: true, ClaudeVersion: "2.1.322"},
	}
	s.models.zshrcMu.Lock()
	s.models.zshrc = map[string][]proto.Launcher{
		"box": {{Name: "work-claude", BaseURL: "https://gw.example.com", Source: "zshrc"}},
	}
	s.models.zshrcSync = map[string]LauncherSync{
		"box": {Machine: "box", Name: "Workstation", State: "ok", SyncedAt: &now},
	}
	s.models.zshrcMu.Unlock()

	params := map[string]any{}
	s.withBindingTurn(ctx, params, "claude", "", "")
	turn, ok := params["exec"].(proto.ExecTurn)
	if !ok || turn.Spec.Runtime != "claude" || turn.Spec.Channel != proto.NativeChannel("claude") {
		t.Fatalf("withBindingTurn(claude) params[exec] = %#v, want native:claude", params["exec"])
	}
}
