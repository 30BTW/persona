package assistant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// Older managers offered to turn new chats into directions. Their stored offers can still be
// read, accepted or dismissed. An ordinary pin never accepts an offer.
const routeOffersKey = "assistant.route_offers"

// routeTimeout is all one routing may take (the proposal's "about 2 s"); tests change it.
var routeTimeout = 2 * time.Second

const (
	// routeMaxTokens: the answer is one small JSON object.
	routeMaxTokens = 400
	// routeOfferKeep: an offer nobody answered in this long is dropped.
	routeOfferKeep = 7 * 24 * time.Hour
	// leadersMost is the hard limit on leaders, the same for every way one is made (setLeaders, the owner's taps).
	leadersMost = 20
)

// routeLeader is a current leader as the model and the rules see it.
type routeLeader struct{ ID, Title, Project string }

// routeOffer is a direction offered for a New chat, waiting for the owner's Start direction or Just a quick chat.
type routeOffer struct {
	MachineID string `json:"machine_id"`
	// Title: the direction's suggested name.
	Title string `json:"title"`
	// Project: the slug of the existing knowledge-base project the sentence names; NewProject: else the name of the
	// project Start direction makes ("" both: none).
	Project    string `json:"project,omitempty"`
	NewProject string `json:"new_project,omitempty"`
	// Closest is the existing leader suggested by the manager that made the offer.
	Closest string    `json:"closest,omitempty"`
	At      time.Time `json:"at"`
}

func (o *routeOffer) current() bool {
	return o != nil && time.Since(o.At) <= routeOfferKeep
}

type routeBook struct {
	mu     sync.Mutex
	loaded bool
	m      map[string]*routeOffer // by conversation id
	// ask is the model call (nil: assistant.route's model); tests set it.
	ask func(ctx context.Context, system, input string, out any) error
}

// askRouteModel asks the model (or the test's stand-in).
func (s *Service) askRouteModel(ctx context.Context, system, input string, out any) error {
	if ask := s.offers.ask; ask != nil {
		return ask(ctx, system, input, out)
	}
	return s.models().PurposeModel("assistant.route").JSONMax(ctx, system, input, routeMaxTokens, out)
}

// routeLeaders lists the conversation-backed directions a new Agent can be assigned to.
func (s *Service) routeLeaders(ctx context.Context) []routeLeader {
	cfg := s.settings(ctx)
	titles, _ := s.conversationTitles()
	var out []routeLeader
	for _, id := range cfg.Leaders {
		if id == "" || id == cfg.Main {
			continue
		}
		d, _, loaded := s.directionSnapshot(ctx, id)
		if !loaded {
			return nil
		}
		if d.Outside == nil {
			out = append(out, routeLeader{ID: id, Title: titles[id].title, Project: d.Project})
		}
	}
	return out
}

// ---- the offers ----

func (s *Service) routeOffersLocked(ctx context.Context) bool {
	b := &s.offers
	if b.loaded {
		return true
	}
	m := map[string]*routeOffer{}
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, routeOffersKey, &m); err != nil {
			s.logf("load route offers: %v", err)
			return false
		}
	}
	if m == nil {
		m = map[string]*routeOffer{}
	}
	b.m, b.loaded = m, true
	return true
}

func (s *Service) saveRouteOffersLocked(ctx context.Context) {
	for id, o := range s.offers.m {
		if !o.current() {
			delete(s.offers.m, id)
		}
	}
	st := s.store()
	if st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := st.PutSetting(ctx, routeOffersKey, s.offers.m); err != nil {
		s.logf("save route offers: %v", err)
	}
}

// takeRouteOffer removes conversation id's offer and returns it (nil: none). told: the apps hear it is gone.
func (s *Service) takeRouteOffer(ctx context.Context, id string) (*routeOffer, error) {
	b := &s.offers
	b.mu.Lock()
	if !s.routeOffersLocked(ctx) {
		b.mu.Unlock()
		return nil, errors.New("the direction offers could not be read")
	}
	o := b.m[id]
	if !o.current() {
		b.mu.Unlock()
		return nil, nil
	}
	delete(b.m, id)
	s.saveRouteOffersLocked(ctx)
	b.mu.Unlock()
	s.event(context.WithoutCancel(ctx), map[string]any{"type": "direction_offer", "conversation": id, "offer": nil})
	return o, nil
}

// ---- the owner's taps ----

// makeDirection makes assistant conversation id a leader as the owner chose: filed under project (a slug of an existing
// knowledge-base project), or a new project named newProject, or none; title, when given, names it unless the owner
// named it already. The record says by "user"; leader.changed follows (directionsSync).
func (s *Service) makeDirection(ctx context.Context, id, project, newProject, title string) (*leaderView, error) {
	if err := s.repairDirectionLeaders(ctx); err != nil {
		return nil, err
	}
	cfg := s.settings(ctx)
	if id == cfg.Main {
		return nil, errors.New("the main conversation supervises already: a direction is a side conversation")
	}
	if id == cfg.BackgroundSupervisor {
		return nil, errors.New("the background supervisor is built in: a direction is another side conversation")
	}
	c, machine, ok := s.leaderCandidateSession(ctx, cfg, id)
	if !ok {
		return nil, fmt.Errorf("%s is not a Persona conversation on any computer of this assistant", id)
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	if project != "" { // checked before anything changes
		slug, err := s.todoProject(ctx, project)
		if err != nil {
			return nil, err
		}
		project = slug
	}
	// The leaders first (the limit is checked again there, against a tap at the same moment): what follows only adds to
	// a direction that exists.
	added := false
	if _, err := s.updateProfile(context.WithoutCancel(ctx), func(v *Settings, write settings.ProfileEdit) error {
		if id == v.Main || id == v.BackgroundSupervisor {
			return convpins.ErrRole
		}
		if err := convpins.CheckLeaders(ctx, write, []string{id}, s.sameMachine, func(string) string { return machine }); err != nil {
			return err
		}
		if added = !slices.Contains(v.Leaders, id); added {
			if len(v.Leaders) >= leadersMost {
				return fmt.Errorf("at most %d directions: end one first", leadersMost)
			}
			v.Leaders = append(slices.Clone(v.Leaders), id)
		}
		return nil
	}, profileEditOptions{save: convpins.Save[storedSettings](&added)}); err != nil {
		return nil, err
	}
	if added {
		s.settingsChanged(ctx)
	}
	if project == "" && newProject != "" {
		if e, err := s.knowledge.Get(ctx); err == nil && e != nil {
			slug, err := e.Apply(kb.KindProject, newProject, kb.Update{Name: newProject, Kind: "long"})
			if err != nil {
				s.logf("direction %s: project %q: %v (filed under none)", short(id), newProject, err)
			} else {
				project = slug
			}
		}
	}
	now := time.Now().UTC()
	b := &s.directions
	b.mu.Lock()
	if !s.directionsLocked(ctx) {
		b.mu.Unlock()
		return nil, errors.New("the directions could not be read")
	}
	d := b.m[id]
	if d == nil {
		d = &direction{MachineID: machine, At: now}
		b.m[id] = d
	} else {
		if d.Outside == nil && d.MachineID == "" && machine != "" {
			d.MachineID = machine
		}
		if d.EndedAt != nil { // a direction again: since now, keeping its name, project and last progress
			d.At = now
		}
	}
	d.By, d.EndedAt = directionByUser, nil
	if project != "" {
		d.Project = project
	}
	if t := clip(oneLine(title), directionNameMost); t != "" && d.Name == "" { // the name the owner accepted or gave (#3679)
		d.Name, d.NameBy = t, directionByUser
	}
	s.saveDirectionsLocked(ctx)
	view := leaderView{By: d.By, At: d.At}
	view.ID, view.Project = id, d.Project
	b.mu.Unlock()
	s.directionTreeSoon()
	if title = strings.TrimSpace(title); title != "" {
		if by, _ := s.titleOf(id); by != titleByUser {
			s.titleSet(c.MachineID, id, title, titleByAssistant)
		}
	}
	if titles, ok := s.conversationTitles(); ok {
		view.Title = titles[id].title
	}
	if d := s.directionOf(id); d != nil {
		pn, pok := s.projectNames(ctx, d.Project)
		view.Name = nameOf(d, view.Title, pn, pok)
	}
	_, _ = s.takeRouteOffer(ctx, id)
	s.directionsSoon()
	return &view, nil
}

// endDirection takes leader id out of assistant.leaders: its record is ended
// (directionsSync), its open tasks go to the main conversation's supervision as a transfer moves them
// (handBackDirectionTasks), nothing is closed or deleted. Making it a direction again does not take them back. One that is no
// leader is a no-op.
func (s *Service) endDirection(ctx context.Context, id string) (bool, error) {
	var ended bool
	if _, err := s.updateSettingsSave(ctx, func(v *Settings) error {
		ended = convpins.End(&v.Leaders, id)
		return nil
	}, convpins.Save[storedSettings](&ended)); err != nil {
		return false, err
	}
	if ended {
		s.afterDirectionEnd(context.WithoutCancel(ctx), id)
	}
	return ended, nil
}

func (s *Service) afterDirectionEnd(ctx context.Context, id string) {
	s.finishEndedDirection(ctx, id)
	s.settingsChanged(ctx)
	s.directionsSoon()
}

func (s *Service) finishEndedDirection(ctx context.Context, id string) {
	if s.isLeader(ctx, id) {
		return
	}
	b := &s.directions
	b.mu.Lock()
	var cp *direction
	if s.directionsLocked(ctx) {
		record := b.m[id]
		if record == nil {
			now := b.clock()
			record = &direction{At: now, EndedAt: &now}
			b.m[id] = record
		}
		record.By = directionByUser
		s.saveDirectionsLocked(ctx)
		copy := *record
		cp = &copy
	}
	b.mu.Unlock()
	s.preserveDirectionTitleLockedCopy(ctx, s.settings(ctx), id, cp)
	s.handBackDirectionTasks(ctx, id)
}

func (s *Service) preserveDirectionTitle(ctx context.Context, id string) {
	b := &s.directions
	b.mu.Lock()
	var cp *direction
	if s.directionsLocked(ctx) && b.m[id] != nil {
		c := *b.m[id]
		cp = &c
	}
	b.mu.Unlock()
	s.preserveDirectionTitleLockedCopy(ctx, s.settings(ctx), id, cp)
}

// preserveDirectionTitleLockedCopy copies a direction's current display name back to assistant.titles when it leaves
// assistant.leaders so moving a conversation back from standing directions keeps the name the owner saw.
func (s *Service) preserveDirectionTitleLockedCopy(ctx context.Context, cfg Settings, id string, cp *direction) {
	if cp == nil || cp.Outside != nil {
		return
	}
	titles, _ := s.conversationTitles()
	curTitle := titles[id].title
	var pnames map[string]string
	var pok bool
	if cp.Project != "" {
		pnames, pok = s.projectNames(ctx, cp.Project)
	}
	shown := strings.TrimSpace(nameOf(cp, curTitle, pnames, pok))
	if shown == "" || shown == curTitle {
		return
	}
	machine := cp.MachineID
	if machine == "" {
		machine = s.conversationMachine(ctx, id, cfg.MachineID)
	}
	if machine == "" {
		machine = cfg.MachineID
	}
	by := titleByAssistant
	if cp.Name != "" && cp.NameBy == directionByUser {
		by = titleByUser
	}
	s.titleSet(machine, id, shown, by)
}

// handBackDirectionTasks gives the main conversation the open tasks of id, a direction that just ended (Unpin, or an
// approved assistant.leaders without it), as the Unpin confirmation tells the owner: its open tasks go back to the main
// chat's supervision. That one action of the owner's is the explicit transfer, so each task moves as agent_transfer
// moves one (transferTaskLocked): an explicit assignment kept across restarts, with its supervisor-held cards and
// queued signals; owner-escalated cards keep their state. Pinning id again does not take them back. It says how many
// moved.
//
// Its open tasks are the ones whose ledger names id (planned by it, transferred to it, or assigned to it by hand) and
// that are not closed for good: a failed start still waits on the owner (the To-dos SOP keeps it open). The ledger's
// supervisor rather than effectiveSupervisor: a pre-#5732 plan that named id is main's only while id leads
// (legacyLeaderPlanSupervision), and once id does not its signals would go back to it. Not moved: closed tasks, other
// leads' and main's own, the legacy background supervisor's, the owner's own to-dos (Move to leaves them too), and a
// task leader's workers, whose ledger names their leader Agent: they stay with it, which reviews them, and what it
// sends up goes to whoever supervises the task leader's own task, main once that moved (supervisorAboveTask).
//
// The target, main, is checked as a Move to's is (transferTarget: main passes; it refuses a lead whose runtime
// cannot take supervision policy), and delivery keeps digestTarget's runtime boundary as after any transfer. A task
// that cannot be moved (its ledger or the card checkpoint not writable) is logged and keeps its supervisor, and the
// direction stays ended: the owner's Unpin is saved already, undoing it for one task would leave the others moved
// under a direction pinned again, and Move to still moves that task.
func (s *Service) handBackDirectionTasks(ctx context.Context, id string) int {
	cfg := s.settings(ctx)
	main := cfg.Main
	if id == "" || main == "" || id == main || slices.Contains(cfg.Leaders, id) {
		return 0
	}
	if err := s.transferTarget(ctx, cfg, main); err != nil {
		s.logf("direction %s ended: its open tasks keep it as supervisor: %v", short(id), err)
		s.clearEndedDirectionLabels(ctx, id)
		return 0
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		s.logf("direction %s ended: its open tasks keep it as supervisor, the to-dos could not be read: %v", short(id), err)
		return 0
	}
	open := s.todosWhere(ctx, "*", func(t *Todo) bool {
		return !t.closedForGood() && t.Supervision != nil && t.Supervision.Supervisor == id
	})
	moved := 0
	for _, t := range open {
		func() {
			s.supervise.routingMu.Lock()
			defer s.supervise.routingMu.Unlock()
			cur, ok := s.todoNow(t.ID)
			if !ok || cur.closedForGood() {
				return // closed meanwhile
			}
			// Only while id still supervises it: one moved meanwhile stays where it went.
			if _, blockedBy, err := s.transferTaskLocked(ctx, cur, main, id); err != nil {
				s.logf("direction %s ended: task %s keeps it as supervisor: %v (Move to moves it)", short(id), t.ID, err)
			} else if blockedBy == "" {
				moved++
			}
		}()
	}
	if moved > 0 {
		s.logf("direction %s ended: %d open tasks are supervised by the main conversation now", short(id), moved)
	}
	s.clearEndedDirectionLabels(ctx, id)
	return moved
}

func (s *Service) clearEndedDirectionLabels(ctx context.Context, id string) {
	if s.ensureTodosLoaded(ctx) != nil {
		return
	}
	var ids []string
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t != nil && !isAskTodo(t.ID) && !t.closedForGood() && supervisorOf(*t) == "" && t.DirectionID == id {
			ids = append(ids, t.ID)
		}
	}
	s.todos.mu.RUnlock()
	none := ""
	for _, tid := range ids {
		if cur, ok := s.todoNow(tid); !ok || cur.closedForGood() || supervisorOf(cur) != "" || cur.DirectionID != id {
			continue
		}
		if _, err := s.editTodo(ctx, tid, db.TodoEdit{DirectionID: &none}); err != nil {
			s.logf("direction %s ended: to-do %s keeps its label: %v", short(id), tid, err)
		}
	}
}

// routeRoutes are the owner's taps on a direction (docs/protocol/protocol.md "REST (App → hub)").
func (s *Service) routeRoutes() {
	s.handle("GET /api/v1/assistant/directions/offers", func(w http.ResponseWriter, r *http.Request) {
		type offerView struct {
			Conversation string `json:"conversation"`
			routeOffer
		}
		b := &s.offers
		b.mu.Lock()
		if !s.routeOffersLocked(r.Context()) {
			b.mu.Unlock()
			apierr.Write(w, http.StatusServiceUnavailable, errors.New("the direction offers could not be read"))
			return
		}
		list := make([]offerView, 0, len(b.m))
		for id, o := range b.m {
			if o.current() {
				list = append(list, offerView{id, *o})
			}
		}
		b.mu.Unlock()
		slices.SortFunc(list, func(a, b offerView) int { return b.At.Compare(a.At) })
		apierr.WriteJSON(w, map[string]any{"offers": list})
	})
	s.handle("DELETE /api/v1/assistant/directions/offers/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change directions"))
			return
		}
		o, err := s.takeRouteOffer(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"dropped": o != nil})
	})
	convpins.Directions(s.handle, s.makeDirection, s.endDirection, func(ctx context.Context, id string) (string, string, string, bool, error) {
		s.offers.mu.Lock()
		defer s.offers.mu.Unlock()
		if !s.routeOffersLocked(ctx) {
			return "", "", "", false, convpins.ErrUnavailable
		}
		if offer := s.offers.m[id]; offer.current() {
			return offer.Project, offer.NewProject, offer.Title, true, nil
		}
		return "", "", "", false, nil
	})
	convpins.Register(s.handle, s.managerIdentity(), validSessionID, s.editPin)
}

func (s *Service) editPin(ctx context.Context, command convpins.Command) (receipt assistantwire.ConversationPinReceipt, err error) {
	_, err = s.updateProfile(ctx, func(value *Settings, write settings.ProfileEdit) error {
		value.PinnedConversations = value.ordinaryPins()
		receipt, err = command.Apply(ctx, write, &value.PinnedConversations, &value.Leaders, value.Main, value.BackgroundSupervisor, s.sameMachine, func(id string) (string, error) {
			direction, _, loaded := s.directionSnapshot(ctx, id)
			if !loaded {
				return "", convpins.ErrUnavailable
			}
			if direction.Outside != nil {
				return "", convpins.ErrRole
			}
			logical, _, err := s.readLogicalIndex(false)
			if err != nil {
				return "", convpins.ErrUnavailable
			}
			cfg := s.effective(ctx, *value)
			row, err := convpins.Target(id, cfg.MachineID, direction.MachineID, s.assistantMachines(ctx, cfg), logical, s.sameMachine, func(machine string) (proto.Session, bool) {
				if s.devs == nil {
					return s.session(ctx, machine, id)
				}
				session, ok := s.devs.Session(machine, id)
				host, known := s.fleetMachine(machine)
				if !ok || !known {
					return proto.Session{}, false
				}
				// Target consumes the manager's Assistant classification, which raw device rows can lack.
				session.Assistant = host.isAssistant(session) || session.LogicalPlaceholder && session.Assistant
				return session, session.Assistant
			})
			if err != nil {
				return "", err
			}
			machine := row.MachineID
			_, guest, guestErr := s.guestOf(ctx, machine, id)
			origin, ref, _, _, recorded, err := s.conversationOriginOf(ctx, machine, id)
			space, known := s.conversationRowSpace(ctx, row)
			if !known || err != nil || guestErr != nil {
				return "", convpins.ErrUnavailable
			}
			if !recorded {
				origin, ref = row.Origin, row.OriginRef
			}
			if guest || isMeetingRoomCwd(row.Cwd) || space != "" || !convpins.Eligible(row, s.managerIdentity(), origin, ref) {
				return "", convpins.ErrMissing
			}
			return s.canonical(machine), nil
		})
		return err
	}, profileEditOptions{save: convpins.Save[storedSettings](&receipt.Changed)})
	if err == nil {
		ctx = context.WithoutCancel(ctx)
		command.Finish(receipt, func(id string) { s.afterDirectionEnd(ctx, id) }, func() { s.publishSnapshot(ctx, false) })
	}
	return receipt, err
}
