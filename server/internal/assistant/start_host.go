package assistant

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Where an Agent the assistant starts opens (#13447). ResolveLaunch picks the connected Antigravity companion for
// non-interactive starts with a launcher it runs. If it disconnects before start, writable starts sent there by
// default retry on the default host while read-only starts fail with the node's reason.

// companionAway: err is the node's refusal of a start the hub sent to the companion by itself (chosen), because no
// companion is connected there now; the start then goes to the computer's default host without the host.
func companionAway(err error, chosen bool) bool {
	return chosen && refusedWith(err, proto.CodeAgyCompanionOffline)
}

type launchCustodyMeta struct {
	ParentKind, ParentMachine, ParentSession, Origin, A2ATaskID, TodoID string
	confirmed                                                           *PlanTask
}

// startFromKey is what a start came from, for when its caller does not say whose tree it is in (call): its to-do's
// origin, else the session that started it (machine/session).
type startFromKey struct{}

func (s *Service) startResolved(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, custody launchCustodyMeta) (proto.Session, error) {
	if t, _ := s.todoNow(custody.TodoID); t.Origin != "" || custody.ParentSession != "" {
		ctx = context.WithValue(ctx, startFromKey{}, cmp.Or(t.Origin, leaderRef(custody.ParentMachine, custody.ParentSession)))
	}
	s.models().ApplyResolvedToParams(ctx, r, params)
	if err := custody.confirmed.checkReplacementParams(params); err != nil {
		return proto.Session{}, err
	}
	if params["permission_mode"] == "plan" {
		s.setPlanThen(ctx, string(r.Machine), params, r.Capability)
	}
	mid, companion := string(r.Machine), r.Host == "companion"
	if err := s.enforceStartBoundarySupport(ctx, mid, &r, params); err != nil {
		return proto.Session{}, err
	}
	var res struct {
		Session proto.Session `json:"session"`
	}
	if err := agentdelivery.PassToSuccessor(ctx); err != nil { // an owner's answer that this start takes with it
		return proto.Session{}, err
	}
	err := s.call(ctx, mid, DeviceSessionStart, params, &res)
	if custody.confirmed == nil && companionAway(err, companion) && params["permission_mode"] != "plan" && params["enforce_readonly"] != true {
		delete(params, "host")
		s.logf("startResolved: Antigravity companion offline on %s; retrying on default host", mid)
		err = s.call(ctx, mid, DeviceSessionStart, params, &res)
	}
	if err != nil {
		launcher, _ := params["launcher"].(string)
		s.models().RecordStartFailure(ctx, mid, cmp.Or(launcher, r.LegacyLauncher, r.Runtime), err)
	} else if res.Session.SessionID != "" {
		s.recordCustodyResolvedLaunch(ctx, mid, res.Session.SessionID, r, custody)
		err = s.checkStartedPermission(ctx, custody.confirmed, mid, res.Session, false)
	}
	return res.Session, err
}

// startResolvedFrom starts r with params as startResolved does, its custody naming only where the start came from.
func (s *Service) startResolvedFrom(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, origin string) (proto.Session, error) {
	return s.startResolved(ctx, r, params, launchCustodyMeta{Origin: origin})
}

func isSubagentOrigin(origin string) bool {
	return origin == proto.SubagentOriginA2A || origin == proto.SubagentOriginDispatch || origin == proto.SubagentOriginSpawned
}

func (s *Service) recordCustodyResolvedLaunch(ctx context.Context, machine, session string, r assistantwire.ResolvedLaunchWire, meta launchCustodyMeta) {
	if machine == "" || session == "" {
		return
	}
	if r.Todo == "" && meta.TodoID != "" {
		r.Todo = meta.TodoID
	}
	toolscope.Bind(&r, meta.TodoID, meta.A2ATaskID)
	machine = s.canonical(machine)
	s.fleet.subagents.NoteResolvedLaunch(machine, session, r, meta.Origin, meta.A2ATaskID,
		meta.ParentMachine, meta.ParentSession, isSubagentOrigin(meta.Origin))
	s.larkModule().AskSessionVerified(machine, []string{session})
	raw, err := json.Marshal(r)
	if meta.ParentSession == "" || err != nil {
		supervisionstore.KeepReadonlyGuard(ctx, s.custodyStore(), machine, session, r, s.logf)
		return
	}
	kind := cmp.Or(meta.ParentKind, db.CustodyParentConversation)
	if meta.ParentKind == "" && meta.ParentMachine != "" {
		kind = db.CustodyParentAgent
	}
	s.noteCustody(ctx, db.CustodyRow{
		ChildMachine: machine, ChildSession: session, ParentKind: kind, ParentMachine: meta.ParentMachine,
		ParentSession: meta.ParentSession, Origin: meta.Origin, A2ATaskID: meta.A2ATaskID, TodoID: meta.TodoID, ResolvedLaunch: raw,
	})
	if r.DelegatedReadScopes != nil {
		s.mcpChanges.Notify()
	}
}

func (s *Service) resolvedLaunchFor(ctx context.Context, machine, session string) (assistantwire.ResolvedLaunchWire, bool) {
	w, _, ok := s.resolvedLaunchWithOrigin(ctx, machine, session)
	return w, ok
}

func (s *Service) resolvedLaunchWithOrigin(ctx context.Context, machine, session string) (assistantwire.ResolvedLaunchWire, string, bool) {
	if machine == "" || session == "" {
		return assistantwire.ResolvedLaunchWire{}, "", false
	}
	machine = s.canonical(machine)
	if st, ok := s.store().(custodyStore); ok && st != nil {
		if row, err := st.Custody(ctx, machine, session); err == nil && row != nil && len(row.ResolvedLaunch) > 0 {
			var out assistantwire.ResolvedLaunchWire
			if json.Unmarshal(row.ResolvedLaunch, &out) == nil && out.Runtime != "" {
				if out.Todo == "" && row.TodoID != "" {
					out.Todo = row.TodoID
				}
				return out, row.Origin, true
			}
		}
	}
	_, _, _, origin, launch, ok := s.fleet.subagents.Get(machine, session)
	if ok && launch != nil && launch.Runtime != "" {
		return *launch, origin, true
	}
	return assistantwire.ResolvedLaunchWire{}, "", false
}
