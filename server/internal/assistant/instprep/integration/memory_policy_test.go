package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistant/settings/promptprofile"
	"github.com/nwverse/persona/server/internal/assistant/settings/savedtest"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// SHA-256 of the full MCP catalog and both context-snapshot profiles for the
// fixture sessions. Catalogs follow the intentional tool contract changes
// reviewed against the 52a971d3e2 fixtures; the main and lead snapshots are
// unchanged. The worker snapshot gained only the ordinary-conversation
// paragraph (see ordinaryConversationGuidance); the strip assertion below
// removes it and must recover workerSnapshotBeforeOrdinaryGuidance.
var memoryOffBytes = map[string]struct{ catalog, standard, direct string }{
	"main-1": {
		"f3475005dce4c0a5a898595ab6e6cac1ace9277a9321aa04a6757ceeb2f63ecc",
		"18eb9d0aa2120f881dba6250764254aaed0d0fdd814e69c7be2d5228899ac489",
		"2135d4d3c2d2d52cd63d691f4b30ec8a9a786afb76ff5b0f2445bd9f65b763e7",
	},
	"lead-1": {
		"1dd83ec926f560bb0e551a08f2c88b89dd7e8f1081dd46562f98e3e211a63658",
		"972928d89ea8e60ca57f8c1f131d6b02e44871cbb451b551b66ba978a0aef018",
		"a85f31e9e8bea3c82574a032470c34137718d301ec82e9b9793295a1dc62e3dd",
	},
	"worker": {
		"52dc68fa9e4961dc6b58c89b46445a5e2dec7ce0f557515d67f812e7c9e5cec0",
		"dee9314dcd5be4882fbaced6b70d48db6912261115e56dc68d3320f9d8152a34",
		"dee9314dcd5be4882fbaced6b70d48db6912261115e56dc68d3320f9d8152a34",
	},
}

// workerSnapshotBeforeOrdinaryGuidance is the worker snapshot hash at
// 52a971d3e2. The only later snapshot addition is ordinaryConversationGuidance.
const workerSnapshotBeforeOrdinaryGuidance = "50f6f97bafec1edd18bcf7c47497dae3a1e427d1af87291f907c2a1e82c0466b"

// ordinaryConversationGuidance is the exact paragraph prepended to ordinary
// (without direct plan supervision) worker snapshots by the waiting-plan guidance change.
const ordinaryConversationGuidance = "**Ordinary conversation** (without direct plan supervision): writable `task_plan` calls normally pause on a Start card until the user taps Start (only read-only, explicitly requested, preapproved, or autonomous-eligible owner channel plans can start automatically). Avoid creating unnecessary waiting plan cards—handle lightweight work directly or hand off to a direction leader (`conversation_send`) when suitable. If a waiting plan is no longer needed, withdraw it with `task_plan_withdraw(plan_id, reason)`."

// Compare complete snapshots and ordered catalogs, including descriptions and
// schemas. Freeze the clock before building the snapshot, never trim its text.
func TestMemoryOffTurnAndCatalogBytes(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		ctx := t.Context()
		for _, direct := range []bool{false, true} {
			f := &instructionsFleet{order: []string{"server"}, sessions: map[string][]proto.Session{"server": {
				{SessionID: "main-1", MachineID: "server", Assistant: true},
				{SessionID: "lead-1", MachineID: "server", Assistant: true},
				{SessionID: "worker", MachineID: "server"},
			}}}
			store := &platformtest.MemStore{}
			cfg := assistant.Settings{Main: "main-1", Leaders: []string{"lead-1"}, MachineID: "server", Permissions: savedtest.Autonomous(permissions.Settings{}), Zone: timezone.Named("UTC")}
			cfg.Prompt.Turn(promptprofile.DirectKey, direct)
			if err := store.PutSetting(ctx, settings.ProfileKey, cfg); err != nil {
				t.Fatal(err)
			}
			s := assistant.New(assistant.Options{Hub: f, Devices: &fleetDevices{instructionsFleet: f}, Store: func() assistant.Store { return store }})
			for _, session := range f.sessions["server"] {
				id := session.SessionID
				raw, _ := json.Marshal(map[string]any{"assistant": session.Assistant, "session_id": id})
				out, handled, err := s.NodeRequest(ctx, "server", "mcp.tools", raw)
				if err != nil || !handled {
					t.Fatal(err, handled)
				}
				tools := out.(map[string]any)["tools"].([]proto.Tool)
				if len(tools) == 0 {
					t.Fatal("empty catalog")
				}
				if slices.ContainsFunc(tools, func(tool proto.Tool) bool { return tool.Name == "memory_remember" }) {
					t.Errorf("%s catalog unexpectedly exposes memory_remember without configured memory writes", id)
				}
				b, err := json.Marshal(tools)
				if err != nil {
					t.Fatal(err)
				}
				want := memoryOffBytes[id]
				if got := fmt.Sprintf("%x", sha256.Sum256(b)); got != want.catalog {
					t.Errorf("%s catalog changed: %s", id, got)
				}
				snapshot := want.standard
				if direct {
					snapshot = want.direct
				}
				for _, query := range []string{"first", "next"} {
					text := s.Context(ctx, assistant.ContextParams{MachineID: "server", SessionID: id, Query: query}).Text
					if strings.TrimSpace(text) == "" {
						t.Fatal("empty snapshot")
					}
					if got := fmt.Sprintf("%x", sha256.Sum256([]byte(text))); got != snapshot {
						t.Errorf("%s %s snapshot changed, direct=%t: %s", id, query, direct, got)
					}
					if id == "worker" {
						restored := strings.Replace(text, ordinaryConversationGuidance+"\n\n", "", 1)
						if got := fmt.Sprintf("%x", sha256.Sum256([]byte(restored))); got != workerSnapshotBeforeOrdinaryGuidance {
							t.Errorf("worker %s snapshot without the ordinary-conversation paragraph changed, direct=%t: %s", query, direct, got)
						}
					}
				}
			}
		}
	})
}

type writerExtension struct {
	platformtest.GuestExt
	knowledge.MemoryRetainer
}

func (*writerExtension) MemoryRetainConfigured() bool { return true }

type memoryFleet struct {
	*instructionsFleet
	off      bool
	prepared chan json.RawMessage
}

func (f *memoryFleet) Hello(ctx context.Context) (assistant.Hello, error) {
	h, err := f.instructionsFleet.Hello(ctx)
	h.Assistant.AutoMemoryOff = f.off
	return h, err
}

func (f *memoryFleet) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistant.DeviceAssistantPrepare {
		select {
		case f.prepared <- p.Params:
		default:
		}
	}
	return f.instructionsFleet.DeviceCall(ctx, p)
}

func TestPrimaryWriterPrepareAndDiscover(t *testing.T) {
	for _, direct := range []bool{false, true} {
		for _, off := range []bool{false, true} {
			inBubble(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				f := &memoryFleet{instructionsFleet: &instructionsFleet{order: []string{"server"}, sessions: map[string][]proto.Session{"server": {
					{SessionID: "main-1", MachineID: "server", Cwd: assistantDir, Assistant: true},
					{SessionID: "lead-1", MachineID: "server", Cwd: assistantDir, Assistant: true},
					{SessionID: "worker", MachineID: "server"},
				}}}, off: off, prepared: make(chan json.RawMessage, 1)}
				store := &platformtest.MemStore{}
				cfg := assistant.Settings{Main: "main-1", Leaders: []string{"lead-1"}, MachineID: "server", Permissions: savedtest.Autonomous(permissions.Settings{}), Zone: timezone.Named("UTC")}
				cfg.Prompt.Turn(promptprofile.DirectKey, direct)
				if err := store.PutSetting(ctx, settings.ProfileKey, cfg); err != nil {
					t.Fatal(err)
				}
				s := assistant.New(assistant.Options{Hub: f, Devices: &fleetDevices{instructionsFleet: f.instructionsFleet}, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
				s.SetExtensions(&writerExtension{})
				go s.Run(ctx)
				synctest.Wait()
				var start struct {
					Claude string                                 `json:"claude_md"`
					Other  nodeproto.AssistantInstructionVariants `json:"non_claude_instructions"`
				}
				select {
				case raw := <-f.prepared:
					if err := json.Unmarshal(raw, &start); err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatal("missing assistant.prepare")
				}
				for _, text := range []string{start.Claude, start.Other.Full, start.Other.Views} {
					if !strings.Contains(text, "## Memory") || !strings.Contains(text, "memory_remember") || !strings.Contains(text, "Never just say") || strings.Contains(text, "frontmatter") == off {
						t.Errorf("incomplete startup instructions, direct=%t autoOff=%t", direct, off)
					}
				}
				for _, session := range f.sessions["server"] {
					names := platformtest.ToolNames(t, ctx, s.NodeRequest, "server", session.SessionID, session.Assistant)
					if slices.Contains(names, "memory_remember") != session.Assistant {
						t.Errorf("%s: unexpected writer visibility", session.SessionID)
					}
				}
			})
		}
	}
}
