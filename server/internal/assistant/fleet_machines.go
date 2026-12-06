package assistant

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/devicewire"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- the machines, as the devices have them ----

// fleetMachine is one machine as the moved code needs it; manager is the manager this assistant is (Service.id).
type fleetMachine struct {
	ID, Name, Home, DataDir string
	HomeReal                string // Home with its links followed, when another path (proto.NodeInfo.HomeReal)
	manager                 string
}

// assistantCwd is this manager's assistant directory on the machine, or "" while it has not reported its home.
func (m fleetMachine) assistantCwd() string {
	return stateDirOn(m.Home, m.DataDir, identity.AssistantDirName(m.manager))
}

// isAssistant: sess is one of this manager's assistant's conversations on the machine (isAssistantSession).
func (m fleetMachine) isAssistant(sess proto.Session) bool {
	return isAssistantSession(&sess, m.assistantCwd(), m.manager)
}

// fleetMachines are the machines the devices carry.
func (s *Service) fleetMachines() []fleetMachine {
	if s.devs == nil {
		return nil
	}
	var out []fleetMachine
	for _, d := range s.devs.List() {
		out = append(out, fleetMachine{ID: d.ID, Name: d.Name, Home: d.Home, HomeReal: d.HomeReal, DataDir: d.DataDir, manager: s.id})
	}
	return out
}

// fleetMachine is the machine id names (an id another one absorbed: that one); false when there is none. The devices
// are asked for that one machine: every list a node sends asks several times, and building every machine's summary
// to pick one read each machine's trust and connection for nothing.
func (s *Service) fleetMachine(id string) (fleetMachine, bool) {
	if s.devs == nil || id == "" {
		return fleetMachine{}, false
	}
	d, ok := s.devs.Summary(id)
	if !ok {
		return fleetMachine{}, false
	}
	return fleetMachine{ID: d.ID, Name: d.Name, Home: d.Home, HomeReal: d.HomeReal, DataDir: d.DataDir, manager: s.id}, true
}

// machineName is the machine's name, its id when there is none.
func (s *Service) machineName(id string) string {
	if m, ok := s.fleetMachine(id); ok && m.Name != "" {
		return m.Name
	}
	return id
}

// nodeCall calls a machine's node directly (the devices).
func (s *Service) nodeCall(ctx context.Context, machine, method string, params, out any) error {
	if s.devs == nil {
		return ErrNoDevice
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	if method == DeviceSessionModes && devicewire.ModeActorOf(ctx) == nil {
		ctx = devicewire.WithModeActor(ctx, devicewire.AssistantModeActor())
	}
	res, err := s.devs.CallNode(ctx, machine, method, raw)
	if err != nil || out == nil || len(res) == 0 {
		return err
	}
	return json.Unmarshal(res, out)
}

// nodeSession is one of a machine's sessions as its node listed it.
func (s *Service) nodeSession(machine, id string) (proto.Session, bool) {
	if s.devs == nil {
		return proto.Session{}, false
	}
	return s.devs.Session(machine, id)
}

// assistantCwdConversation: machine's node lists session in this manager's assistant directory (isAssistant). The
// availability metrics ask so of a conversation they have not seen an input for (availability/availability.go);
// listedAssistant takes the hub's own mark on a decorated row as well.
func (s *Service) assistantCwdConversation(machine, session string) bool {
	m, ok := s.fleetMachine(machine)
	if !ok {
		return false
	}
	c, ok := s.nodeSession(machine, session)
	return ok && m.isAssistant(c)
}

// listedAssistant says whether machine's node lists session as one of this manager's assistant conversations: a node
// never marks its rows, the manager tells them by their directory (isAssistant).
func (s *Service) listedAssistant(machine, session string) bool {
	row, listed := s.nodeSession(machine, session)
	m, ok := s.fleetMachine(machine)
	return listed && (row.Assistant || ok && m.isAssistant(row))
}

// nodeSessions are a machine's sessions as its node listed them: a copy of the whole list, the caller's own. A caller
// that keeps a few rows, or only asks whether one is there, reads them with nodeSessionsWhere instead.
func (s *Service) nodeSessions(machine string) []proto.Session {
	if s.devs == nil {
		return nil
	}
	list, _ := s.devs.Sessions(machine)
	return list
}

// nodeSessionsWhere are those of a machine's sessions keep accepts, copied out without the rest (Devices.SessionsWhere:
// keep reads each in place, under the devices' lock), and how many its node listed.
func (s *Service) nodeSessionsWhere(machine string, keep func(*proto.Session) bool) (kept []proto.Session, listed int) {
	if s.devs == nil {
		return nil, 0
	}
	kept, _ = s.devs.SessionsWhere(machine, func(sess *proto.Session) bool {
		listed++
		return keep(sess)
	})
	return kept, listed
}

// assistantSessions are this manager's assistant's conversations on machine m, copied out of its node's
// list without the rest: a machine can list thousands of coding sessions beside them. Keep logical
// placeholders whose authoritative space is known and background-supervisor matches in parity with
// decorateInventory so GET /api/v1/assistant lists every unarchived conversation that belongs in the
// requested space while failing closed when a placeholder's space cannot be determined.
func (s *Service) assistantSessions(ctx context.Context, m fleetMachine) []proto.Session {
	if s.devs == nil {
		return nil
	}
	dir := m.assistantCwd()
	bgMatch := s.backgroundMatcher(ctx, m.ID)
	list, _ := s.devs.SessionsWhere(m.ID, func(sess *proto.Session) bool {
		return (sess.LogicalPlaceholder && sess.Assistant) || isAssistantSession(sess, dir, m.manager) || bgMatch.matches(sess)
	})
	out := list[:0]
	for i := range list {
		if list[i].LogicalPlaceholder {
			sp, known := s.logicalRowSpace(ctx, list[i])
			if !known {
				continue
			}
			list[i].Space = sp
		}
		out = append(out, list[i])
	}
	return out
}

// placeCard places a card of one of this manager's headless conversations in the conversation's directory, where
// it started (its row), rather than where the hook ran: Claude Code gives a hook the shell's directory after the
// model's `cd`, and a health conversation's card from health/reports or /tmp went to the lock screen and the channels
// in full (#2368). Every node lists a running headless conversation in its start directory, so this holds for older
// nodes too. A hook directory inside a space stays (identity.CardCwd): a mix-up can only hide more. A card
// with no listed row, or an agent's, keeps its own.
func (s *Service) placeCard(ix *proto.Interaction) {
	if ix.SessionID == "" {
		return
	}
	row, ok := s.nodeSession(ix.MachineID, ix.SessionID)
	if !ok || row.PaneID != "" || row.Cwd == "" {
		return
	}
	if m, ok := s.fleetMachine(ix.MachineID); ok && m.isAssistant(row) {
		ix.Cwd = identity.CardCwd(row.Cwd, ix.Cwd)
	}
}

// isMeetingRoomCwd checks whether cwd is a meeting room conversation's working directory (<state dir>/guest-meeting/<id>).
func isMeetingRoomCwd(cwd string) bool {
	if cwd == "" {
		return false
	}
	clean := filepath.Clean(filepath.ToSlash(identity.NodePath(cwd))) // a Windows node's too, on any hub (#6419)
	parent := filepath.Base(filepath.Dir(clean))
	if parent != "guest-meeting" {
		return false
	}
	name := filepath.Base(clean)
	return name != "" && name != "." && name != "/"
}

// isAssistantSession identifies manager's headless conversations in its directory dir, its health space's,
// or a meeting room guest conversation (guest-meeting/<id>, #6048). A host pane is stronger evidence than
// a shared working directory. Another manager's directory, left on a machine moved away from it, is not
// this one's (docs/assistant/managers.md "Directories on a computer").
func isAssistantSession(sess *proto.Session, dir, manager string) bool {
	if sess.PaneID != "" || sess.Cwd == "" {
		return false
	}
	if isMeetingRoomCwd(sess.Cwd) || sess.Origin == OriginMeeting {
		return true
	}
	if dir == "" {
		return false
	}
	// The working directory may go through a symlinked home; runtimes and offline assistants have no host pane.
	return sess.Cwd == dir || identity.IsAssistantDirOf(sess.Cwd, manager)
}
