package assistant

import (
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/compat"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Guest conversations (docs/assistant/assistant.md ("Guest conversations"), #5195): a conversation an extension opens to answer someone else
// for the user (the Feishu extension's auto replies) with POST /api/v1/assistant/conversations guest.tools. It runs in
// its own directory (guestDir: no CLAUDE.md, memory or skills of the assistant's), on the node with no built-in tools
// and only Persona's MCP server (node/assistant_guest.go), and here it is listed and may call only the connector tools
// it was given: none of the assistant's own (agents, mail, the knowledge base, conversations…), the phone's, Cua's or
// ego's. It gets no live snapshot either. Which conversations are guests, with their tools, is kept in the assistant's
// store (assistant.guests); a node's call it cannot tell about (the store unreadable) is refused. A group guest
// (bot_group, bot_guest.go) is a third kind the hub starts itself: one per chat and thread, listing the reply tool and
// the connector tools the owner named.

const guestsKey = "assistant.guests"

// guestDir is where guest conversations run, next to the assistant's directory, spelled as assistantRel is.
var guestDir = compat.StateDir + "/guest"

// maxGuestTools bounds guest.tools.
const maxGuestTools = 8

// guestKeep is how long a guest conversation is remembered after it started (a conversation that old is not resumed
// by anything that opens guests: the Feishu extension keeps its runs three days).
const guestKeep = 30 * 24 * time.Hour

// GuestSpec is a guest conversation's guest: the connector tools it may use.
type GuestSpec struct {
	Tools []string `json:"tools"`
}

type guestConv struct {
	MachineID string    `json:"machine_id"`
	Tools     []string  `json:"tools"`
	At        time.Time `json:"at"`
	// Kind is guestKindMeeting for a meeting's room (meeting_room.go), Recording its recording: kept until the room
	// is deleted, not guestKeep.
	Kind      string `json:"kind,omitempty"`
	Recording string `json:"recording,omitempty"`
	// Handoff is the proxy reply this guest answers (guestKindBotHandoff); its one tool posts the reply.
	Handoff string `json:"handoff,omitempty"`
	// Group is the chat and thread this guest answers (guestKindBotGroup), the key the module keeps.
	Group string `json:"group,omitempty"`
	// RuntimeSession is the live runtime-prefixed session ID adopted when a guest-isolated runtime starts under
	// its own ID instead of the pre-registered placeholder ID. Stored on the placeholder record so MCP calls
	// carrying the placeholder ID resolve to the live runtime session ID.
	RuntimeSession string `json:"runtime_session,omitempty"`
}

// guestKindMeeting is a meeting's room conversation (docs/assistant/meeting-minutes.md "The room conversation").
const guestKindMeeting = "meeting"

// guestKindBotHandoff is a proxy reply's guest (bot_handoff.go): one hub-owned tool, kept for guestKeep like any guest.
const guestKindBotHandoff = "bot_handoff"

// guestKindBotGroup is a non-owner's @bot the group access policy let through (bot_guest.go): the reply tool plus the
// read-only connector tools the owner listed, kept for guestKeep like any guest.
const guestKindBotGroup = "bot_group"

type guestBook struct {
	mu     sync.Mutex
	loaded bool
	m      map[string]*guestConv // by session id
}

var errGuestsUnreadable = errors.New("guest conversations unreadable")

// guestsLocked reads the book once; s.guests.mu is held.
func (s *Service) guestsLocked(ctx context.Context) error {
	b := &s.guests
	if b.loaded {
		return nil
	}
	m := map[string]*guestConv{}
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, guestsKey, &m); err != nil {
			return fmt.Errorf("%w: %v", errGuestsUnreadable, err)
		}
	}
	if m == nil {
		m = map[string]*guestConv{}
	}
	b.m, b.loaded = m, true
	return nil
}

// newGuestSessionID is the id the manager registers before asking the node to start. Claude Code lists the
// conversation's tools while it starts, which can be before assistant.send answers, so a node-generated id would leave
// its first list empty.
func newGuestSessionID() string {
	id := randomHex(16)
	return fmt.Sprintf("%s-%s-%s-%s-%s", id[:8], id[8:12], id[12:16], id[16:20], id[20:])
}

// guestSet notes that a conversation the hub is about to start is a guest with tools.
func (s *Service) guestSet(ctx context.Context, machine, id string, tools []string) error {
	return s.guestPut(ctx, id, &guestConv{MachineID: machine, Tools: slices.Clone(tools)})
}

// guestSetRoom notes that conversation id on machine is recording's room (before the node starts it: its first MCP
// calls come before the start answers).
func (s *Service) guestSetRoom(ctx context.Context, machine, id, recording string) error {
	return s.guestPut(ctx, id, &guestConv{MachineID: machine, Tools: s.meetingRoomToolNames(), Kind: guestKindMeeting, Recording: recording})
}

// guestSetHandoff notes that conversation id on machine answers handoff (before the node starts it).
func (s *Service) guestSetHandoff(ctx context.Context, machine, id, handoff string, tools []string) error {
	return s.guestPut(ctx, id, &guestConv{MachineID: machine, Tools: slices.Clone(tools), Kind: guestKindBotHandoff, Handoff: handoff})
}

// guestSetGroup notes that conversation id on machine answers group, the module's chat and thread key.
func (s *Service) guestSetGroup(ctx context.Context, machine, id, group string, tools []string) error {
	return s.guestPut(ctx, id, &guestConv{MachineID: machine, Tools: slices.Clone(tools), Kind: guestKindBotGroup, Group: group})
}

// guestAdoptRuntime mirrors the pre-registered placeholder guest record onto the live runtime session ID
// returned by a verified guest-isolated runtime (guest_runtime=true), and records RuntimeSession on the
// placeholder so subsequent MCP callbacks carrying the placeholder ID resolve to runtimeID.
//
// It refuses to overwrite an already-registered runtimeID or rebind a placeholder that already adopted a
// different runtime session, preventing cross-guest hijacking and orphaned runtime records.
func (s *Service) guestAdoptRuntime(ctx context.Context, machine, placeholderID, runtimeID string) error {
	if placeholderID == "" || runtimeID == "" {
		return errors.New("guest runtime session id is empty")
	}
	if placeholderID == runtimeID {
		return nil
	}
	b := &s.guests
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestsLocked(ctx); err != nil {
		return err
	}
	orig := b.m[placeholderID]
	if orig == nil || !s.sameMachine(orig.MachineID, machine) {
		return fmt.Errorf("guest placeholder %s not registered on %s", short(placeholderID), machine)
	}
	for k, g := range b.m {
		if k == placeholderID || g == nil {
			continue
		}
		if g.RuntimeSession == runtimeID {
			return fmt.Errorf("guest runtime session %s is already claimed by %s", short(runtimeID), short(k))
		}
		if g.RuntimeSession == placeholderID {
			return fmt.Errorf("guest session %s is already an adopted runtime session", short(placeholderID))
		}
	}
	if orig.RuntimeSession != "" {
		if orig.RuntimeSession != runtimeID {
			return fmt.Errorf("guest placeholder %s already adopted runtime session %s", short(placeholderID), short(orig.RuntimeSession))
		}
		if existing := b.m[runtimeID]; existing != nil {
			if !s.sameGuestMirror(orig, existing) {
				return fmt.Errorf("guest runtime session %s conflicts with existing guest record", short(runtimeID))
			}
			return nil
		}
	} else if _, exists := b.m[runtimeID]; exists {
		return fmt.Errorf("guest runtime session %s is already registered", short(runtimeID))
	}
	now := time.Now().UTC()
	mirrored := *orig
	mirrored.Tools = slices.Clone(orig.Tools)
	mirrored.At = now
	mirrored.RuntimeSession = ""
	prevRuntime := orig.RuntimeSession
	prevOrigAt := orig.At
	orig.At = now
	orig.RuntimeSession = runtimeID
	b.m[runtimeID] = &mirrored
	if err := s.saveGuestsLocked(ctx); err != nil {
		orig.RuntimeSession = prevRuntime
		orig.At = prevOrigAt
		delete(b.m, runtimeID)
		return err
	}
	return nil
}

func (s *Service) sameGuestMirror(orig, existing *guestConv) bool {
	return s.sameMachine(orig.MachineID, existing.MachineID) &&
		orig.Kind == existing.Kind &&
		orig.Recording == existing.Recording &&
		orig.Handoff == existing.Handoff &&
		orig.Group == existing.Group &&
		existing.RuntimeSession == "" &&
		slices.Equal(orig.Tools, existing.Tools)
}

// guestEffectiveSession resolves a pre-registered placeholder guest session ID to its adopted runtime session ID
// on machine, returning session unchanged when it is already active or has no runtime adoption.
func (s *Service) guestEffectiveSession(ctx context.Context, machine, session string) string {
	if session == "" {
		return ""
	}
	b := &s.guests
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestsLocked(ctx); err != nil {
		return session
	}
	g := b.m[session]
	if g == nil || g.RuntimeSession == "" || !s.sameMachine(g.MachineID, machine) {
		return session
	}
	return g.RuntimeSession
}

// guestDrop forgets guest id (a room deleted or a failed guest start), along with any linked placeholder or
// adopted runtime mirror so neither half is left orphaned. If persisting the updated book fails, the in-memory
// map is rolled back so guest restrictions stay enforced.
func (s *Service) guestDrop(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	b := &s.guests
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestsLocked(ctx); err != nil {
		return err
	}
	removed := map[string]*guestConv{}
	remove := func(k string) {
		if g, ok := b.m[k]; ok {
			removed[k] = g
			delete(b.m, k)
		}
	}
	if g := b.m[id]; g != nil {
		if g.RuntimeSession != "" {
			remove(g.RuntimeSession)
		}
		remove(id)
	}
	for k, g := range b.m {
		if g != nil && g.RuntimeSession == id {
			remove(k)
		}
	}
	if len(removed) == 0 {
		return nil
	}
	if err := s.saveGuestsLocked(ctx); err != nil {
		for k, g := range removed {
			b.m[k] = g
		}
		return err
	}
	return nil
}

// roomOf is the recording whose room machine's conversation session is; false when it is no room; an error when that
// cannot be told.
func (s *Service) roomOf(ctx context.Context, machine, session string) (string, bool, error) {
	if session == "" {
		return "", false, nil
	}
	b := &s.guests
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestsLocked(ctx); err != nil {
		return "", false, err
	}
	g := b.m[session]
	if g == nil || g.Kind != guestKindMeeting || !s.sameMachine(g.MachineID, machine) {
		return "", false, nil
	}
	return g.Recording, true, nil
}

// isRoom: session is a meeting's room on any machine (what does not know cannot tell is no room).
func (s *Service) isRoom(session string) bool {
	if session == "" {
		return false
	}
	b := &s.guests
	b.mu.Lock()
	defer b.mu.Unlock()
	if s.guestsLocked(context.Background()) != nil {
		return false
	}
	g := b.m[session]
	return g != nil && g.Kind == guestKindMeeting
}

func (s *Service) guestPut(ctx context.Context, id string, g *guestConv) error {
	b := &s.guests
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestsLocked(ctx); err != nil {
		return err
	}
	now := time.Now().UTC()
	for k, g := range b.m {
		if g.Kind != guestKindMeeting && now.Sub(g.At) > guestKeep {
			delete(b.m, k)
		}
	}
	g.At = now
	b.m[id] = g
	return s.saveGuestsLocked(ctx)
}

// saveGuestsLocked writes the book; s.guests.mu is held.
func (s *Service) saveGuestsLocked(ctx context.Context) error {
	b := &s.guests
	st := s.store()
	if st == nil {
		return nil
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return st.PutSetting(sctx, guestsKey, b.m)
}

// guestOf says whether machine's conversation session is a guest, and its tools; an error when that cannot be told.
func (s *Service) guestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	if session == "" {
		return nil, false, nil
	}
	b := &s.guests
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestsLocked(ctx); err != nil {
		return nil, false, err
	}
	g := b.m[session]
	if g == nil || g.MachineID != machine {
		return nil, false, nil
	}
	return slices.Clone(g.Tools), true, nil
}

// guestKindOf returns the guest record's Kind ("" for a plain extension-opened guest conversation) for machine's
// session; false when the session is not a guest on that machine or the book cannot be read. The call authorization
// uses it to apply the connector-only rule to plain guests while leaving group/handoff/room guests to their own
// dispatchers.
func (s *Service) guestKindOf(ctx context.Context, machine, session string) (string, bool) {
	if session == "" {
		return "", false
	}
	b := &s.guests
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestsLocked(ctx); err != nil {
		return "", false
	}
	g := b.m[session]
	if g == nil || g.MachineID != machine {
		return "", false
	}
	return g.Kind, true
}

// isGuest is guestOf's answer alone, for what the node enforces for a guest by itself (no snapshot, the launcher and
// model it started on): a conversation that cannot be told about counts as an ordinary one, so the user's own
// conversations keep their snapshot and picks while the store is unreadable. Tools are refused instead
// (sessionMCPTools, guestRefuses).
func (s *Service) isGuest(ctx context.Context, machine, session string) bool {
	_, guest, err := s.guestOf(ctx, machine, session)
	if err != nil {
		s.logf("assistant: %v", err)
	}
	return guest
}

// checkGuest validates guest.tools: one to maxGuestTools names, each a connector's tool (an extension's), none of the
// assistant's own, the phone's, Cua's or ego's.
func (s *Service) checkGuest(ctx context.Context, g *GuestSpec) error {
	if g == nil {
		return nil
	}
	if len(g.Tools) == 0 || len(g.Tools) > maxGuestTools {
		return fmt.Errorf("guest.tools: 1 to %d connector tools", maxGuestTools)
	}
	seen := map[string]bool{}
	for i, name := range g.Tools {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			return fmt.Errorf("guest.tools[%d]: empty or repeated", i)
		}
		seen[name] = true
		if s.ext == nil || !s.ext.ConnectorTool(name) || s.isOwnTool(ctx, name) {
			return fmt.Errorf("guest.tools[%d]: %q is not a connector's tool", i, name)
		}
		g.Tools[i] = name
	}
	return nil
}

// guestPrepare makes a guest conversation's directory on machine and says where it is. A node that does not know
// guest conversations refuses: nothing starts there.
func (s *Service) guestPrepare(ctx context.Context, machine string) (string, error) {
	hello := s.hello(ctx)
	md := prompts.RenderAssistantGuestClaudeMD(prompts.AssistantGuestClaudeMD{Owner: strings.TrimSpace(hello.Owner), Assistant: hello.AssistantName, Language: answerLanguage(hello.Locale)})
	var prep struct {
		Cwd string `json:"cwd"`
	}
	if err := s.call(ctx, machine, DeviceAssistantGuestPrepare, map[string]any{"dir": guestDir, "claude_md": md}, &prep); err != nil {
		if strings.Contains(err.Error(), "unknown method") {
			return "", badRequest(i18n.Err("assistant-start.guest_node_too_old"), s.lang(ctx))
		}
		return "", err
	}
	if prep.Cwd == "" {
		return "", errors.New("the node prepared no guest directory")
	}
	return prep.Cwd, nil
}

// guestTools narrows a node's tool list to a guest conversation's: only its tools, in the list's order.
func guestTools(all []proto.Tool, allowed []string) []proto.Tool {
	out := []proto.Tool{}
	for _, t := range all {
		if slices.Contains(allowed, t.Name) {
			out = append(out, t)
		}
	}
	return out
}

// handoffOf is the proxy reply machine's conversation session answers; false when it is none; an error when that
// cannot be told.
func (s *Service) handoffOf(ctx context.Context, machine, session string) (string, bool, error) {
	if session == "" {
		return "", false, nil
	}
	b := &s.guests
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestsLocked(ctx); err != nil {
		return "", false, err
	}
	g := b.m[session]
	if g == nil || g.Kind != guestKindBotHandoff || !s.sameMachine(g.MachineID, machine) {
		return "", false, nil
	}
	return g.Handoff, true, nil
}

// groupGuestOf is the chat and thread machine's conversation session answers; false when it is none; an error when
// that cannot be told.
func (s *Service) groupGuestOf(ctx context.Context, machine, session string) (string, bool, error) {
	if session == "" {
		return "", false, nil
	}
	b := &s.guests
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestsLocked(ctx); err != nil {
		return "", false, err
	}
	g := b.m[session]
	if g == nil || g.Kind != guestKindBotGroup || !s.sameMachine(g.MachineID, machine) {
		return "", false, nil
	}
	return g.Group, true, nil
}
