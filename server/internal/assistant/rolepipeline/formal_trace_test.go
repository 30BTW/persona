package rolepipeline

// Formal trace refinement tests for the bounded RolePipeline TLA+ model
// (spec/formal/rolepipeline/RolePipeline.tla). Every scenario drives the real
// exported rolepipeline functions through deterministic targeted scripts plus
// bounded deterministic seeded exploration, asserts the modeled safety
// invariants after every step, and keeps 100% coverage of the modeled actions
// and state milestones.
//
// When PERSONA_ROLEPIPELINE_TRACE_DIR is set, each scenario writes one JSONL
// file whose checkpoints project the real pipeline document into the closed
// TLA state vocabulary. When the variable is unset nothing is written and the
// same assertions run in memory, so `go test ./...` remains fast and clean.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	formalTraceEnv      = "PERSONA_ROLEPIPELINE_TRACE_DIR"
	formalTraceHead     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	formalTraceHeadTok  = "a"
	formalTraceRoleR    = "@review"
	formalTraceRoleQ    = "@qa"
	formalTraceMachine  = "box"
	formalTraceWorkDir  = "/work"
	formalTraceBoundSes = "sess-1"
)

// formalTraceModeledActions mirrors required_actions in
// spec/formal/rolepipeline/module.json and the operators of Next in
// RolePipeline.tla.
var formalTraceModeledActions = []string{
	"Claim",
	"ClaimRefused",
	"FinishDeliveryDone",
	"FinishDeliveryRefusal",
	"FinishDeliverySettled",
	"ReconcileWait",
	"Observe",
	"ObserveIgnored",
	"ImplementPass",
	"BlockedStage0",
	"SeatStart",
	"SeatPass",
	"SeatChanges",
	"SeatFail",
	"SeatBlocked",
	"Settle",
	"Expire",
	"ResumeRework",
	"ResumePlain",
	"ResumeRefused",
	"Complete",
	"CloseTask",
	"TaskRework",
	"TaskReworkRefused",
	"DecideRefused",
	"Quiesce",
}

type formalTraceState struct {
	State        string `json:"state"`
	Cur          int    `json:"cur"`
	Rounds       int    `json:"rounds"`
	MaxRounds    int    `json:"max_rounds"`
	Produced     string `json:"produced"`
	Locked       string `json:"locked"`
	SeatR        string `json:"seat_r"`
	SeatQ        string `json:"seat_q"`
	Delivery     string `json:"delivery"`
	ClaimOpen    int    `json:"claim_open"`
	ClosedReason string `json:"closed_reason"`
	Sealed       bool   `json:"sealed"`
}

type formalTraceCheckpoint struct {
	Scenario string           `json:"scenario"`
	Seq      int              `json:"seq"`
	Actions  []string         `json:"actions"`
	State    formalTraceState `json:"state"`
}

type formalTraceRecorder struct {
	scenario string
	seq      int
	f        *os.File
}

func newFormalTraceRecorder(t *testing.T, scenario string) *formalTraceRecorder {
	t.Helper()
	rec := &formalTraceRecorder{scenario: scenario}
	out := strings.TrimSpace(os.Getenv(formalTraceEnv))
	if out == "" {
		return rec
	}
	t.Cleanup(func() {
		if rec.f != nil {
			_ = rec.f.Close()
		}
	})
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatalf("trace dir: %v", err)
	}
	f, err := os.OpenFile(filepath.Join(out, scenario+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("trace open: %v", err)
	}
	rec.f = f
	return rec
}

func (r *formalTraceRecorder) emit(t *testing.T, actions []string, state formalTraceState) {
	t.Helper()
	if r.f == nil {
		return
	}
	if actions == nil {
		actions = []string{}
	}
	cp := formalTraceCheckpoint{Scenario: r.scenario, Seq: r.seq, Actions: actions, State: state}
	r.seq++
	raw, err := json.Marshal(cp)
	if err != nil {
		t.Fatalf("trace marshal: %v", err)
	}
	if _, err := r.f.Write(append(raw, '\n')); err != nil {
		t.Fatalf("trace write: %v", err)
	}
}

type formalTraceStore struct {
	mu  sync.Mutex
	doc assistantwire.RolePipeline
	rev int64
}

func newFormalTraceStore(p *assistantwire.RolePipeline) *formalTraceStore {
	doc := *Clone(p)
	doc.Revision = 0
	return &formalTraceStore{doc: doc}
}

func (s *formalTraceStore) load() (*assistantwire.RolePipeline, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Clone(&s.doc), nil
}

func (s *formalTraceStore) set(p *assistantwire.RolePipeline) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.doc = *Clone(p)
	s.rev = p.Revision
}

func (s *formalTraceStore) save(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rev != expected {
		return nil, ErrConflict
	}
	p.Revision = s.rev + 1
	p.UpdatedAt = now
	s.rev++
	s.doc = *Clone(p)
	return Clone(&s.doc), nil
}

// formalTraceHost is the narrow durable host the delivery functions need. It
// stores the real pipeline document with compare-and-set revisions and counts
// link/release effect calls; no pipeline rule is faked.
type formalTraceHost struct {
	store       *formalTraceStore
	on          bool
	callFn      func(method string, params, out any) error
	linkErr     error
	recoveryErr error
	links       int
	releases    int
}

func (h *formalTraceHost) On(context.Context) bool { return h.on }
func (h *formalTraceHost) Load(context.Context) (*assistantwire.RolePipeline, error) {
	return h.store.load()
}
func (h *formalTraceHost) Save(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.store.save(p, expected, now)
}
func (h *formalTraceHost) Call(_ context.Context, _, method string, params, out any) error {
	if h.callFn == nil {
		return errors.New("no device call configured")
	}
	return h.callFn(method, params, out)
}
func (h *formalTraceHost) Link(context.Context, assistantwire.RolePipelineStageSession) error {
	h.links++
	return h.linkErr
}
func (h *formalTraceHost) Release(context.Context, assistantwire.RolePipelineMachineID, assistantwire.RolePipelineSessionID) {
	h.releases++
}
func (h *formalTraceHost) CheckRecovered(context.Context, assistantwire.RolePipelineStageSession) error {
	return h.recoveryErr
}

type formalTraceCoverage struct {
	actions    map[string]int
	milestones map[string]bool
}

func newFormalTraceCoverage() *formalTraceCoverage {
	return &formalTraceCoverage{actions: map[string]int{}, milestones: map[string]bool{}}
}

func (c *formalTraceCoverage) record(t *testing.T, action string, st formalTraceState) {
	t.Helper()
	allowed := false
	for _, name := range formalTraceModeledActions {
		if action == name {
			allowed = true
			break
		}
	}
	if !allowed {
		t.Fatalf("action %q is not modeled in RolePipeline.tla", action)
	}
	c.actions[action]++
	c.milestones["state:"+st.State] = true
	c.milestones["seat_r:"+st.SeatR] = true
	c.milestones["seat_q:"+st.SeatQ] = true
	c.milestones["delivery:"+st.Delivery] = true
	c.milestones["produced:"+st.Produced] = true
	c.milestones["locked:"+st.Locked] = true
	c.milestones["claim_open:"+fmt.Sprint(st.ClaimOpen)] = true
	c.milestones["sealed:"+fmt.Sprint(st.Sealed)] = true
	c.milestones["closed:"+st.ClosedReason] = true
}

func formalTraceRoles() []assistantwire.CollaborationRole {
	return []assistantwire.CollaborationRole{
		FromTier("dev", assistantwire.ModelTier{Launcher: "claude", DisplayName: "Developer"}),
		FromTier("review", assistantwire.ModelTier{Launcher: "claude", DisplayName: "Reviewer"}),
		FromTier("qa", assistantwire.ModelTier{Launcher: "claude", DisplayName: "QA"}),
	}
}

func formalTraceInitialPipeline(t *testing.T, now time.Time) *assistantwire.RolePipeline {
	t.Helper()
	maxRework := 1
	p, err := Normalize("todo-formal-trace", "Formal trace pipeline", assistantwire.RolePipelineStartRequest{
		MaxReworkRounds: &maxRework,
		Stages: []assistantwire.RolePipelineStage{
			{Role: "@dev", Kind: assistantwire.RoleStageImplement, Prompt: "implement the change"},
			{Role: "@review", Kind: assistantwire.RoleStageReview,
				ParallelRoles: []assistantwire.CollaborationRoleSlug{formalTraceRoleR, formalTraceRoleQ},
				Prompt:        "verify the exact commit"},
		},
	}, 1, now, formalTraceRoles())
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	return p
}

type formalTraceDriver struct {
	t          *testing.T
	now        time.Time
	host       *formalTraceHost
	store      *formalTraceStore
	rec        *formalTraceRecorder
	coverage   *formalTraceCoverage
	boundSess  string
	scenario   string
	randomStep bool
}

func newFormalTraceDriver(t *testing.T, scenario string, coverage *formalTraceCoverage, record bool) *formalTraceDriver {
	t.Helper()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	p := formalTraceInitialPipeline(t, now)
	store := newFormalTraceStore(p)
	host := &formalTraceHost{store: store, on: true}
	d := &formalTraceDriver{
		t: t, now: now, host: host, store: store, coverage: coverage,
		boundSess: formalTraceBoundSes, scenario: scenario,
	}
	if record {
		d.rec = newFormalTraceRecorder(t, scenario)
	}
	initial := d.state()
	if initial != (formalTraceState{
		State: "running", Cur: 0, Rounds: 0, MaxRounds: 1,
		Produced: "none", Locked: "none", SeatR: "pending", SeatQ: "pending",
		Delivery: "none", ClaimOpen: 0, ClosedReason: "none", Sealed: false,
	}) {
		t.Fatalf("normalized pipeline does not match RolePipeline.tla Init: %+v", initial)
	}
	d.assertInvariants("init")
	if d.rec != nil {
		d.rec.emit(t, nil, initial)
	}
	return d
}

func (d *formalTraceDriver) doc() *assistantwire.RolePipeline {
	d.t.Helper()
	p, err := d.host.Load(context.Background())
	if err != nil || p == nil {
		d.t.Fatalf("load pipeline: %v", err)
	}
	return p
}

func (d *formalTraceDriver) put(p *assistantwire.RolePipeline) {
	d.store.set(p)
}

func formalTraceHeadToken(head string) string {
	switch strings.ToLower(strings.TrimSpace(head)) {
	case "":
		return "none"
	case formalTraceHead:
		return formalTraceHeadTok
	default:
		return "other"
	}
}

func (d *formalTraceDriver) state() formalTraceState {
	d.t.Helper()
	p := d.doc()
	if len(p.Stages) != 2 {
		d.t.Fatalf("stages = %d, want 2", len(p.Stages))
	}
	produced := formalTraceHeadToken(LastProducedHead(p))
	if produced == "other" {
		d.t.Fatalf("unexpected produced head %q", LastProducedHead(p))
	}
	locked := "none"
	seats := p.Stages[1].VerifySeats
	if len(seats) != 2 {
		d.t.Fatalf("stage 1 seats = %d, want 2", len(seats))
	}
	for _, seat := range seats {
		tok := formalTraceHeadToken(seat.Head)
		if tok == "other" {
			d.t.Fatalf("unexpected seat head %q", seat.Head)
		}
		if locked == "none" && tok != "none" {
			locked = tok
		} else if tok != "none" && tok != locked {
			d.t.Fatalf("seat heads differ: %q vs %q", locked, tok)
		}
	}
	delivery := "none"
	claimOpen := 0
	if p.Delivery != nil {
		delivery = string(p.Delivery.PriorState)
		if delivery != "running" && delivery != "rework" {
			d.t.Fatalf("unexpected delivery prior state %q", delivery)
		}
		claimOpen = 1
	}
	closed := "none"
	if p.ClosedReason != "" {
		closed = "set"
	}
	sealed := p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled
	return formalTraceState{
		State: string(p.State), Cur: p.Current, Rounds: p.ReworkRounds, MaxRounds: p.MaxReworkRounds,
		Produced: produced, Locked: locked,
		SeatR: string(seats[0].State), SeatQ: string(seats[1].State),
		Delivery: delivery, ClaimOpen: claimOpen,
		ClosedReason: closed, Sealed: sealed,
	}
}

func (d *formalTraceDriver) step(action string) {
	d.t.Helper()
	st := d.state()
	d.assertInvariants(action)
	d.coverage.record(d.t, action, st)
	if d.rec != nil {
		d.rec.emit(d.t, []string{action}, st)
	}
}

func formalTraceFactProfiles() []TaskFacts {
	return []TaskFacts{
		{},
		{StartFailed: true},
		{Done: true},
		{Cancelled: true},
		{TakenOver: true},
		{Waiting: true},
		{DecisionOpen: true},
		{SessionActive: true},
		{SessionActive: true, Reworking: true},
		{DecisionOpen: true, SessionActive: true},
	}
}

func (d *formalTraceDriver) assertInvariants(step string) {
	d.t.Helper()
	p := d.doc()
	validStates := map[assistantwire.RolePipelineState]bool{
		assistantwire.RolePipelineRunning: true, assistantwire.RolePipelineStateRework: true,
		assistantwire.RolePipelinePendingReview: true, assistantwire.RolePipelineCompleted: true,
		assistantwire.RolePipelineNeedsUser: true, assistantwire.RolePipelineCancelled: true,
	}
	if !validStates[p.State] {
		d.t.Fatalf("%s: invalid state %q", step, p.State)
	}
	if p.Current < 0 || p.Current > 1 {
		d.t.Fatalf("%s: current stage %d out of bounds", step, p.Current)
	}
	if p.ReworkRounds < 0 || p.ReworkRounds > p.MaxReworkRounds || p.MaxReworkRounds < 1 || p.MaxReworkRounds > 2 {
		d.t.Fatalf("%s: rework cap violated: rounds=%d max=%d", step, p.ReworkRounds, p.MaxReworkRounds)
	}
	if want := max(1, p.ReworkRounds); p.MaxReworkRounds != want {
		d.t.Fatalf("%s: max_rounds=%d, want %d for rounds=%d", step, p.MaxReworkRounds, want, p.ReworkRounds)
	}
	if len(p.Reworks) != p.ReworkRounds {
		d.t.Fatalf("%s: reworks ledger %d != rounds %d", step, len(p.Reworks), p.ReworkRounds)
	}
	for i, rw := range p.Reworks {
		if rw.Round != i+1 {
			d.t.Fatalf("%s: rework %d round = %d", step, i, rw.Round)
		}
		if rw.FromStage < 0 || rw.FromStage > 1 || rw.ToStage != 0 {
			d.t.Fatalf("%s: rework %d moves %d -> %d, want target stage 0", step, i, rw.FromStage, rw.ToStage)
		}
	}
	if len(p.Attempts) > 40 {
		d.t.Fatalf("%s: attempts grew past bound: %d", step, len(p.Attempts))
	}
	st := d.state()
	if p.State == assistantwire.RolePipelineStateRework && (p.Current != 0 || p.ReworkRounds == 0) {
		d.t.Fatalf("%s: rework state at cur=%d rounds=%d", step, p.Current, p.ReworkRounds)
	}
	seats := p.Stages[1].VerifySeats
	validSeat := map[assistantwire.RolePipelineSeatState]bool{
		assistantwire.RolePipelineSeatStatePending: true, assistantwire.RolePipelineSeatStateRunning: true,
		assistantwire.RolePipelineSeatStatePassed: true, assistantwire.RolePipelineSeatStateChanges: true,
		assistantwire.RolePipelineSeatStateFailed: true,
	}
	for i, seat := range seats {
		if !validSeat[seat.State] {
			d.t.Fatalf("%s: seat %d invalid state %q", step, i, seat.State)
		}
		if seat.State == assistantwire.RolePipelineSeatStatePassed || seat.State == assistantwire.RolePipelineSeatStateChanges {
			if st.Locked == "none" || st.Locked != st.Produced {
				d.t.Fatalf("%s: seat %d is %s without the produced head locked: locked=%s produced=%s",
					step, i, seat.State, st.Locked, st.Produced)
			}
		}
	}
	if st.Locked != "none" && st.Locked != st.Produced {
		d.t.Fatalf("%s: locked head %s != produced head %s", step, st.Locked, st.Produced)
	}
	if p.State == assistantwire.RolePipelinePendingReview || p.State == assistantwire.RolePipelineCompleted {
		if p.Current != 1 || seats[0].State != assistantwire.RolePipelineSeatStatePassed ||
			seats[1].State != assistantwire.RolePipelineSeatStatePassed || !FinalPassed(p) {
			d.t.Fatalf("%s: %s without a passing quorum: cur=%d seats=%+v finalPassed=%v",
				step, p.State, p.Current, seats, FinalPassed(p))
		}
	}
	if p.State == assistantwire.RolePipelineCompleted {
		if !FinalPassed(p) || p.ClosedReason != "" || p.Delivery != nil {
			d.t.Fatalf("%s: completed invariant violated: finalPassed=%v reason=%q delivery=%v",
				step, FinalPassed(p), p.ClosedReason, p.Delivery)
		}
	}
	if p.State == assistantwire.RolePipelineCancelled && p.ClosedReason == "" {
		d.t.Fatalf("%s: cancelled pipeline has no closed reason", step)
	}
	live := ObservesLive(p)
	if want := p.Delivery == nil && (p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework); live != want {
		d.t.Fatalf("%s: ObservesLive=%v, want %v (state=%s delivery=%v)", step, live, want, p.State, p.Delivery)
	}
	if p.Delivery != nil {
		prior := string(p.Delivery.PriorState)
		if prior != "running" && prior != "rework" {
			d.t.Fatalf("%s: delivery prior state %q", step, prior)
		}
		switch p.State {
		case assistantwire.RolePipelineRunning, assistantwire.RolePipelineStateRework:
			if string(p.State) != prior {
				d.t.Fatalf("%s: delivery prior %q does not match active state %q", step, prior, p.State)
			}
		case assistantwire.RolePipelineNeedsUser, assistantwire.RolePipelineCancelled:
		default:
			d.t.Fatalf("%s: delivery claimed in unexpected state %q", step, p.State)
		}
	}
	// EffectiveState / ObservesLive fence: whenever the pipeline does not observe a
	// live session (claimed delivery or non-active state), no effective state may
	// expose a live-only session classification.
	observedToks := []assistantwire.RolePipelineEffectiveState{
		"", assistantwire.RolePipelineEffectiveStateReceiptMissing,
		assistantwire.RolePipelineEffectiveStateInterrupted,
		assistantwire.RolePipelineEffectiveStateUsageLimit,
		assistantwire.RolePipelineEffectiveStateNeedsUser,
	}
	liveOnly := map[assistantwire.RolePipelineEffectiveState]bool{
		assistantwire.RolePipelineEffectiveStateReceiptMissing: true,
		assistantwire.RolePipelineEffectiveStateInterrupted:    true,
		assistantwire.RolePipelineEffectiveStateUsageLimit:     true,
	}
	for _, facts := range formalTraceFactProfiles() {
		for _, observed := range observedToks {
			got := EffectiveState(p, facts, observed)
			if !live && liveOnly[got] {
				d.t.Fatalf("%s: non-live pipeline exposed %s for observed=%q facts=%+v", step, got, observed, facts)
			}
			if p.State == assistantwire.RolePipelineCompleted && FinalPassed(p) && got != assistantwire.RolePipelineEffectiveStateCompleted {
				d.t.Fatalf("%s: completed pipeline effective=%s for observed=%q facts=%+v", step, got, observed, facts)
			}
			if p.State == assistantwire.RolePipelineCancelled && p.ClosedReason != "" && got != assistantwire.RolePipelineEffectiveStateClosed {
				d.t.Fatalf("%s: closed cancelled pipeline effective=%s", step, got)
			}
		}
	}
	for _, observed := range observedToks {
		if liveOnly[observed] {
			got := EffectiveState(p, TaskFacts{}, observed)
			if live && got != observed {
				d.t.Fatalf("%s: live pipeline ignored observation %s: got %s", step, observed, got)
			}
			if !live && got == observed {
				d.t.Fatalf("%s: non-live pipeline echoed observation %s", step, observed)
			}
		}
	}
}

func (d *formalTraceDriver) roleSlug(role string) assistantwire.CollaborationRoleSlug {
	switch role {
	case "r":
		return formalTraceRoleR
	case "q":
		return formalTraceRoleQ
	default:
		d.t.Fatalf("unknown seat role %q", role)
		return ""
	}
}

func (d *formalTraceDriver) roleIndex(role string) int {
	switch role {
	case "r":
		return 0
	case "q":
		return 1
	default:
		d.t.Fatalf("unknown seat role %q", role)
		return -1
	}
}

func (d *formalTraceDriver) seatIndex(role string) int { return d.roleIndex(role) }

func formalTraceSeatState(p *assistantwire.RolePipeline, role string) assistantwire.RolePipelineSeatState {
	index := 0
	if role == "q" {
		index = 1
	}
	return p.Stages[1].VerifySeats[index].State
}

func (d *formalTraceDriver) seatState(role string) assistantwire.RolePipelineSeatState {
	return formalTraceSeatState(d.doc(), role)
}

func formalTraceStopped(session string) proto.Session {
	return proto.Session{MachineID: formalTraceMachine, SessionID: session, State: proto.StateIdle}
}

func formalTraceWorking(session string) proto.Session {
	return proto.Session{MachineID: formalTraceMachine, SessionID: session, State: proto.StateWorking}
}

func formalTraceInterrupted(session string) proto.Session {
	s := formalTraceStopped(session)
	s.TurnError = "API Error: connection lost"
	return s
}

func formalTraceLimited(session string, now time.Time) proto.Session {
	reset := now.Add(time.Hour)
	return proto.Session{
		MachineID: formalTraceMachine, SessionID: session, State: proto.StateIdle,
		TurnError: "usage limit reached", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset,
	}
}

func (d *formalTraceDriver) claim() {
	d.t.Helper()
	p := d.doc()
	target := assistantwire.RolePipelineStageSession{StageIndex: p.Current, MachineID: formalTraceMachine, Cwd: formalTraceWorkDir}
	claimed, err := ClaimDelivery(context.Background(), d.host, p, target, "prior", d.now)
	if err != nil || claimed == nil || claimed.Delivery == nil {
		d.t.Fatalf("ClaimDelivery: claimed=%v err=%v", claimed, err)
	}
	d.step("Claim")
}

func (d *formalTraceDriver) claimRefused() {
	d.t.Helper()
	p := d.doc()
	target := assistantwire.RolePipelineStageSession{StageIndex: p.Current, MachineID: formalTraceMachine, Cwd: formalTraceWorkDir}
	if _, err := ClaimDelivery(context.Background(), d.host, p, target, "prior", d.now); !errors.Is(err, ErrConflict) {
		d.t.Fatalf("ClaimDelivery refusal: err=%v, want ErrConflict", err)
	}
	d.step("ClaimRefused")
}

func (d *formalTraceDriver) finishDeliveryDone(session string) {
	d.t.Helper()
	p := d.doc()
	op := p.Delivery
	if op == nil {
		d.t.Fatal("FinishDeliveryDone without a claim")
	}
	if err := FinishDelivery(context.Background(), d.host, op, assistantwire.RolePipelineSessionID(session), "claude", nil, d.now); err != nil {
		d.t.Fatalf("FinishDeliveryDone: %v", err)
	}
	got := d.doc()
	if got.Delivery != nil || (got.State != assistantwire.RolePipelineRunning && got.State != assistantwire.RolePipelineStateRework) {
		d.t.Fatalf("FinishDeliveryDone left delivery=%v state=%s", got.Delivery, got.State)
	}
	d.boundSess = session
	d.step("FinishDeliveryDone")
}

func (d *formalTraceDriver) finishDeliveryRefusal() {
	d.t.Helper()
	p := d.doc()
	op := p.Delivery
	if op == nil {
		d.t.Fatal("FinishDeliveryRefusal without a claim")
	}
	err := FinishDelivery(context.Background(), d.host, op, "", "", errors.New("the computer did not accept the stage handoff"), d.now)
	if err != nil {
		d.t.Fatalf("FinishDeliveryRefusal: %v", err)
	}
	got := d.doc()
	if got.Delivery != nil || got.State != assistantwire.RolePipelineNeedsUser {
		d.t.Fatalf("FinishDeliveryRefusal left delivery=%v state=%s", got.Delivery, got.State)
	}
	d.step("FinishDeliveryRefusal")
}

func (d *formalTraceDriver) finishDeliverySettled() {
	d.t.Helper()
	p := d.doc()
	op := p.Delivery
	if op == nil {
		d.t.Fatal("FinishDeliverySettled without a claim")
	}
	err := FinishDelivery(context.Background(), d.host, op, "late", "", nil, d.now)
	if !errors.Is(err, ErrConflict) {
		d.t.Fatalf("FinishDeliverySettled: err=%v, want ErrConflict", err)
	}
	got := d.doc()
	if got.Delivery != nil {
		d.t.Fatalf("FinishDeliverySettled kept delivery=%+v", got.Delivery)
	}
	d.step("FinishDeliverySettled")
}

func (d *formalTraceDriver) reconcileWait() {
	d.t.Helper()
	p := d.doc()
	if p.Delivery == nil {
		d.t.Fatal("ReconcileWait without a claim")
	}
	// PR 1C: a claim whose start RPC has not been attempted is not timed out; model the submitted start attempt the
	// five-minute claim timeout applies to.
	if p.Delivery.StartAttemptedAt.IsZero() {
		if err := claimStartStep(context.Background(), d.host, p, false, d.now); err != nil {
			d.t.Fatalf("ReconcileWait claim start: %v", err)
		}
		p = d.doc()
	}
	d.host.callFn = func(string, any, any) error { return errors.New("device offline") }
	err := ReconcileDelivery(context.Background(), d.host, p, d.now.Add(6*time.Minute))
	if err == nil {
		d.t.Fatal("ReconcileDelivery succeeded with an offline device call")
	}
	d.host.callFn = nil
	got := d.doc()
	if got.State != assistantwire.RolePipelineNeedsUser || got.Delivery == nil {
		d.t.Fatalf("ReconcileWait state=%s delivery=%v, want needs_user with claim", got.State, got.Delivery)
	}
	d.step("ReconcileWait")
}

func (d *formalTraceDriver) observeLive(session proto.Session) assistantwire.RolePipelineEffectiveState {
	d.t.Helper()
	p := d.doc()
	if !ObservesLive(p) {
		d.t.Fatalf("observeLive on a non-live pipeline: state=%s delivery=%v", p.State, p.Delivery)
	}
	got := ObserveSessions(p, []proto.Session{session}, d.now)
	d.step("Observe")
	return got
}

func (d *formalTraceDriver) observeIgnored(session proto.Session) {
	d.t.Helper()
	p := d.doc()
	if ObservesLive(p) {
		d.t.Fatalf("observeIgnored on a live pipeline: state=%s", p.State)
	}
	if got := ObserveSessions(p, []proto.Session{session}, d.now); got != "" {
		d.t.Fatalf("ObserveSessions on a non-live pipeline returned %q", got)
	}
	d.step("ObserveIgnored")
}

func (d *formalTraceDriver) decideRefused() {
	d.t.Helper()
	p := d.doc()
	before := d.state()
	wantErr := error(ErrInvalid)
	if p.Delivery != nil {
		wantErr = ErrConflict
	}
	_, err := Decide(p, assistantwire.RolePipelineReceipt{
		StageIndex: p.Current, Kind: assistantwire.RoleReceiptKind("maybe"), Summary: "not a receipt",
	}, d.now)
	if !errors.Is(err, wantErr) {
		d.t.Fatalf("Decide invalid receipt: err=%v, want %v", err, wantErr)
	}
	if got := d.state(); got != before {
		d.t.Fatalf("refused receipt changed the projection: %+v -> %+v", before, got)
	}
	d.step("DecideRefused")
}

func (d *formalTraceDriver) implementPass() {
	d.t.Helper()
	p := d.doc()
	dec, err := Decide(p, assistantwire.RolePipelineReceipt{
		StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: formalTraceHead, Summary: "implemented",
	}, d.now)
	if err != nil || !dec.Accepted || p.Current != 1 || p.State != assistantwire.RolePipelineRunning {
		d.t.Fatalf("ImplementPass: dec=%+v err=%v current=%d state=%s", dec, err, p.Current, p.State)
	}
	d.put(p)
	d.step("ImplementPass")
}

func (d *formalTraceDriver) blockedStage0() {
	d.t.Helper()
	p := d.doc()
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{
		StageIndex: 0, Kind: assistantwire.RoleReceiptBlocked, Summary: "missing input",
	}, d.now); err != nil || p.State != assistantwire.RolePipelineNeedsUser {
		d.t.Fatalf("BlockedStage0: err=%v state=%s", err, p.State)
	}
	d.put(p)
	d.step("BlockedStage0")
}

func (d *formalTraceDriver) seatStartAt(role string, at time.Time) {
	d.t.Helper()
	p := d.doc()
	if !SeatStarted(p, 1, d.roleSlug(role), formalTraceMachine, assistantwire.RolePipelineSessionID("seat-"+role), at) {
		d.t.Fatalf("SeatStarted(%s) refused: state=%s cur=%d seat=%s", role, p.State, p.Current, d.seatState(role))
	}
	d.put(p)
	d.step("SeatStart")
}

func (d *formalTraceDriver) seatStart(role string) { d.seatStartAt(role, d.now) }

func (d *formalTraceDriver) seatVerdict(role, verdict, action string) {
	d.t.Helper()
	p := d.doc()
	receipt := assistantwire.RolePipelineReceipt{
		StageIndex: 1, Kind: assistantwire.RoleReceiptDone, SeatRole: d.roleSlug(role),
		Head: formalTraceHead, Verdict: verdict, Summary: "seat " + verdict,
	}
	if verdict == assistantwire.RoleVerdictChanges {
		receipt.Findings = []string{"the change still leaks"}
	}
	if _, err := Decide(p, receipt, d.now); err != nil {
		d.t.Fatalf("%s(%s): %v", action, role, err)
	}
	if got := formalTraceSeatState(p, role); (verdict == assistantwire.RoleVerdictPass && got != assistantwire.RolePipelineSeatStatePassed) ||
		(verdict == assistantwire.RoleVerdictChanges && got != assistantwire.RolePipelineSeatStateChanges) {
		d.t.Fatalf("%s(%s) left seat state %s", action, role, got)
	}
	d.put(p)
	d.step(action)
}

func (d *formalTraceDriver) seatPass(role string) {
	d.seatVerdict(role, assistantwire.RoleVerdictPass, "SeatPass")
}

func (d *formalTraceDriver) seatChanges(role string) {
	d.seatVerdict(role, assistantwire.RoleVerdictChanges, "SeatChanges")
}

func (d *formalTraceDriver) seatFail(role string) {
	d.t.Helper()
	p := d.doc()
	if !SeatFailed(p, 1, d.roleSlug(role), "verification seat did not start", d.now) {
		d.t.Fatalf("SeatFailed(%s) refused in state=%s seat=%s", role, p.State, d.seatState(role))
	}
	if got := formalTraceSeatState(p, role); got != assistantwire.RolePipelineSeatStateFailed {
		d.t.Fatalf("SeatFailed(%s) left seat %s", role, got)
	}
	d.put(p)
	d.step("SeatFail")
}

func (d *formalTraceDriver) seatBlocked(role string) {
	d.t.Helper()
	p := d.doc()
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{
		StageIndex: 1, Kind: assistantwire.RoleReceiptBlocked, SeatRole: d.roleSlug(role), Summary: "seat blocked",
	}, d.now); err != nil {
		d.t.Fatalf("SeatBlocked(%s): %v", role, err)
	}
	if got := formalTraceSeatState(p, role); got != assistantwire.RolePipelineSeatStateFailed {
		d.t.Fatalf("SeatBlocked(%s) left seat %s", role, got)
	}
	d.put(p)
	d.step("SeatBlocked")
}

func (d *formalTraceDriver) settle() {
	d.t.Helper()
	p := d.doc()
	if _, resolved := SettleSeats(p, d.now); !resolved {
		d.t.Fatalf("SettleSeats did not resolve in state=%s seats=%+v", p.State, p.Stages[1].VerifySeats)
	}
	d.put(p)
	d.step("Settle")
}

func (d *formalTraceDriver) expireAt(role string, at time.Time) {
	d.t.Helper()
	p := d.doc()
	if p.Stages[1].VerifySeats[d.seatIndex(role)].State != assistantwire.RolePipelineSeatStateRunning &&
		p.Stages[1].VerifySeats[d.seatIndex(role)].State != assistantwire.RolePipelineSeatStatePending {
		d.t.Fatalf("expire(%s): seat is %s", role, d.seatState(role))
	}
	other := "q"
	if role == "q" {
		other = "r"
	}
	otherBefore := formalTraceSeatState(p, other)
	if _, changed := ExpireSeats(p, at, SeatTimeout); !changed {
		d.t.Fatalf("ExpireSeats changed=false at %v", at)
	}
	if got := formalTraceSeatState(p, role); got != assistantwire.RolePipelineSeatStateFailed {
		d.t.Fatalf("ExpireSeats(%s) left seat %s", role, got)
	}
	if got := formalTraceSeatState(p, other); got != otherBefore {
		d.t.Fatalf("ExpireSeats(%s) also changed %s from %s to %s", role, other, otherBefore, got)
	}
	d.put(p)
	d.step("Expire")
}

func (d *formalTraceDriver) resume() bool {
	d.t.Helper()
	p := d.doc()
	rework, err := PrepareResume(p, d.now)
	if err != nil {
		d.t.Fatalf("PrepareResume: %v", err)
	}
	if p.ReworkRounds > 2 || p.MaxReworkRounds > 2 {
		d.t.Fatalf("PrepareResume exceeded the bounded round limit: rounds=%d max=%d", p.ReworkRounds, p.MaxReworkRounds)
	}
	d.put(p)
	if rework {
		d.step("ResumeRework")
	} else {
		d.step("ResumePlain")
	}
	return rework
}

func (d *formalTraceDriver) resumeRefused() {
	d.t.Helper()
	p := d.doc()
	if _, err := PrepareResume(p, d.now); err == nil {
		d.t.Fatal("PrepareResume succeeded where RolePipeline.tla requires refusal")
	}
	d.step("ResumeRefused")
}

func (d *formalTraceDriver) complete() {
	d.t.Helper()
	p := d.doc()
	res := SyncTaskReviewDetailed(p, "accepted", "", d.now)
	if !res.Changed || p.State != assistantwire.RolePipelineCompleted {
		d.t.Fatalf("Complete: res=%+v state=%s", res, p.State)
	}
	d.put(p)
	d.step("Complete")
}

func (d *formalTraceDriver) closeTask(verdict string) {
	d.t.Helper()
	p := d.doc()
	if p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled {
		d.t.Fatalf("closeTask on terminal state %s", p.State)
	}
	res := SyncTaskReviewDetailed(p, verdict, "closed by task review", d.now)
	if !res.Changed || p.State != assistantwire.RolePipelineCancelled || p.ClosedReason == "" {
		d.t.Fatalf("closeTask(%s): res=%+v state=%s reason=%q", verdict, res, p.State, p.ClosedReason)
	}
	d.put(p)
	d.step("CloseTask")
}

func (d *formalTraceDriver) taskRework() {
	d.t.Helper()
	p := d.doc()
	res := SyncTaskReviewDetailed(p, "rework", "send back to the writer", d.now)
	if !res.Changed || !res.Rerouted || p.State != assistantwire.RolePipelineStateRework || p.Current != 0 {
		d.t.Fatalf("TaskRework: res=%+v state=%s current=%d", res, p.State, p.Current)
	}
	d.put(p)
	d.step("TaskRework")
}

func (d *formalTraceDriver) taskReworkRefused() {
	d.t.Helper()
	p := d.doc()
	before := d.state()
	res := SyncTaskReviewDetailed(p, "rework", "refused rework", d.now)
	if res.Changed {
		d.t.Fatalf("TaskReworkRefused changed the document: res=%+v", res)
	}
	if got := d.state(); got != before {
		d.t.Fatalf("TaskReworkRefused changed projection: %+v -> %+v", before, got)
	}
	d.step("TaskReworkRefused")
}

func (d *formalTraceDriver) quiesce() {
	d.t.Helper()
	p := d.doc()
	if p.State != assistantwire.RolePipelineCompleted && p.State != assistantwire.RolePipelineCancelled {
		d.t.Fatalf("quiesce on active state %s", p.State)
	}
	if CloseForTask(p, assistantwire.RolePipelineClosedTaskClosed, d.now) {
		d.t.Fatal("CloseForTask changed a terminal pipeline")
	}
	d.step("Quiesce")
}

// ---- targeted scenarios -----------------------------------------------------

func formalTraceScenarioHappy(t *testing.T, cov *formalTraceCoverage, record bool) {
	d := newFormalTraceDriver(t, "happy_claim_observe_complete", cov, record)
	d.claim()
	d.claimRefused()
	d.decideRefused()
	d.observeIgnored(formalTraceStopped(formalTraceBoundSes))
	d.finishDeliveryDone(formalTraceBoundSes)
	d.now = d.now.Add(receiptStartupGrace)
	if got := d.observeLive(formalTraceStopped(formalTraceBoundSes)); got != assistantwire.RolePipelineEffectiveStateReceiptMissing {
		t.Fatalf("stopped bound session = %q, want receipt_missing", got)
	}
	if got := d.observeLive(formalTraceInterrupted(formalTraceBoundSes)); got != assistantwire.RolePipelineEffectiveStateInterrupted {
		t.Fatalf("interrupted bound session = %q", got)
	}
	if got := d.observeLive(formalTraceLimited(formalTraceBoundSes, d.now)); got != assistantwire.RolePipelineEffectiveStateUsageLimit {
		t.Fatalf("limited bound session = %q", got)
	}
	if got := d.observeLive(formalTraceWorking(formalTraceBoundSes)); got != "" {
		t.Fatalf("working bound session = %q, want empty", got)
	}
	d.implementPass()
	d.seatStart("r")
	d.seatStart("q")
	d.seatPass("r")
	d.seatPass("q")
	d.observeIgnored(formalTraceStopped(formalTraceBoundSes))
	d.complete()
	d.quiesce()
}

func formalTraceScenarioReworkBudgetResume(t *testing.T, cov *formalTraceCoverage, record bool) {
	d := newFormalTraceDriver(t, "seat_changes_rework_budget_resume", cov, record)
	d.implementPass()
	d.seatStart("r")
	d.seatStart("q")
	d.seatChanges("r")
	d.seatChanges("q")
	if p := d.doc(); p.State != assistantwire.RolePipelineStateRework || p.Current != 0 || p.ReworkRounds != 1 {
		t.Fatalf("first changes round = state=%s current=%d rounds=%d", p.State, p.Current, p.ReworkRounds)
	}
	d.implementPass()
	d.seatStart("r")
	d.seatStart("q")
	d.seatChanges("r")
	d.seatPass("q")
	if p := d.doc(); p.State != assistantwire.RolePipelineNeedsUser || p.ReworkRounds != 1 {
		t.Fatalf("cap exhaustion = state=%s rounds=%d", p.State, p.ReworkRounds)
	}
	if rework := d.resume(); !rework {
		t.Fatal("PrepareResume did not grant the exhausted rework round")
	}
	if p := d.doc(); p.State != assistantwire.RolePipelineStateRework || p.ReworkRounds != 2 || p.MaxReworkRounds != 2 || p.Current != 0 {
		t.Fatalf("resumed rework = state=%s rounds=%d/%d current=%d", p.State, p.ReworkRounds, p.MaxReworkRounds, p.Current)
	}
}

func formalTraceScenarioBlockedResumeCancel(t *testing.T, cov *formalTraceCoverage, record bool) {
	d := newFormalTraceDriver(t, "blocked_resume_cancel", cov, record)
	d.blockedStage0()
	if rework := d.resume(); rework {
		t.Fatal("PrepareResume returned rework for a blocked stage 0")
	}
	d.claim()
	d.reconcileWait()
	d.resumeRefused()
	d.finishDeliveryDone("restored")
	d.claim()
	d.observeIgnored(formalTraceStopped("restored"))
	d.finishDeliveryRefusal()
	d.resume()
	d.closeTask("cancelled")
	d.observeIgnored(formalTraceStopped("restored"))
	d.quiesce()
}

func formalTraceScenarioDeliveryRefusalSettled(t *testing.T, cov *formalTraceCoverage, record bool) {
	d := newFormalTraceDriver(t, "delivery_refusal_settled", cov, record)
	d.claim()
	d.finishDeliveryRefusal()
	d.resume()
	d.claim()
	d.closeTask("closed")
	if p := d.doc(); p.State != assistantwire.RolePipelineCancelled || p.Delivery == nil {
		t.Fatalf("closed while claimed = state=%s delivery=%v", p.State, p.Delivery)
	}
	d.finishDeliverySettled()
	d.taskReworkRefused()
	d.resumeRefused()
	d.observeIgnored(formalTraceStopped("sess-x"))
	d.quiesce()
}

func formalTraceScenarioParallelFailSettleExpire(t *testing.T, cov *formalTraceCoverage, record bool) {
	d := newFormalTraceDriver(t, "parallel_fail_settle_expire", cov, record)
	d.implementPass()
	d.seatStart("r")
	d.seatStart("q")
	d.seatFail("q")
	d.seatFail("r")
	d.settle()
	d.resume()
	d.seatBlocked("r")
	d.seatBlocked("q")
	d.resume()
	d.seatStartAt("r", d.now.Add(-SeatTimeout-time.Minute))
	d.seatStartAt("q", d.now.Add(-time.Minute))
	d.expireAt("r", d.now)
	d.expireAt("q", d.now.Add(31*time.Minute))
	if p := d.doc(); p.State != assistantwire.RolePipelineNeedsUser {
		t.Fatalf("expired seats = state=%s", p.State)
	}
}

func formalTraceScenarioTaskReworkCompletedReopen(t *testing.T, cov *formalTraceCoverage, record bool) {
	d := newFormalTraceDriver(t, "task_rework_completed_reopen", cov, record)
	d.implementPass()
	d.seatPass("r")
	d.seatPass("q")
	d.complete()
	if p := d.doc(); p.State != assistantwire.RolePipelineCompleted || p.ReworkRounds != 0 {
		t.Fatalf("completed = state=%s rounds=%d", p.State, p.ReworkRounds)
	}
	d.taskRework()
	if p := d.doc(); p.State != assistantwire.RolePipelineStateRework || p.ReworkRounds != 1 {
		t.Fatalf("reopened completed = state=%s rounds=%d", p.State, p.ReworkRounds)
	}
	d.taskReworkRefused()
	d.implementPass()
	d.seatPass("r")
	d.seatPass("q")
	d.taskReworkRefused()
	d.complete()
	d.taskReworkRefused()
	d.quiesce()
}

func formalTraceScenarioDeliveryReworkRestore(t *testing.T, cov *formalTraceCoverage, record bool) {
	d := newFormalTraceDriver(t, "delivery_rework_restore", cov, record)
	d.implementPass()
	d.seatStart("r")
	d.seatStart("q")
	d.seatChanges("r")
	d.seatChanges("q")
	d.claim()
	d.reconcileWait()
	d.resumeRefused()
	d.finishDeliveryDone("restored-rework")
	d.observeLive(formalTraceWorking("restored-rework"))
	d.closeTask("taken_over")
	d.quiesce()
}

// TestFormalTraceExport drives deterministic targeted scenarios through the real
// exported rolepipeline API and records normalized JSONL checkpoints when
// PERSONA_ROLEPIPELINE_TRACE_DIR is set. RolePipeline.tla is refined against
// these traces by spec/formal/harness/trace_validator.py.
func formalTraceRunTargeted(t *testing.T, cov *formalTraceCoverage, record bool) {
	t.Helper()
	scenarios := []struct {
		name string
		run  func(*testing.T, *formalTraceCoverage, bool)
	}{
		{"happy_claim_observe_complete", formalTraceScenarioHappy},
		{"seat_changes_rework_budget_resume", formalTraceScenarioReworkBudgetResume},
		{"blocked_resume_cancel", formalTraceScenarioBlockedResumeCancel},
		{"delivery_refusal_settled", formalTraceScenarioDeliveryRefusalSettled},
		{"parallel_fail_settle_expire", formalTraceScenarioParallelFailSettleExpire},
		{"task_rework_completed_reopen", formalTraceScenarioTaskReworkCompletedReopen},
		{"delivery_rework_restore", formalTraceScenarioDeliveryReworkRestore},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) { scenario.run(t, cov, record) })
	}
}

func formalTraceRunSeeded(t *testing.T, cov *formalTraceCoverage, record bool) {
	t.Helper()
	seeds := 8
	steps := 80
	for seed := 0; seed < seeds; seed++ {
		scenario := fmt.Sprintf("random_%02d", seed)
		t.Run(scenario, func(t *testing.T) {
			d := newFormalTraceDriver(t, scenario, cov, record)
			rnd := rand.New(rand.NewSource(int64(20261225 + seed)))
			for step := 0; step < steps; step++ {
				formalTraceRandomStep(t, d, rnd)
			}
		})
	}
}

// TestFormalTraceExport drives deterministic targeted scenarios and bounded
// deterministic seeded exploration through the real exported rolepipeline API
// and records normalized JSONL checkpoints when PERSONA_ROLEPIPELINE_TRACE_DIR
// is set. RolePipeline.tla is refined against these traces by
// spec/formal/harness/trace_validator.py. Both phases share one coverage
// tracker so 100% of modeled actions and milestones must be reached.
func TestFormalTraceExport(t *testing.T) {
	cov := newFormalTraceCoverage()
	formalTraceRunTargeted(t, cov, true)
	formalTraceRunSeeded(t, cov, true)
	formalTraceAssertCoverage(t, cov)
}

// formalTraceRandomStep selects a model-consistent real operation from the
// current document. It only chooses transitions the TLA model defines and
// never calls a production function out of its guarded precondition.
func formalTraceRandomStep(t *testing.T, d *formalTraceDriver, rnd *rand.Rand) {
	t.Helper()
	p := d.doc()
	state := p.State
	active := state == assistantwire.RolePipelineRunning || state == assistantwire.RolePipelineStateRework
	claimed := p.Delivery != nil
	cur := p.Current
	exhausted := cur == 1 && p.ReworkRounds >= p.MaxReworkRounds &&
		(p.Stages[1].VerifySeats[0].State == assistantwire.RolePipelineSeatStateChanges ||
			p.Stages[1].VerifySeats[1].State == assistantwire.RolePipelineSeatStateChanges)
	pick := func(opts []string) string {
		if len(opts) == 0 {
			t.Fatalf("no modeled operation for state=%s cur=%d delivery=%v seats=%+v", state, cur, claimed, p.Stages[1].VerifySeats)
		}
		return opts[rnd.Intn(len(opts))]
	}
	roleChoice := func() string {
		if rnd.Intn(2) == 0 {
			return "r"
		}
		return "q"
	}
	verdictChoice := func() string {
		switch rnd.Intn(3) {
		case 0:
			return "cancelled"
		case 1:
			return "closed"
		default:
			return "taken_over"
		}
	}
	options := []string{}
	if claimed {
		switch state {
		case assistantwire.RolePipelineRunning, assistantwire.RolePipelineStateRework, assistantwire.RolePipelineNeedsUser:
			options = append(options, "finishDone", "finishRefusal", "claimRefused", "decideRefused", "observeIgnored", "resumeRefused")
			if active {
				options = append(options, "reconcileWait")
			}
		case assistantwire.RolePipelineCancelled, assistantwire.RolePipelineCompleted:
			options = append(options, "finishSettled", "claimRefused", "decideRefused", "observeIgnored", "resumeRefused")
		}
		options = append(options, "closeTask")
		if state == assistantwire.RolePipelineCancelled || state == assistantwire.RolePipelineCompleted {
			// closeTask is only valid on a non-terminal document.
			filtered := options[:0]
			for _, o := range options {
				if o != "closeTask" {
					filtered = append(filtered, o)
				}
			}
			options = filtered
		}
	} else {
		switch state {
		case assistantwire.RolePipelineRunning, assistantwire.RolePipelineStateRework:
			if cur == 0 {
				options = append(options, "implementPass", "blockedStage0", "claim", "closeTask",
					"taskReworkRefused", "observe", "resumeRefused", "decideRefused")
			} else {
				seats := p.Stages[1].VerifySeats
				allTerminal := true
				anyOutstanding := false
				anyPending := false
				for _, seat := range seats {
					switch seat.State {
					case assistantwire.RolePipelineSeatStatePending:
						anyPending, anyOutstanding = true, true
						allTerminal = false
					case assistantwire.RolePipelineSeatStateRunning:
						anyOutstanding = true
						allTerminal = false
					}
				}
				if anyPending {
					options = append(options, "seatStart")
				}
				if anyOutstanding {
					options = append(options, "seatPass", "seatChanges", "seatFail", "seatBlocked")
				}
				if allTerminal {
					options = append(options, "settle")
				}
				options = append(options, "closeTask", "observe", "resumeRefused", "decideRefused")
				if p.ReworkRounds < p.MaxReworkRounds {
					options = append(options, "taskRework")
				} else {
					options = append(options, "taskReworkRefused")
				}
			}
		case assistantwire.RolePipelineNeedsUser:
			if !(exhausted && p.ReworkRounds >= 2) {
				options = append(options, "resume")
			}
			options = append(options, "closeTask", "claimRefused", "observeIgnored", "decideRefused")
			if p.ReworkRounds < p.MaxReworkRounds {
				options = append(options, "taskRework")
			} else {
				options = append(options, "taskReworkRefused")
			}
		case assistantwire.RolePipelinePendingReview:
			options = append(options, "complete", "closeTask", "claimRefused", "observeIgnored", "resumeRefused", "decideRefused")
			if p.ReworkRounds < p.MaxReworkRounds {
				options = append(options, "taskRework")
			} else {
				options = append(options, "taskReworkRefused")
			}
		case assistantwire.RolePipelineCompleted:
			options = append(options, "quiesce", "claimRefused", "observeIgnored", "resumeRefused", "decideRefused")
			if p.ReworkRounds < p.MaxReworkRounds {
				options = append(options, "taskRework")
			} else {
				options = append(options, "taskReworkRefused")
			}
		case assistantwire.RolePipelineCancelled:
			options = append(options, "quiesce", "claimRefused", "observeIgnored", "resumeRefused",
				"taskReworkRefused", "decideRefused")
		}
	}
	switch pick(options) {
	case "finishDone":
		d.finishDeliveryDone("delivered")
	case "finishRefusal":
		d.finishDeliveryRefusal()
	case "finishSettled":
		d.finishDeliverySettled()
	case "reconcileWait":
		d.reconcileWait()
	case "claimRefused":
		d.claimRefused()
	case "claim":
		d.claim()
	case "decideRefused":
		d.decideRefused()
	case "observe":
		d.observeLive(formalTraceWorking("probe-session"))
	case "observeIgnored":
		d.observeIgnored(formalTraceStopped("probe-session"))
	case "implementPass":
		d.implementPass()
	case "blockedStage0":
		d.blockedStage0()
	case "seatStart":
		seats := p.Stages[1].VerifySeats
		role := roleChoice()
		if seats[d.seatIndex(role)].State != assistantwire.RolePipelineSeatStatePending {
			for _, cand := range []string{"r", "q"} {
				if seats[d.seatIndex(cand)].State == assistantwire.RolePipelineSeatStatePending {
					role = cand
					break
				}
			}
		}
		d.seatStart(role)
	case "seatPass":
		d.seatPass(formalTraceRandomOutstandingRole(t, p, rnd))
	case "seatChanges":
		d.seatChanges(formalTraceRandomOutstandingRole(t, p, rnd))
	case "seatFail":
		d.seatFail(formalTraceRandomOutstandingRole(t, p, rnd))
	case "seatBlocked":
		d.seatBlocked(formalTraceRandomOutstandingRole(t, p, rnd))
	case "settle":
		d.settle()
	case "resume":
		d.resume()
	case "resumeRefused":
		d.resumeRefused()
	case "complete":
		d.complete()
	case "closeTask":
		d.closeTask(verdictChoice())
	case "taskRework":
		d.taskRework()
	case "taskReworkRefused":
		d.taskReworkRefused()
	case "quiesce":
		d.quiesce()
	}
}

func formalTraceRandomOutstandingRole(t *testing.T, p *assistantwire.RolePipeline, rnd *rand.Rand) string {
	t.Helper()
	var roles []string
	for i, role := range []string{"r", "q"} {
		state := p.Stages[1].VerifySeats[i].State
		if state == assistantwire.RolePipelineSeatStatePending || state == assistantwire.RolePipelineSeatStateRunning {
			roles = append(roles, role)
		}
	}
	if len(roles) == 0 {
		t.Fatalf("no outstanding seat in %+v", p.Stages[1].VerifySeats)
	}
	return roles[rnd.Intn(len(roles))]
}

// TestFormalTraceSeededExploration runs bounded deterministic seeded walks over
// the real API in memory. The same driver helpers assert every modeled invariant
// after each step and accumulate action/milestone coverage together with the
// targeted scenarios.
func TestFormalTraceSeededExploration(t *testing.T) {
	cov := newFormalTraceCoverage()
	formalTraceRunTargeted(t, cov, false)
	formalTraceRunSeeded(t, cov, false)
	formalTraceAssertCoverage(t, cov)
}

func formalTraceAssertCoverage(t *testing.T, cov *formalTraceCoverage) {
	t.Helper()
	for _, action := range formalTraceModeledActions {
		if cov.actions[action] == 0 {
			t.Fatalf("modeled action %q was never exercised by the real rolepipeline code", action)
		}
	}
	requiredMilestones := []string{
		"state:running", "state:rework", "state:pending_review", "state:completed",
		"state:needs_user", "state:cancelled",
		"seat_r:pending", "seat_r:running", "seat_r:passed", "seat_r:changes", "seat_r:failed",
		"seat_q:pending", "seat_q:running", "seat_q:passed", "seat_q:changes", "seat_q:failed",
		"delivery:none", "delivery:running", "delivery:rework",
		"produced:none", "produced:a", "locked:none", "locked:a",
		"claim_open:0", "claim_open:1", "sealed:false", "sealed:true",
		"closed:none", "closed:set",
	}
	for _, milestone := range requiredMilestones {
		if !cov.milestones[milestone] {
			t.Fatalf("modeled state milestone %q was never reached by the real rolepipeline code", milestone)
		}
	}
}

// TestFormalTraceReproCompletedCancelledAbsorption guards terminal absorption
// for a completed pipeline against the cancelled task_review verdict.
//
// CloseForTask, Decide, ClaimDelivery and PrepareResume treat a completed
// pipeline as terminal: CloseForTask returns false, Decide and PrepareResume
// return ErrInvalid, and ClaimDelivery returns ErrConflict. This test began as
// a repro pin when SyncTaskReviewWithRequest's "cancelled" arm bypassed
// CloseForTask and overwrote a completed pipeline to cancelled; production now
// routes that arm through CloseForTask, so the test asserts that the cancelled
// verdict leaves the completed document, its closed reason and EffectiveState
// unchanged. PlanTaskReview must likewise plan no transition, while a
// supervisor rework still reopens the completed pipeline as before.
func TestFormalTraceReproCompletedCancelledAbsorption(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	p := formalTraceInitialPipeline(t, now)
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{
		StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: formalTraceHead,
	}, now); err != nil {
		t.Fatalf("stage 0 pass: %v", err)
	}
	for _, role := range []assistantwire.CollaborationRoleSlug{formalTraceRoleR, formalTraceRoleQ} {
		if _, err := Decide(p, assistantwire.RolePipelineReceipt{
			StageIndex: 1, Kind: assistantwire.RoleReceiptDone, SeatRole: role,
			Head: formalTraceHead, Verdict: assistantwire.RoleVerdictPass, Summary: "ok",
		}, now); err != nil {
			t.Fatalf("seat %s pass: %v", role, err)
		}
	}
	if res := SyncTaskReviewDetailed(p, "accepted", "", now); !res.Changed || p.State != assistantwire.RolePipelineCompleted {
		t.Fatalf("acceptance did not complete pipeline: %+v state=%s", res, p.State)
	}
	if CloseForTask(p, assistantwire.RolePipelineClosedTaskClosed, now) {
		t.Fatal("CloseForTask mutated a completed pipeline")
	}
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{
		StageIndex: p.Current, Kind: assistantwire.RoleReceiptDone, Head: formalTraceHead, Verdict: assistantwire.RoleVerdictPass,
	}, now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Decide on completed pipeline: err=%v, want ErrInvalid", err)
	}
	if _, err := PrepareResume(p, now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("PrepareResume on completed pipeline: err=%v, want ErrInvalid", err)
	}
	if got := EffectiveState(p, TaskFacts{}, ""); got != assistantwire.RolePipelineEffectiveStateCompleted {
		t.Fatalf("completed effective state = %s, want completed", got)
	}
	// Terminal absorption: the cancelled verdict must leave a completed pipeline unchanged.
	before := Clone(p)
	res := SyncTaskReviewDetailed(p, "cancelled", "", now)
	if res.Changed || res.Dispatch || res.Rerouted || res.ReadOnlyBlocked || res.BudgetExhausted {
		t.Fatalf("completed pipeline changed on cancelled review: res=%+v", res)
	}
	if !reflect.DeepEqual(Clone(p), before) {
		t.Fatalf("cancelled review mutated completed pipeline: before=%+v after=%+v", before, p)
	}
	if p.State != assistantwire.RolePipelineCompleted || p.ClosedReason != "" || !p.ClosedAt.IsZero() {
		t.Fatalf("completed pipeline terminal fields changed: state=%s reason=%q closed_at=%v",
			p.State, p.ClosedReason, p.ClosedAt)
	}
	if got := EffectiveState(p, TaskFacts{}, ""); got != assistantwire.RolePipelineEffectiveStateCompleted {
		t.Fatalf("completed effective state after cancelled review = %s, want completed", got)
	}
	plan := PlanTaskReview(p, "cancelled", "", nil, "", now)
	if plan.Refusal != "" || plan.Next != nil || plan.Sync.Changed || plan.Sync.Dispatch ||
		plan.Sync.Rerouted || plan.Expected != 0 {
		t.Fatalf("PlanTaskReview(cancelled) on completed = %+v", plan)
	}
	if !reflect.DeepEqual(Clone(p), before) {
		t.Fatalf("PlanTaskReview(cancelled) mutated completed pipeline: before=%+v after=%+v", before, p)
	}
	// Supervisor rework reopening a completed pipeline remains allowed.
	rework := Clone(p)
	res = SyncTaskReviewDetailed(rework, "rework", "send it back", now)
	if !res.Changed || !res.Dispatch || !res.Rerouted || rework.State != assistantwire.RolePipelineStateRework ||
		rework.Current != 0 || rework.ReworkRounds != 1 {
		t.Fatalf("rework on completed pipeline = res=%+v state=%s current=%d rounds=%d",
			res, rework.State, rework.Current, rework.ReworkRounds)
	}
}
