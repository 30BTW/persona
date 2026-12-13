package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/settingshape"
	"github.com/nwverse/persona/server/internal/testhome"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	chat      = g.Root + "/conversations/" + g.Other
	pin       = chat + "/pin"
	second    = "conv-c-0003"
	otherPin  = g.Root + "/conversations/" + second + "/pin"
	direction = g.Root + "/directions/" + g.Other
	convert   = direction + "/end-and-pin"
)

func TestMain(main *testing.M) { os.Exit(testhome.Main(func() int { return dbtest.Main(main) })) }

type node struct {
	*g.Node
	mu      sync.Mutex
	profile *w.Profile
	sidebar bool
}

func (host *node) Snapshot(_ context.Context, snapshot w.Snapshot) (w.SnapshotResult, error) {
	host.mu.Lock()
	host.profile = snapshot.Profile
	host.mu.Unlock()
	return w.SnapshotResult{}, nil
}

func (host *node) Tell(event string, payload any) error {
	if card, ok := payload.(w.FleetInteraction); ok && event == w.EventFleetInteraction && card.Interaction.ToolName == "persona_settings" {
		select {
		case host.Cards <- card.Interaction:
		default:
		}
	}
	return nil
}

func (host *node) Broadcast(_ context.Context, event w.Broadcast) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(event.Message, &fields) == nil && string(fields["type"]) == `"assistant_settings"` && fields["sidebar"] != nil {
		host.mu.Lock()
		host.sidebar = true
		host.mu.Unlock()
	}
}

func manager(store assistant.Store) (*assistant.Service, *node) {
	host := &node{Node: g.Inventory("mac", g.Main, g.Other, second, "supervisor")}
	service := assistant.New(assistant.Options{Store: func() assistant.Store { return store }, Hub: g.ObservedHub{Hub: host}, Modules: []modapi.Module{}})
	return service, host
}

func seed(t *testing.T, store assistant.Store, initial assistant.Settings) {
	t.Helper()
	initial.Main, initial.MachineID = g.Main, "mac"
	g.Put(t, store, settings.ProfileKey, initial)
}

func profile(t *testing.T, store assistant.Store) assistant.Settings {
	t.Helper()
	return g.Read[assistant.Settings](t, store, settings.ProfileKey)
}

func wantPins(t *testing.T, value assistant.Settings, ids ...string) {
	t.Helper()
	var want []w.ConversationPin
	for _, id := range ids {
		want = append(want, w.ConversationPin{ConversationID: wireids.ConversationID(id), MachineID: "mac"})
	}
	if !slices.Equal(value.PinnedConversations, want) {
		t.Fatalf("pins = %+v; want %+v", value.PinnedConversations, want)
	}
}

func view(t *testing.T, service http.Handler, role string, trusted, supported bool) assistant.Settings {
	t.Helper()
	request := httptest.NewRequest("GET", g.Root, nil)
	request.Header.Set(w.RoleHeader, role)
	request.Header.Set(w.ManagerHeader, w.AssistantID)
	if trusted {
		request.Header.Set(w.ConversationPinsHeader, "1")
	}
	response := httptest.NewRecorder()
	service.ServeHTTP(response, request)
	var result struct {
		assistant.Settings
		Supported *bool `json:"conversation_pins_supported"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &result) != nil || result.Supported == nil || *result.Supported != supported {
		t.Fatalf("profile: %d, support %v; want %v; %.350s", response.Code, result.Supported, supported, response.Body.String())
	}
	return result.Settings
}

func edit(t *testing.T, service http.Handler, method, path string, changed bool) {
	t.Helper()
	trace := new(g.Trace)
	result := trace.Do(t, service, method, path, "", 200)
	var receipt w.EndAndPinReceipt
	id := strings.Split(path, "/")[5]
	if json.Unmarshal(result.Body.Bytes(), &receipt) != nil || string(receipt.ConversationID) != id || receipt.Changed != changed || receipt.Pinned != (method == "POST") || receipt.Ended != (path == convert) {
		t.Fatalf("%s %s = %s", method, path, result.Body)
	}
	if changed {
		trace.WantEvents(t, 1, w.AssistantID)
	} else {
		trace.WantEvents(t, 0)
	}
}

func TestManagerProjectionAndSnapshotReplay(t *testing.T) {
	store := new(g.CompositeStore)
	seed(t, store, assistant.Settings{Leaders: []string{"existing"}})
	service, host := manager(store)
	wantPins(t, view(t, service, "full", true, true))
	edit(t, service, "POST", pin, true)
	host.mu.Lock()
	published, sidebar := host.profile, host.sidebar
	host.mu.Unlock()
	if published == nil || !slices.Contains(published.Keep, w.SessionRef{MachineID: "mac", SessionID: g.Other}) || sidebar {
		t.Fatalf("missing explicit Keep or invalidation included sidebar: %+v, %t", published, sidebar)
	}
	wantPins(t, view(t, service, "full", false, false), g.Other)
	stale := g.JSON(t, map[string]any{"pinned_conversations": profile(t, store).PinnedConversations, "notes": "older client"})
	full := new(g.Trace).Do(t, service, "GET", g.Root, "", 200).Body.String()
	edit(t, service, "POST", otherPin, true)
	edit(t, service, "POST", pin, false)
	wantPins(t, view(t, service, "full", true, true), second, g.Other)
	wantPins(t, view(t, service, "extension", true, false))
	for _, method := range []string{"PUT", "PATCH"} {
		new(g.Trace).Do(t, service, method, g.Root, full, 409)
		wantPins(t, profile(t, store), second, g.Other)
		for _, payload := range []string{stale, `{"pinned_conversations":[],"notes":"test"}`, `{"notes":"legacy"}`} {
			new(g.Trace).Do(t, service, method, g.Root, payload, 200)
			actual := profile(t, store)
			wantPins(t, actual, second, g.Other)
			if !slices.Equal(actual.Leaders, []string{"existing"}) {
				t.Fatal(actual.Leaders)
			}
		}
	}
	edit(t, service, "DELETE", pin, true)
	edit(t, service, "DELETE", pin, false)
	wantPins(t, profile(t, store), second)
	legacy, _ := manager(&platformtest.MemStore{})
	wantPins(t, view(t, legacy, "full", true, false))
	new(g.Trace).Do(t, legacy, "POST", pin, "", 503)
}

func TestOlderManagerPreservesUnknownPinsAndPromotionWins(t *testing.T) {
	store := new(g.Store)
	seed(t, store, assistant.Settings{ConversationOrder: []string{g.Other, second}})
	service, _ := manager(store)
	edit(t, service, "POST", pin, true)
	edit(t, service, "POST", otherPin, true)
	type oldProfile struct {
		Leaders []string `json:"leaders"`
	}
	legacy := g.Read[settingshape.Preserving[oldProfile]](t, store, settings.ProfileKey)
	g.Put(t, store, settings.ProfileKey, legacy.With(oldProfile{Leaders: []string{g.Other}}))
	wantPins(t, profile(t, store), second, g.Other)
	upgraded, _ := manager(store)
	wantPins(t, view(t, upgraded, "full", true, true), second)
	new(g.Trace).Do(t, upgraded, "PATCH", g.Root, `{"notes":"newer client"}`, 200)
	value := profile(t, store)
	wantPins(t, value, second)
	if !slices.Equal(value.ConversationOrder, []string{g.Other, second}) || !slices.Equal(value.Leaders, []string{g.Other}) {
		t.Fatal("upgrade reordered conversations or changed directions")
	}
	new(g.Trace).Do(t, upgraded, "PATCH", g.Root, `{"main":"`+second+`"}`, 200)
	wantPins(t, profile(t, store))
}

type unreadableLedger struct{ *g.Store }

func (store unreadableLedger) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == convpins.ArchiveKey {
		return false, errors.New("archive unavailable")
	}
	return store.Store.Setting(ctx, key, out)
}

func TestUnreadableEvidenceCannotPublishAnEmptyKeep(t *testing.T) {
	store := unreadableLedger{new(g.Store)}
	seed(t, store, assistant.Settings{PinnedConversations: []w.ConversationPin{{MachineID: "mac", ConversationID: g.Other}}})
	service, host := manager(store)
	new(g.Trace).Do(t, service, "GET", g.Root, "", 503)
	service.Resync(t.Context())
	host.mu.Lock()
	defer host.mu.Unlock()
	if host.profile != nil && host.profile.Keep != nil {
		t.Fatalf("published replacement Keep on error: %v", host.profile.Keep)
	}
}

func TestSelectedManagerScopesDataCapabilityAndEvents(t *testing.T) {
	const selected = "m-010203"
	store := new(g.Store)
	seed(t, store, assistant.Settings{})
	host := g.Inventory("mac", g.Main, g.Other)
	host.Rows[1].Manager = selected
	service := assistant.New(assistant.Options{ID: selected, Store: func() assistant.Store { return store }, Hub: g.ObservedHub{Hub: host}, Modules: []modapi.Module{}})
	new(g.Trace).Do(t, service, "POST", pin, "", 404)
	for _, step := range []struct{ method, path, body string }{{"POST", pin, ""}, {"GET", g.Root, ""}, {"PUT", g.Root, `{"notes":"one"}`}, {"PATCH", g.Root, `{"notes":"two"}`}} {
		trace := new(g.Trace)
		request := httptest.NewRequestWithContext(trace.Context(t.Context()), step.method, step.path, strings.NewReader(step.body))
		request.Header.Set(w.RoleHeader, "full")
		request.Header.Set(w.ManagerHeader, selected)
		request.Header.Set(w.ConversationPinsHeader, "1")
		result := httptest.NewRecorder()
		service.ServeHTTP(result, request)
		if result.Code != 200 {
			t.Fatalf("%s: %d %.150s", step.method, result.Code, result.Body.String())
		}
		if step.method == "POST" {
			trace.WantEvents(t, 1, selected)
			continue
		}
		var projection struct {
			Supported bool `json:"conversation_pins_supported"`
			assistant.Settings
		}
		if json.Unmarshal(result.Body.Bytes(), &projection) != nil || !projection.Supported {
			t.Fatalf("missing capability on %s", step.method)
		}
		wantPins(t, projection.Settings, g.Other)
	}
	other, _ := manager(&platformtest.MemStore{})
	wantPins(t, view(t, other, "full", true, false))
}

func TestDirectionTransitions(t *testing.T) {
	for _, method := range []string{"make", "start"} {
		t.Run(method, func(t *testing.T) {
			store := new(g.Store)
			seed(t, store, assistant.Settings{BackgroundSupervisor: "supervisor"})
			g.Put(t, store, "assistant.route_offers", map[string]any{g.Other: map[string]any{"machine_id": "mac", "at": time.Now().UTC()}})
			service, _ := manager(store)
			for _, id := range []string{g.Main, "supervisor"} {
				new(g.Trace).Refusal(t, service, "POST", g.Root+"/conversations/"+id+"/pin", "")
			}
			new(g.Trace).Refusal(t, service, "POST", convert, "")
			edit(t, service, "POST", pin, true)
			edit(t, service, "POST", otherPin, true)
			new(g.Trace).Do(t, service, "POST", direction+"/"+method, "", 200)
			wantPins(t, profile(t, store), second)
			new(g.Trace).Refusal(t, service, "POST", pin, "")
			edit(t, service, "POST", convert, true)
			edit(t, service, "POST", convert, false)
			after := profile(t, store)
			wantPins(t, after, g.Other, second)
			if len(after.Leaders) != 0 {
				t.Fatal(after.Leaders)
			}
			new(g.Trace).Do(t, service, "POST", direction+"/make", "", 200)
			new(g.Trace).Do(t, service, "POST", direction+"/end", `{"pin":true}`, 200)
			wantPins(t, profile(t, store), second)
		})
	}
}

func TestFullConversionAndRefusalsDoNotPublish(t *testing.T) {
	store := new(g.Store)
	initial := assistant.Settings{Leaders: []string{g.Other}}
	for index := range convpins.Limit {
		initial.PinnedConversations = append(initial.PinnedConversations, w.ConversationPin{ConversationID: wireids.ConversationID(fmt.Sprintf("pin-%d", index)), MachineID: "mac"})
	}
	seed(t, store, initial)
	service, host := manager(store)
	before := g.ReadRow(t, store, settings.ProfileKey)
	for _, path := range []string{convert, otherPin} {
		trace := new(g.Trace)
		answer := trace.Do(t, service, "POST", path, "", 409)
		trace.WantEvents(t, 0)
		if !strings.Contains(answer.Body.String(), "conversation_pin_limit") {
			t.Fatal(answer.Body)
		}
	}
	if g.ReadRow(t, store, settings.ProfileKey) != before {
		t.Fatal("capacity refusal changed the profile")
	}
	host.Rows[2].Assistant = false
	new(g.Trace).Do(t, service, "POST", otherPin, "", 404)
	host.Rows[2].Assistant = true
	host.Rows[2].Space = "work"
	new(g.Trace).Do(t, service, "POST", otherPin, "", 404)
	host.Rows[2].Space = ""
	host.Rows[2].Manager = "other"
	new(g.Trace).Do(t, service, "POST", otherPin, "", 404)
}

func TestDeleteCleanupAndRetry(t *testing.T) {
	store := new(g.Store)
	seed(t, store, assistant.Settings{})
	service, _ := manager(store)
	edit(t, service, "POST", pin, true)
	trace := new(g.Trace)
	trace.BeforeCAS = func() {
		if g.ReadRow(t, store, db.ConversationDeletionsKey).Rev == 0 {
			t.Fatal("cleanup ran before the tombstone")
		}
		g.Put(t, store, settings.ProfileKey, profile(t, store))
	}
	trace.Do(t, service, "DELETE", chat, `{"machine_id":"mac"}`, 409)
	wantPins(t, profile(t, store), g.Other)
	wantPins(t, view(t, service, "full", true, true))
	new(g.Trace).Do(t, service, "DELETE", chat, `{"machine_id":"mac"}`, 200)
	wantPins(t, profile(t, store))
	new(g.Trace).Do(t, service, "POST", pin, "", 410)
}
