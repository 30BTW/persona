package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

const assistantDir = "/home/me/.persona/assistant"

// instructionsFleet is a hub with several computers, the assistant's own named "server": the sessions each lists, and
// the computers whose assistant.prepare went through since the last take.
type instructionsFleet struct {
	extStubHub
	mu       sync.Mutex
	order    []string
	sessions map[string][]proto.Session
	offline  map[string]bool
	prepare  func(ctx context.Context, machine string) error // before a node answers (nil: it takes everything)
	wrote    []string
	onChange func() // the hub's fleet.devices_changed after an offline/online change
}

func (f *instructionsFleet) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Locale: "en", Assistant: assistantwire.Placement{MachineID: "server"}}, nil
}

func (f *instructionsFleet) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (f *instructionsFleet) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistant.DeviceDevicesList:
		f.mu.Lock()
		defer f.mu.Unlock()
		var list []assistant.Device
		for _, id := range f.order {
			list = append(list, assistant.Device{ID: id, Name: id, Home: "/home/me", Online: !f.offline[id], Reachable: !f.offline[id]})
		}
		return json.Marshal(map[string]any{"devices": list, "complete": true})
	case assistant.DeviceAssistantPrepare:
		f.mu.Lock()
		prepare := f.prepare
		f.mu.Unlock()
		if prepare != nil {
			if err := prepare(ctx, p.Device); err != nil {
				return nil, err
			}
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.wrote = append(f.wrote, p.Device)
		return json.Marshal(map[string]any{"cwd": assistantDir})
	}
	return json.RawMessage(`{}`), nil
}

// fleetDevices is the manager's own view of the same computers.
type fleetDevices struct {
	platformtest.FakeDevices
	*instructionsFleet
}

func (d *fleetDevices) Hello(raw json.RawMessage) { d.FakeDevices.Hello(raw) }

func (f *fleetDevices) Has(id string) bool { return slices.Contains(f.order, id) }

func (f *fleetDevices) List() []devices.Summary {
	var out []devices.Summary
	for _, id := range f.order {
		d, _ := f.Summary(id)
		out = append(out, d)
	}
	return out
}

func (f *fleetDevices) Summary(id string) (devices.Summary, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return devices.Summary{ID: id, Name: id, Home: "/home/me", Online: !f.offline[id], Reachable: !f.offline[id]}, slices.Contains(f.order, id)
}

func (f *fleetDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []proto.Session
	for _, c := range f.sessions[id] {
		if keep(&c) {
			out = append(out, c)
		}
	}
	return out, slices.Contains(f.order, id)
}

func (f *instructionsFleet) set(change func()) {
	f.mu.Lock()
	change()
	f.mu.Unlock()
	if f.onChange != nil {
		f.onChange()
	}
}

// want fails unless exactly these computers were written since the last call.
func (f *instructionsFleet) want(t *testing.T, when string, machines ...string) {
	t.Helper()
	synctest.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	slices.Sort(f.wrote)
	if !slices.Equal(f.wrote, machines) {
		t.Fatalf("%s: wrote the instructions on %q, want %q", when, f.wrote, machines)
	}
	f.wrote = nil
}

// inBubble is synctest.Test without a network: the manager reads the models' reference prices a minute after it starts,
// and a name lookup inside a bubble crashes the process. A closed local port refuses that read at once.
func inBubble(t *testing.T, test func(*testing.T)) {
	t.Helper()
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	synctest.Test(t, test)
}

// runInstructionsFleet starts the manager, whose first check runs at once and the others a minute apart, inside a
// synctest bubble. No test here starts a conversation. aboutMe saves the setting as the apps do.
func runInstructionsFleet(t *testing.T, f *instructionsFleet) (aboutMe func(text string)) {
	t.Helper()
	store := &platformtest.MemStore{}
	if err := store.PutSetting(t.Context(), settings.ProfileKey, map[string]any{"machine_id": "server"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), "assistant.archived", map[string]any{
		"put-away": map[string]any{"machine_id": "archived", "at": time.Now().UTC(), "by": "user"}}); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{Hub: f, Devices: &fleetDevices{instructionsFleet: f}, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
	f.onChange = func() { s.FleetEvent(context.Background(), assistantwire.EventDevicesChanged, nil) }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return func(text string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"notes": text})
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPut, "/api/v1/assistant?manager=assistant", strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		if s.ServeHTTP(w, r); w.Code != http.StatusOK {
			t.Fatalf("saving About me: %d %s", w.Code, w.Body)
		}
	}
}

func nextRound() { time.Sleep(time.Minute) } // sleep-ok: the bubble's clock

func lead() []proto.Session { return []proto.Session{{SessionID: "lead", Cwd: assistantDir}} }

// An edit of About me reaches a conversation that stays open on a computer other than the assistant's (#41459).
func TestAboutMeReachesOpenConversationsOnOtherComputers(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		f := &instructionsFleet{order: []string{"server", "laptop"}, sessions: map[string][]proto.Session{"laptop": lead()}}
		aboutMe := runInstructionsFleet(t, f)
		f.want(t, "at the start", "laptop", "server")
		nextRound()
		f.want(t, "with nothing changed")
		aboutMe("Answer with the conclusion first.")
		nextRound()
		f.want(t, "after the edit", "laptop", "server")
		nextRound()
		f.want(t, "a round later")
	})
}

// A computer with no open conversation in the assistant's own directory is never written to.
func TestInstructionsStayOffComputersWithoutAConversation(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		deleted := proto.Session{SessionID: "gone", Cwd: assistantDir}
		deleted.SetDeleted(true)
		f := &instructionsFleet{order: []string{"server"}, sessions: map[string][]proto.Session{
			"empty":         nil,
			"coding":        {{SessionID: "c1", Cwd: "/home/me/code"}},
			"terminal":      {{SessionID: "c2", Cwd: assistantDir, PaneID: "p1"}},
			"guest":         {{SessionID: "c3", Cwd: "/home/me/.persona/guest"}},
			"health":        {{SessionID: "c4", Cwd: "/home/me/.persona/health"}},
			"track":         {{SessionID: "c5", Cwd: "/home/me/.persona/tracks/finance"}},
			"other-manager": {{SessionID: "c6", Cwd: assistantDir + "-m-0a1b2c3d"}},
			"archived":      {{SessionID: "put-away", Cwd: assistantDir}},
			"node-archived": {{SessionID: "c7", Cwd: assistantDir, Archived: true}},
			"deleted":       {deleted},
		}}
		for id := range f.sessions {
			f.order = append(f.order, id)
		}
		aboutMe := runInstructionsFleet(t, f)
		f.want(t, "at the start", "server")
		aboutMe("Keep it short.")
		nextRound()
		f.want(t, "after the edit", "server")
		f.set(func() { f.sessions["empty"] = lead() })
		nextRound()
		f.want(t, "once a conversation is open there", "empty")
	})
}

// An offline computer is skipped and caught up on the first round after it returns, whichever one it is.
func TestInstructionsCatchUpAfterOffline(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		f := &instructionsFleet{order: []string{"server", "laptop"}, sessions: map[string][]proto.Session{"laptop": lead()}}
		aboutMe := runInstructionsFleet(t, f)
		f.want(t, "at the start", "laptop", "server")
		for _, c := range []struct{ away, there string }{{"laptop", "server"}, {"server", "laptop"}} {
			f.set(func() { f.offline = map[string]bool{c.away: true} })
			aboutMe("Edited while " + c.away + " is away.")
			nextRound()
			f.want(t, c.away+" offline", c.there)
			f.set(func() { f.offline = nil })
			nextRound()
			f.want(t, c.away+" back", c.away)
		}
	})
}

// A computer that fails is tried again on the next round, and neither it nor one slow to answer holds back the others.
func TestInstructionsIsolateComputers(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		f := &instructionsFleet{order: []string{"broken", "slow", "server", "laptop"},
			sessions: map[string][]proto.Session{"broken": lead(), "slow": lead(), "laptop": lead()}}
		f.prepare = func(ctx context.Context, machine string) error {
			switch machine {
			case "broken":
				return errors.New("disk full")
			case "slow":
				<-ctx.Done() // it never answers
				return ctx.Err()
			}
			return nil
		}
		runInstructionsFleet(t, f)
		f.want(t, "while one fails and one hangs", "laptop", "server")
		f.set(func() { f.prepare = nil })
		nextRound()
		f.want(t, "once both answer", "broken", "slow")
	})
}
