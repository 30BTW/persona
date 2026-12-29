package doctor_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/claudeplugin"
	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDoctorClaudePlugin(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.Ja, i18n.ZhHans} {
		for _, state := range []string{proto.ClaudePluginClaudeMissing, proto.ClaudePluginInstalled, proto.ClaudePluginOutdated, proto.ClaudePluginNotInstalled, proto.ClaudePluginDisabled, proto.ClaudePluginError, "version-mismatch"} {
			for _, fix := range []bool{false, true} {
				var ops []claudeplugin.Op
				c, include, fixed := doctor.CheckClaudePlugin(context.Background(), lang, fix, func(_ context.Context, op claudeplugin.Op) (proto.ClaudePlugin, error) {
					ops = append(ops, op)
					st := proto.ClaudePlugin{State: state, Bundled: "1.0.0", Version: "1.0.0"}
					if state == "version-mismatch" {
						st.State, st.Version = proto.ClaudePluginInstalled, "0.9.0"
					}
					if op == claudeplugin.OpInstall {
						st.State, st.Version = proto.ClaudePluginInstalled, st.Bundled
					}
					if state == proto.ClaudePluginError {
						return st, errors.New("installation failed")
					}
					return st, nil
				})
				wantFix := fix && state != proto.ClaudePluginClaudeMissing && state != proto.ClaudePluginInstalled
				wantOps := []claudeplugin.Op{claudeplugin.OpStatus}
				if wantFix {
					wantOps = append(wantOps, claudeplugin.OpInstall)
				}
				if include != (state != proto.ClaudePluginClaudeMissing) || fixed != (wantFix && state != proto.ClaudePluginError) || !slices.Equal(ops, wantOps) {
					t.Fatalf("%s/%s fix=%v: %+v, include=%v fixed=%v ops=%v", lang, state, fix, c, include, fixed, ops)
				}
				if include && (c.Name != "claude-plugin" || c.Detail == "" || strings.HasPrefix(c.Detail, "node-doctor.")) {
					t.Fatalf("unlocalized check: %+v", c)
				}
				if include && ((c.Status == doctor.DoctorOK) != (state == proto.ClaudePluginInstalled || fixed) || (c.Hint == "") != (c.Status == doctor.DoctorOK)) {
					t.Fatalf("%s fix=%v: %+v", state, fix, c)
				}
			}
		}
	}
}

func TestDoctorClaudePluginFixRecorded(t *testing.T) {
	dir := t.TempDir()
	if err := assistantskills.WritePlugin(filepath.Join(dir, "agent-plugin")); err != nil {
		t.Fatal(err)
	}
	installed := false
	m := &claudeplugin.Manager{
		DataDir: t.TempDir(),
		Dirs:    []string{t.TempDir()},
		Bundle:  &claudeplugin.Bundle{Name: "persona", Market: "test", Version: "1.0.0"},
		FindClaude: func(context.Context) (claudeplugin.Claude, bool) {
			return claudeplugin.Claude{Exe: "claude", Version: "2.1.300"}, true
		},
		Run: func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
			if args[1] == "list" && installed {
				return []byte(`[{"id":"persona@test","version":"1.0.0","scope":"user","enabled":true}]`), nil
			}
			if args[1] == "list" {
				return []byte(`[]`), nil
			}
			installed = args[1] == "install" || installed
			return []byte(`{"outcome":"ok"}`), nil
		},
	}
	opts := doctor.Options{
		Dir:             dir,
		Bin:             filepath.Join(dir, "personad"),
		NodeSock:        filepath.Join(dir, "n.sock"),
		RuntimeSock:     filepath.Join(dir, "r.sock"),
		HerdrSock:       filepath.Join(dir, "h.sock"),
		ClaudeConfigDir: t.TempDir(),
		ClaudeVersion:   func(context.Context) string { return "2.1.5" },
		GenerateFiles:   func(_, _ string) ([]doctor.GeneratedFile, error) { return nil, nil },
		WriteFiles:      func(_ string, _ []doctor.GeneratedFile) error { return nil },
		SandboxOn:       func(string) (bool, string) { return false, "" },
		SandboxProbe:    func() sandbox.Support { return sandbox.Support{OS: "darwin", SandboxExec: true} },
		ReadSandboxStatus: func(string) map[string]doctor.SandboxStatus {
			return map[string]doctor.SandboxStatus{}
		},
		ClaudePlugin: func(ctx context.Context, lang i18n.Lang, fix bool) (doctor.Check, bool, bool) {
			return doctor.CheckClaudePlugin(ctx, lang, fix, m.Do)
		},
		Fix: true,
	}
	rep := doctor.Run(context.Background(), opts)
	var found *doctor.Check
	for i := range rep.Checks {
		if rep.Checks[i].Name == "claude-plugin" {
			found = &rep.Checks[i]
			break
		}
	}
	if !installed || !slices.Equal(rep.Fixed, []string{"claude-plugin"}) || found == nil || found.Status != doctor.DoctorOK {
		t.Fatalf("fix was not recorded: %+v", rep)
	}
}
