//go:build !assistant_shard || assistant_tools_prompts

package assistant

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// asideFoldingService has one source conversation of each assistant scene a side chat can be opened from, and a side
// chat of each, registered as the manager records them.
func asideFoldingService(t *testing.T, folding bool) *Service {
	t.Helper()
	f := newFakeHub().withMachine()
	rows := []proto.Session{
		proto.Session{SessionID: "main1", Assistant: true, Title: "Main chat", Status: proto.StatusIdle},
		proto.Session{SessionID: "lead1", Assistant: true, Title: "Garden", Status: proto.StatusIdle},
		proto.Session{SessionID: "ord1", Assistant: true, Title: "Trip", Status: proto.StatusIdle},
		proto.Session{SessionID: "space1", Assistant: true, Space: "family", Title: "Family", Status: proto.StatusIdle},
		proto.Session{SessionID: "side-main1", Assistant: true, Title: "Side", Status: proto.StatusIdle},
		proto.Session{SessionID: "side-lead1", Assistant: true, Title: "Side", Status: proto.StatusIdle},
		proto.Session{SessionID: "side-ord1", Assistant: true, Title: "Side", Status: proto.StatusIdle},
		proto.Session{SessionID: "side-space1", Assistant: true, Title: "Side", Status: proto.StatusIdle},
	}
	f.setSessions("server", slices.Clone(rows)...)
	d := newFleetDevs() // the node's mcp.tools discovery is a fleet request
	d.add("server", "Server")
	d.setSessions("server", slices.Clone(rows))
	s := newServiceOnOpts(t, f, &memStore{}, Options{Devices: d})
	setSettings(t, s, func(v *Settings) {
		v.MachineID, v.Main = "server", "main1"
		v.ToolFolding = ptr(folding)
	})
	spaceSupervised(s, "garden", "lead1") // lead1 leads a space, a registry-backed leader seat
	for _, source := range []string{"main1", "lead1", "ord1", "space1"} {
		s.originSet(t.Context(), "server", "side-"+source, OriginAside, source, "")
	}
	return s
}

// asideDiscovery is one mcp.tools reply as the node asks for it: a side chat's discovery carries tool_set "aside"
// (node normalizeMCPQuery).
func asideDiscovery(t *testing.T, s *Service, session string, side bool) assistantwire.MCPToolsReply {
	t.Helper()
	query := map[string]any{"assistant": true, "session_id": session}
	if side {
		query["tool_set"] = "aside"
	}
	raw, _ := json.Marshal(query)
	res, handled, err := s.NodeRequest(t.Context(), "server", assistantwire.NodeMCPTools, raw)
	if err != nil || !handled {
		t.Fatalf("%s discovery handled=%t: %v", session, handled, err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var out assistantwire.MCPToolsReply
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("%s discovery: %v", session, err)
	}
	return out
}

// advertisedTools is what personad mcp puts in tools/list from a reply (mcpserver toolSnapshot): with folding the
// eager core, otherwise every tool, each with the marks the node reads (defer_loading, pinned, work guide).
func advertisedTools(t *testing.T, reply assistantwire.MCPToolsReply) []byte {
	t.Helper()
	tools := reply.Tools
	if reply.Folding {
		tools = slices.DeleteFunc(slices.Clone(tools), func(tool proto.Tool) bool { return tool.DeferLoading })
	}
	b, err := json.Marshal(tools)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A side chat's tools/list is its source's byte for byte, with folding on and off, so the side's first request reads
// the prompt cache its source already wrote (#33555). Folding on, the side folds with its source's scene core; folding
// off, it takes the source's legacy marks. The only tool a side is never given is the main chat's
// resource_lane_control (aside_test.go); folded, it is outside every core and so outside tools/list.
func TestAsideToolsListIsItsSourcesByteForByte(t *testing.T) {
	for _, folding := range []bool{true, false} {
		name := "folding_off"
		if folding {
			name = "folding_on"
		}
		t.Run(name, func(t *testing.T) {
			s := asideFoldingService(t, folding)
			for _, tc := range []struct {
				source string
				scene  toolfold.Scene
			}{
				{"main1", toolfold.SceneMain},
				{"lead1", toolfold.SceneLeader},
				{"ord1", toolfold.SceneOrdinary},
				{"space1", toolfold.SceneSpace},
			} {
				t.Run(tc.scene.Name(), func(t *testing.T) {
					if got := s.toolFoldingScene(t.Context(), "server", tc.source, true, false, nil); got != tc.scene {
						t.Fatalf("source %s scene = %v, want %v", tc.source, got, tc.scene)
					}
					source := asideDiscovery(t, s, tc.source, false)
					side := asideDiscovery(t, s, "side-"+tc.source, true)
					if len(source.Tools) == 0 || len(side.Tools) == 0 {
						t.Fatalf("empty list: source %d tools, side %d", len(source.Tools), len(side.Tools))
					}
					if source.Folding != folding || side.Folding != source.Folding {
						t.Fatalf("folding: source %v, side %v, want %v", source.Folding, side.Folding, folding)
					}
					want := source
					if !folding && tc.scene == toolfold.SceneMain {
						// Unfolded, the main chat's resource_lane_control is listed, and never to a side.
						want.Tools = slices.DeleteFunc(slices.Clone(source.Tools), func(tool proto.Tool) bool {
							return tool.Name == assistantwire.ResourceLaneControlTool
						})
						if len(want.Tools) != len(source.Tools)-1 {
							t.Fatalf("main chat does not list %s", assistantwire.ResourceLaneControlTool)
						}
					}
					if a, b := advertisedTools(t, want), advertisedTools(t, side); !bytes.Equal(a, b) {
						t.Fatalf("side tools/list differs from its source's (%d vs %d bytes)\nsource: %v\nside:   %v",
							len(a), len(b), eagerNames(want), eagerNames(side))
					}
				})
			}
		})
	}
}

func eagerNames(reply assistantwire.MCPToolsReply) []string {
	var out []string
	for _, tool := range reply.Tools {
		if !reply.Folding || !tool.DeferLoading {
			out = append(out, tool.Name)
		}
	}
	return out
}
