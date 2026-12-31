package startops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/workspace"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestWorkspaceStartCapability(t *testing.T) {
	external := proto.ExternalLauncherName("adapter", "target")
	tests := []struct {
		label, machine, name string
		agentType            string
		launcher             proto.Launcher
		listErr              error
		want                 extwire.StartUnavailableReason
	}{
		{label: "no device", name: "local", want: extwire.StartNoDevice},
		{label: "missing device", machine: "machine", name: "local", listErr: fmt.Errorf("list: %w", assistantwire.ErrNoDevice), want: extwire.StartNoDevice},
		{label: "missing device across bus", machine: "machine", name: "local", listErr: &rpc.Error{Code: devicewire.CodeNoDevice}, want: extwire.StartNoDevice},
		{label: "offline", machine: "machine", name: "local", listErr: fmt.Errorf("list: %w", apierr.ErrOffline), want: extwire.StartMachineOffline},
		{label: "reconnecting", machine: "machine", name: "local", listErr: fmt.Errorf("list: %w", apierr.ErrReconnecting), want: extwire.StartNodeReconnecting},
		{label: "offline across bus", machine: "machine", name: "local", listErr: &rpc.Error{Code: devicewire.CodeMachineOffline}, want: extwire.StartMachineOffline},
		{label: "reconnecting across bus", machine: "machine", name: "local", listErr: &rpc.Error{Code: devicewire.CodeNodeReconnecting}, want: extwire.StartNodeReconnecting},
		{label: "unreadable", machine: "machine", name: "local", listErr: context.DeadlineExceeded, want: extwire.StartLauncherUnavailable},
		{label: "empty list", machine: "machine", name: "local", want: extwire.StartLauncherUnavailable},
		{label: "empty name", machine: "machine", launcher: proto.Launcher{Name: "claude"}, want: extwire.StartLauncherUnavailable},
		{label: "missing launcher", machine: "machine", name: "local", launcher: proto.Launcher{Name: "claude"}, want: extwire.StartLauncherUnavailable},
		{label: "agy", machine: "machine", name: "local", launcher: proto.Launcher{Name: "local", Agent: "agy"}, want: extwire.StartLauncherUnsupported},
		{label: "codex", machine: "machine", name: "local", agentType: "codex", launcher: proto.Launcher{Name: "local", Agent: "claude"}, want: extwire.StartLauncherUnsupported},
		{label: "assistant runtime", machine: "machine", name: "local", launcher: proto.Launcher{Name: "local", Agent: "claude", Assistant: true}, want: extwire.StartLauncherUnsupported},
		{label: "external identity", machine: "machine", name: external, launcher: proto.Launcher{Name: external, Agent: "claude", Source: "path"}, want: extwire.StartLauncherUnsupported},
		{label: "unsupported source", machine: "machine", name: "local", launcher: proto.Launcher{Name: "local", Agent: "claude", Source: "runtime"}, want: extwire.StartLauncherUnsupported},
		{label: "native claude", machine: "machine", name: "claude", launcher: proto.Launcher{Name: "claude"}},
		{label: "native claude via path", machine: "machine", name: "local", launcher: proto.Launcher{Name: "local", Agent: "claude", Source: "path"}},
		{label: "native claude via zshrc", machine: "machine", name: "local", agentType: "claude", launcher: proto.Launcher{Name: "local", Source: "zshrc"}},
		{label: "native claude via persona", machine: "machine", name: "local", launcher: proto.Launcher{Name: "local", Agent: "claude", Source: "persona"}},
	}
	for _, test := range tests {
		t.Run(test.label, func(t *testing.T) {
			turns := WorkspaceTurns{launchers: func(_ context.Context, machine string) ([]assistantwire.ConfiguredLauncher, error) {
				if machine == "" || machine != test.machine {
					t.Fatalf("probed unexpected machine %q", machine)
				}
				if test.launcher.Name == "" {
					return nil, test.listErr
				}
				return []assistantwire.ConfiguredLauncher{{Launcher: test.launcher, AgentType: test.agentType}}, test.listErr
			}}
			_, err := turns.checkStart(t.Context(), test.machine, test.name)
			if got := WorkspaceStartReason(err); got != test.want || (test.want == "" && err != nil) ||
				(test.want != "" && !errors.Is(err, ErrWorkspaceStartUnavailable)) {
				t.Fatalf("checkStart: got %q (%v), want %q", got, err, test.want)
			}
		})
	}
}

func TestWorkspaceQueueFormats(t *testing.T) {
	ordinary := db.ExtensionTurnInput{Text: "hello"}
	raw, err := marshalWorkspace(ordinary, "")
	var legacy struct{ Workspace *db.ExtensionTurnInput }
	if err != nil || json.Unmarshal(raw, &legacy) != nil || legacy.Workspace == nil || *legacy.Workspace != ordinary {
		t.Fatalf("ordinary envelope changed: %s", raw)
	}
	protected := ordinary
	protected.Policy = &workspace.Policy{Space: "notes"}
	if _, err := DecodeWorkspace(nil, &protected, false); err == nil {
		t.Fatal("accepted an unstamped protected operation")
	}
	protected.Revision = 1
	if _, err := DecodeWorkspace(&ordinary, &protected, false); err == nil {
		t.Fatal("accepted two workspaces")
	}
	if _, err := DecodeWorkspace(nil, &protected, true); err == nil {
		t.Fatal("accepted another launch path")
	}
	if _, err := DecodeWorkspace(&protected, nil, false); err == nil {
		t.Fatal("accepted protected work in a legacy envelope")
	}
}

func TestWorkspaceSegmentNegotiation(t *testing.T) {
	for _, tc := range []struct {
		reply string
		want  workspace.StartMode
	}{
		{`{"engine":"agy|runtime:agy","registered":true,"prepare":true}`, ""},
		{`{"engine":"agy|runtime:remote","registered":true,"prepare":true,"empty_prepare":"empty_prepare_v1"}`, ""},
		{`{"engine":"agy|runtime:agy","registered":true,"prepare":true,"empty_prepare":"future"}`, ""},
		{`{"engine":"agy|runtime:agy","registered":true,"prepare":true,"empty_prepare":"empty_prepare_v1"}`, workspace.EmptyPrepare},
	} {
		turns := WorkspaceTurns{launchers: func(context.Context, string) ([]assistantwire.ConfiguredLauncher, error) {
			return []assistantwire.ConfiguredLauncher{{Launcher: proto.Launcher{Name: "agy", Agent: "agy", Assistant: true}}, {Launcher: proto.Launcher{Name: "codex", Agent: "codex"}}}, nil
		}, segment: func(_ context.Context, _ assistantwire.SessionRef, method string, p map[string]any) (json.RawMessage, error) {
			if method != "assistant.segment.check" || p["launcher"] != "agy" {
				t.Fatal(method, p)
			}
			return json.RawMessage(tc.reply), nil
		}}
		mode, err := turns.checkStart(t.Context(), "m", "agy")
		if mode != tc.want || (err == nil) != (mode == workspace.EmptyPrepare) {
			t.Fatalf("check %s: %s %v", tc.reply, mode, err)
		}
		_, err = turns.checkStart(t.Context(), "m", "codex")
		if TurnErrorBody("", "", 0, err)["start_unavailable_reason"] != extwire.StartLauncherUnsupported {
			t.Fatal("codex did not fail closed")
		}
	}
}
