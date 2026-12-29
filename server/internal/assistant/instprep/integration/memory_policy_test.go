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
	"github.com/nwverse/persona/server/internal/assistant/settings/promptprofile"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// SHA-256 of the unmodified main branch fixtures at 52a971d3e2.
// Each row covers the full MCP catalog and both snapshot profiles.
var memoryOffBytes = map[string]struct{ catalog, standard, direct string }{
	"main-1": {
		"4fc48dd64f4e4b983d91b7f1f599911d0691e63182f257f0d56924e4422d7a33",
		"18eb9d0aa2120f881dba6250764254aaed0d0fdd814e69c7be2d5228899ac489",
		"2135d4d3c2d2d52cd63d691f4b30ec8a9a786afb76ff5b0f2445bd9f65b763e7",
	},
	"lead-1": {
		"5bdab55b6605e330e0dac655f926a52c74d61911dc03d3b6ffd897bc5743cb79",
		"972928d89ea8e60ca57f8c1f131d6b02e44871cbb451b551b66ba978a0aef018",
		"a85f31e9e8bea3c82574a032470c34137718d301ec82e9b9793295a1dc62e3dd",
	},
	"worker": {
		"52dc68fa9e4961dc6b58c89b46445a5e2dec7ce0f557515d67f812e7c9e5cec0",
		"50f6f97bafec1edd18bcf7c47497dae3a1e427d1af87291f907c2a1e82c0466b",
		"50f6f97bafec1edd18bcf7c47497dae3a1e427d1af87291f907c2a1e82c0466b",
	},
}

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
			cfg := assistant.Settings{Main: "main-1", Leaders: []string{"lead-1"}, MachineID: "server", OrchestrationPolicy: "autonomous", Zone: timezone.Named("UTC")}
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
				cfg := assistant.Settings{Main: "main-1", Leaders: []string{"lead-1"}, MachineID: "server", OrchestrationPolicy: "autonomous", Zone: timezone.Named("UTC")}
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
