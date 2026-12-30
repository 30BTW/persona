package integration_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/skillimport"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type skillImportNodeHandler func(device string, raw json.RawMessage) (any, error)

type skillImportTestHub struct {
	mu       sync.Mutex
	devices  []assistant.Device
	nodes    map[string]skillImportNodeHandler
	pending  []proto.Interaction
	seenCard map[string]bool
	cards    chan proto.Interaction
}

func newSkillImportTestHub(root string) *skillImportTestHub {
	i := &assistantskills.Importer{}
	return &skillImportTestHub{
		devices: []assistant.Device{{ID: "server", Home: root, Name: "Example computer"}},
		nodes: map[string]skillImportNodeHandler{
			"skills.import": func(_ string, raw json.RawMessage) (any, error) {
				var in struct {
					assistantskills.ImportRequest
					Dir, Scope string
				}
				if err := json.Unmarshal(raw, &in); err != nil {
					return nil, err
				}
				out, err := i.Import(context.Background(), assistantskills.ImportTarget{Scope: in.Scope, Cwd: filepath.Join(root, in.Dir)}, in.ImportRequest)
				var coded *assistantskills.ImportError
				if errors.As(err, &coded) {
					return nil, &rpc.Error{Code: coded.Code, Message: "private filesystem details"}
				}
				return out, err
			},
		},
		seenCard: map[string]bool{},
		cards:    make(chan proto.Interaction, 16),
	}
}

func (*skillImportTestHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Owner:     "owner",
		Locale:    "en",
		Assistant: assistant.Placement{MachineID: "server", Machines: []string{"server"}},
	}, nil
}

func (h *skillImportTestHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	if call.Method == assistant.DeviceDevicesList {
		devs := slices.Clone(h.devices)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"devices": devs, "complete": true})
	}
	fn := h.nodes[call.Method]
	h.mu.Unlock()
	if fn != nil {
		out, err := fn(call.Device, call.Params)
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}
	return json.RawMessage(`{}`), nil
}

func (*skillImportTestHub) CredentialRevoked(context.Context, string) (bool, error) {
	return false, nil
}
func (*skillImportTestHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*skillImportTestHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*skillImportTestHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*skillImportTestHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*skillImportTestHub) Tell(string, any) error                                   { return nil }

func (h *skillImportTestHub) Snapshot(_ context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	h.mu.Lock()
	h.pending = slices.Clone(snap.Interactions)
	for _, ix := range snap.Interactions {
		if ix.ID != "" && !h.seenCard[ix.ID] {
			h.seenCard[ix.ID] = true
			select {
			case h.cards <- ix:
			default:
			}
		}
	}
	h.mu.Unlock()
	return assistant.SnapshotResult{OK: true}, nil
}

func (h *skillImportTestHub) pendingCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.pending)
}

func (h *skillImportTestHub) awaitCard(t *testing.T) (proto.Interaction, bool) {
	t.Helper()
	select {
	case card := <-h.cards:
		return card, true
	case <-time.After(5 * time.Second):
		return proto.Interaction{}, false
	}
}

func skillImportCall(ctx context.Context, s *assistant.Service, name, args string) proto.ToolResult {
	return s.Tool(ctx, assistant.ToolCall{Name: name, MachineID: "server", SessionID: "c1", Arguments: json.RawMessage(args)})
}

func mcpSkillFixture(t *testing.T) (*assistant.Service, *skillImportTestHub, []byte, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", filepath.Join(root, "skills"))
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", filepath.Join(root, "plugins"))
	hub := newSkillImportTestHub(root)
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create("SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("---\nname: example-skill\ndescription: A synthetic skill.\n---\n# Example\n"))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	st := &platformtest.MemStore{}
	// Legacy S2 skill-import fixture (#23568): disable tool folding so skill_import is exposed directly.
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":   "server",
		"tool_folding": false,
	}); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	t.Cleanup(s.Close)
	return s, hub, b.Bytes(), filepath.Join(root, "skills", "example-skill")
}

func skillToolResult(t *testing.T, s *assistant.Service, in skillimport.ImportInput) skillimport.ImportOutput {
	t.Helper()
	raw, _ := json.Marshal(in)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := skillImportCall(ctx, s, "skill_import", string(raw))
	var out skillimport.ImportOutput
	if result.IsError || json.Unmarshal([]byte(result.Content[0].Text), &out) != nil {
		t.Fatalf("skill import %s: %+v", in.Op, result)
	}
	return out
}

func answerSkillImportCard(t *testing.T, s *assistant.Service, hub *skillImportTestHub, answer proto.Resolution, inspect func(proto.Interaction)) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		card, ok := hub.awaitCard(t)
		if !ok {
			t.Error("no import confirmation card")
			return
		}
		inspect(card)
		raw, _ := json.Marshal(answer)
		if _, err := s.Action(context.Background(), assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
			t.Error(err)
		}
	}()
	return done
}

func TestSkillImportToolPreviewApproveStatusAndUndo(t *testing.T) {
	s, hub, archive, installedPath := mcpSkillFixture(t)
	preview := skillToolResult(t, s, skillimport.ImportInput{ImportRequest: assistantskills.ImportRequest{Op: "preview", Archive: archive}})
	if preview.Status != "previewed" || preview.Name != "example-skill" || preview.Environment == "" || hub.pendingCount() != 0 {
		t.Fatalf("preview: %+v", preview)
	}
	allow := true
	done := answerSkillImportCard(t, s, hub, proto.Resolution{Allow: &allow}, func(card proto.Interaction) {
		if card.ToolName != "skill_import" || !strings.Contains(card.Summary, "Example computer") || !strings.Contains(card.Summary, "example-skill") || bytes.Contains(card.ToolInput, []byte("archive")) {
			t.Errorf("unsafe or incomplete install card: %+v", card)
		}
		if _, err := os.Stat(installedPath); !os.IsNotExist(err) {
			t.Error("skill installed before approval")
		}
	})
	installed := skillToolResult(t, s, skillimport.ImportInput{ImportRequest: assistantskills.ImportRequest{Op: "install", Archive: archive, Reference: preview.Reference}, Environment: preview.Environment})
	<-done
	if installed.Status != "installed" {
		t.Fatalf("install: %+v", installed)
	}
	status := skillToolResult(t, s, skillimport.ImportInput{ImportRequest: assistantskills.ImportRequest{Op: "status", Reference: preview.Reference}, Environment: preview.Environment})
	if status.Reference != installed.Reference || status.Status != "installed" {
		t.Fatalf("recovery from original preview: %+v", status)
	}
	done = answerSkillImportCard(t, s, hub, proto.Resolution{Allow: &allow}, func(proto.Interaction) {})
	undone := skillToolResult(t, s, skillimport.ImportInput{ImportRequest: assistantskills.ImportRequest{Op: "undo", Reference: installed.Reference}, Environment: installed.Environment})
	<-done
	if undone.Status != "undone" || undone.Recovery == "" {
		t.Fatalf("undo: %+v", undone)
	}
	if _, err := os.Stat(filepath.Join(undone.Recovery, "SKILL.md")); err != nil {
		t.Fatal("undo lost recovery data", err)
	}
}

func TestSkillImportToolRefusesUnapprovedChangedAndForgedRequests(t *testing.T) {
	s, hub, archive, installedPath := mcpSkillFixture(t)
	preview := skillToolResult(t, s, skillimport.ImportInput{ImportRequest: assistantskills.ImportRequest{Op: "preview", Archive: archive}})
	for _, raw := range []string{`null`, `{"op":"preview","archive":null}`, `{"op":"preview","path":"/arbitrary"}`, `{"op":"preview","machine_id":"other"}`, `{"op":"undo","reference":"fake"}`, `{"op":"preview","archive":"UEs="} {}`} {
		if out := skillImportCall(context.Background(), s, "skill_import", raw); !out.IsError || hub.pendingCount() != 0 {
			t.Fatalf("accepted forged request: %s: %+v", raw, out)
		}
	}
	request := skillimport.ImportInput{ImportRequest: assistantskills.ImportRequest{Op: "install", Archive: archive, Reference: preview.Reference}, Environment: preview.Environment}
	allow := true
	for _, answer := range []proto.Resolution{{Allow: &allow, AnsweredBy: "assistant"}, {Allow: new(bool)}, {Dismiss: true}} {
		done := answerSkillImportCard(t, s, hub, answer, func(proto.Interaction) {})
		raw, _ := json.Marshal(request)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		out := skillImportCall(ctx, s, "skill_import", string(raw))
		<-done
		cancel()
		if out.IsError {
			t.Fatalf("decline: %+v", out)
		}
		if _, err := os.Stat(installedPath); !os.IsNotExist(err) {
			t.Fatal("unapproved install")
		}
	}
	request.Environment = "another environment"
	raw, _ := json.Marshal(request)
	if out := skillImportCall(context.Background(), s, "skill_import", string(raw)); !out.IsError || hub.pendingCount() != 0 || !strings.Contains(out.Content[0].Text, "skill_environment_changed") {
		t.Fatalf("stale environment: %+v", out)
	}
	request.Environment, request.Archive = preview.Environment, append(archive, 0)
	done := answerSkillImportCard(t, s, hub, proto.Resolution{Allow: &allow}, func(proto.Interaction) {})
	raw, _ = json.Marshal(request)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out := skillImportCall(ctx, s, "skill_import", string(raw))
	<-done
	if !out.IsError || !strings.Contains(out.Content[0].Text, "skill_import_changed") || strings.Contains(out.Content[0].Text, "private filesystem") {
		t.Fatalf("changed archive: %+v", out)
	}
}

func TestSkillImportToolRechecksTargetAfterApproval(t *testing.T) {
	s, hub, archive, installedPath := mcpSkillFixture(t)
	preview := skillToolResult(t, s, skillimport.ImportInput{ImportRequest: assistantskills.ImportRequest{Op: "preview", Archive: archive}})
	allow := true
	done := answerSkillImportCard(t, s, hub, proto.Resolution{Allow: &allow}, func(proto.Interaction) {
		// A changed home changes the execution directory without changing the machine id.
		hub.mu.Lock()
		hub.devices[0].Home += "/changed"
		hub.mu.Unlock()
		s.FleetEvent(context.Background(), assistantwire.EventDevicesChanged, nil)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, _ := json.Marshal(skillimport.ImportInput{ImportRequest: assistantskills.ImportRequest{Op: "install", Archive: archive, Reference: preview.Reference}, Environment: preview.Environment})
	out := skillImportCall(ctx, s, "skill_import", string(raw))
	<-done
	if !out.IsError || !strings.Contains(out.Content[0].Text, "skill_environment_changed") {
		t.Fatalf("changed target: %+v", out)
	}
	if _, err := os.Stat(installedPath); !os.IsNotExist(err) {
		t.Fatal("changed target installed a skill")
	}
}

func TestSkillImportToolLostResponseIsRecoverableWithoutReplay(t *testing.T) {
	s, hub, archive, _ := mcpSkillFixture(t)
	preview := skillToolResult(t, s, skillimport.ImportInput{ImportRequest: assistantskills.ImportRequest{Op: "preview", Archive: archive}})
	hub.mu.Lock()
	call := hub.nodes["skills.import"]
	hub.nodes["skills.import"] = func(device string, raw json.RawMessage) (any, error) {
		out, err := call(device, raw)
		var in assistantskills.ImportRequest
		_ = json.Unmarshal(raw, &in)
		if err == nil && in.Op == "install" {
			return nil, errors.New("private transport details after publication")
		}
		return out, err
	}
	hub.mu.Unlock()
	allow := true
	done := answerSkillImportCard(t, s, hub, proto.Resolution{Allow: &allow}, func(proto.Interaction) {})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, _ := json.Marshal(skillimport.ImportInput{ImportRequest: assistantskills.ImportRequest{Op: "install", Archive: archive, Reference: preview.Reference}, Environment: preview.Environment})
	out := skillImportCall(ctx, s, "skill_import", string(raw))
	<-done
	if !out.IsError || !strings.Contains(out.Content[0].Text, "outcome may be unknown") || strings.Contains(out.Content[0].Text, "private transport") {
		t.Fatalf("uncertain result: %+v", out)
	}
	status := skillToolResult(t, s, skillimport.ImportInput{ImportRequest: assistantskills.ImportRequest{Op: "status", Reference: preview.Reference}, Environment: preview.Environment})
	if status.Status != "installed" || status.Reference == preview.Reference {
		t.Fatalf("lost install receipt was not recovered: %+v", status)
	}
	if hub.pendingCount() != 0 {
		t.Fatal("receipt query requested approval or replayed the install")
	}
}
