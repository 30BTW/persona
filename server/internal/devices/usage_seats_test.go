package devices

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestUsageSeatStates(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	past, soon, late := now.Add(-time.Hour), now.Add(time.Hour), now.Add(5*time.Hour)
	for name, tc := range map[string]struct {
		account proto.GatewayAccount
		old     bool
		state   proto.UsageSeatState
		at      time.Time
	}{
		"schedulable":                {account: proto.GatewayAccount{Status: "active", Schedulable: true}, state: proto.UsageSeatAvailable},
		"an ended cooldown":          {account: proto.GatewayAccount{Status: "active", Schedulable: true, CooldownUntil: &past}, state: proto.UsageSeatAvailable},
		"a cooldown":                 {account: proto.GatewayAccount{Status: "cooldown", Schedulable: true, CooldownUntil: &soon}, state: proto.UsageSeatCooling, at: soon},
		"exhausted without a time":   {account: proto.GatewayAccount{Status: "exhausted"}, state: proto.UsageSeatCooling},
		"paused by hand":             {account: proto.GatewayAccount{Status: "active"}, state: proto.UsageSeatPaused},
		"quarantined":                {account: proto.GatewayAccount{Status: "quarantined"}, state: proto.UsageSeatPaused},
		"disabled":                   {account: proto.GatewayAccount{Status: "disabled", Schedulable: true}, state: proto.UsageSeatDisabled},
		"disabled in an old list":    {account: proto.GatewayAccount{Status: "disabled"}, old: true, state: proto.UsageSeatDisabled},
		"schedulable but unread now": {account: proto.GatewayAccount{Status: "active", Schedulable: true, Stale: true}, state: proto.UsageSeatUnknown},
		"cooling and unread now":     {account: proto.GatewayAccount{Status: "cooldown", CooldownUntil: &soon, Stale: true}, state: proto.UsageSeatCooling, at: soon},
		"schedulable in an old list": {account: proto.GatewayAccount{Status: "active", Schedulable: true}, old: true, state: proto.UsageSeatUnknown},
	} {
		got := usageSeat(tc.account, tc.old, now)
		if got.State != tc.state || !got.RecoversAt.Equal(tc.at) {
			t.Errorf("%s: %+v, want %s at %v", name, got, tc.state, tc.at)
		}
	}

	seat := usageSeat(proto.GatewayAccount{Schedulable: true, ModelAvailability: []proto.GatewayModelAvailability{
		{Model: "open", Selectable: "yes", State: "available", PublicModels: []string{"open-alias"}},
		{Model: "held", Selectable: "no", State: "cooldown", CooldownUntil: soon, AvailableAt: late},
		{Model: "used-up", Selectable: "no", State: "exhausted"},
		{Model: "absent", Selectable: "no", State: "unsupported", CooldownUntil: soon},
		{Model: "old", Selectable: "yes", State: "available", Stale: true},
	}}, false, now)
	want := []struct {
		state proto.UsageSeatState
		at    time.Time
	}{{state: proto.UsageSeatAvailable}, {proto.UsageSeatCooling, late}, {state: proto.UsageSeatCooling}, {state: proto.UsageSeatPaused}, {state: proto.UsageSeatUnknown}}
	for i, m := range seat.Models {
		if m.State != want[i].state || !m.RecoversAt.Equal(want[i].at) {
			t.Errorf("%v: %s at %v, want %s at %v", m.Names, m.State, m.RecoversAt, want[i].state, want[i].at)
		}
	}
	if names := seat.Models[0].Names; len(names) != 2 || names[1] != "open-alias" {
		t.Errorf("public names: %v", names)
	}
}

// The usage answer places each gateway account in its source with the gateway's own word on it, lists the seats that
// have no row, and gives away neither account ids nor the names of the seats without one.
func TestUsageAnswerPlacesGatewaySeats(t *testing.T) {
	d := newTestDevices(t)
	now := time.Now()
	cooldown := now.Add(time.Hour)
	d.usageGW.setConfig(UsageConfig{HiddenProviders: []string{"codex"}, Sources: []UsageSourceConfig{
		{ID: "src-1", Name: "Relay", Type: "relay"}, {ID: "src-2", Name: "Relay", Type: "generic"}}})
	// Rows whose windows start over at the same moment are one account, so each gets its own.
	sample := func(provider, ref string, used float64) proto.UsageAccount {
		reset := now.Add(3*time.Hour + time.Duration(used)*time.Minute)
		return proto.UsageAccount{Provider: provider, Name: ref, Ref: ref, SampledAt: now, Windows: []proto.UsageWindow{uw("5h", 300, used, reset)}}
	}
	listed := func(provider, id, status string, schedulable bool) proto.GatewayAccount {
		return proto.GatewayAccount{AccountID: id, Name: "private-" + id, Provider: provider, Status: status, Schedulable: schedulable}
	}
	resting := listed("claude", "acct-resting", "cooldown", true)
	resting.CooldownUntil = &cooldown
	d.usageGW.mu.Lock()
	d.usageGW.state["src-1"] = &gatewayState{okAt: now,
		samples: []proto.UsageAccount{sample("claude", "acct-paused", 20), sample("claude", "acct-resting", 30)},
		inventory: []proto.GatewayAccount{listed("claude", "acct-paused", "active", false), resting,
			listed("claude", "acct-unread", "active", true), listed("claude", "acct-off", "disabled", false),
			listed("codex", "acct-hidden", "active", true), listed("kiro", "acct-kiro", "active", true)}}
	d.usageGW.state["src-2"] = &gatewayState{okAt: now, samples: []proto.UsageAccount{sample("claude", "acct-feed", 40), sample("antigravity", "Pro · Gemini", 50)}}
	d.usageGW.mu.Unlock()

	w := httptest.NewRecorder()
	d.Handler(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/usage/windows", nil))
	var answer struct {
		Accounts []proto.UsageAccount    `json:"accounts"`
		Unread   []proto.UnreadUsageSeat `json:"unread_seats"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	seats := map[string]proto.UsageSeat{}
	for _, a := range answer.Accounts {
		if len(a.Seats) != 1 {
			t.Fatalf("%s: seats %+v", a.Name, a.Seats)
		}
		seats[a.Name] = a.Seats[0]
		if want := map[string]string{"antigravity": "gemini"}[a.Provider]; len(a.Windows) != 1 || a.Windows[0].ModelScope != want {
			t.Errorf("%s: windows %+v, want scope %q", a.Name, a.Windows, want)
		}
	}
	if s := seats["acct-paused"]; s.Source != proto.PublicUsageSource("src-1") || s.State != proto.UsageSeatPaused {
		t.Errorf("a paused seat with quota left: %+v", s)
	}
	if s := seats["acct-resting"]; s.State != proto.UsageSeatCooling || !s.RecoversAt.Equal(cooldown) {
		t.Errorf("a resting seat: %+v", s)
	}
	if s := seats["acct-feed"]; s.Source != proto.PublicUsageSource("src-2") || s.State != "" {
		t.Errorf("a source without a list says nothing of scheduling: %+v", s)
	}
	if len(answer.Unread) != 1 || answer.Unread[0].Provider != "claude" || answer.Unread[0].Source != proto.PublicUsageSource("src-1") || answer.Unread[0].State != proto.UsageSeatAvailable {
		t.Errorf("seats without a row: %+v", answer.Unread)
	}
	if body := w.Body.String(); strings.Contains(body, "0001-01-01") || strings.Contains(body, "acct-unread") || strings.Contains(body, "private-") || strings.Contains(body, "acct-hidden") {
		t.Errorf("the answer names an unread or hidden seat: %s", body)
	}
}

// The answer names a source by its token only, and a model by nothing but a name: neither the extension behind a source
// nor what a gateway's own configuration says gets out.
func TestUsageAnswerGivesNoPrivateNamesAway(t *testing.T) {
	d := newTestDevices(t)
	now := time.Now()
	const direct = "extension:example-usage/team_pool"
	d.usageGW.setConfig(UsageConfig{Sources: []UsageSourceConfig{{ID: "src-1", Name: "Relay", Type: "relay"}}})
	sample := func(ref string, used float64, pass bool) proto.UsageAccount {
		reset := now.Add(3*time.Hour + time.Duration(used)*time.Minute)
		return proto.UsageAccount{Provider: "claude", Name: "Seat", Ref: ref, Pass: pass, SampledAt: now, Windows: []proto.UsageWindow{uw("5h", 300, used, reset)}}
	}
	models := func(id string, public ...string) []proto.GatewayModelAvailability {
		return []proto.GatewayModelAvailability{{Model: id, PublicModels: public, Selectable: "yes", State: "available"}}
	}
	d.usageGW.mu.Lock()
	d.usageGW.direct = []UsageSourceConfig{{ID: direct, Name: "Team usage", Type: "extension", Extension: "example-usage",
		direct: &DirectUsageSource{extension: "example-usage", contribution: "team_pool", name: "Team usage"}}}
	d.usageGW.state[direct] = &gatewayState{okAt: now, samples: []proto.UsageAccount{sample("acct-direct", 10, true)}}
	d.usageGW.state["src-1"] = &gatewayState{okAt: now, samples: []proto.UsageAccount{sample("acct-1", 20, false)}, inventory: []proto.GatewayAccount{
		{AccountID: "acct-1", Provider: "claude", Status: "active", Schedulable: true, ModelAvailability: models("gateway.example.com/claude-opus-5-6", "opus", "claude-opus-5-6", direct, "me@example.com", "192.0.2.7:8080", "192.0.2.7:7", "2001:db8::7", "[2001:db8::7]:7", "gateway:8080")},
		{AccountID: "acct-2", Provider: "claude", Status: "active", Schedulable: true, ModelAvailability: models("192.0.2.7:8080", "https://gateway.example.com/claude-opus-5-6")},
	}}
	d.usageGW.mu.Unlock()

	for _, path := range []string{"/api/v1/usage/windows", "/api/v1/usage/windows/details"} {
		w := httptest.NewRecorder()
		d.Handler(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		body := w.Body.String()
		for _, private := range []string{"extension:", "example-usage", "team_pool", "src-1", "acct-", "gateway.example.com", "me@example.com", "192.0.2.7", "2001:db8", "gateway:8080"} {
			if strings.Contains(body, private) {
				t.Errorf("%s gives %q away: %s", path, private, body)
			}
		}
		var answer struct {
			Accounts []proto.UsageAccount    `json:"accounts"`
			Unread   []proto.UnreadUsageSeat `json:"unread_seats"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || len(answer.Accounts) != 2 || len(answer.Unread) != 1 {
			t.Fatalf("%s: %+v (%v)", path, answer, err)
		}
		sources := map[string][]proto.UsageSeatModel{}
		for _, a := range answer.Accounts {
			sources[a.Seats[0].Source] = a.Seats[0].Models
		}
		listed := sources[proto.PublicUsageSource("src-1")]
		if _, ok := sources[proto.PublicUsageSource(direct)]; !ok || len(listed) != 1 || !slices.Equal(listed[0].Names, []string{"claude-opus-5-6", "opus"}) {
			t.Errorf("%s: sources %+v", path, sources)
		}
		// A model without a name to send stays in the roster, or the seat would pass for one that offers every model.
		if m := answer.Unread[0].Models; len(m) != 1 || m[0].Names == nil || len(m[0].Names) != 0 {
			t.Errorf("%s: a roster of private names: %+v", path, m)
		}
	}
}

// An account a computer reads too keeps its seat, and nothing a node says of seats is taken.
func TestUsageSeatsSurviveMergingAndAreNotTakenFromNodes(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	w := uw("7d", 10080, 40, now.Add(48*time.Hour))
	mine := proto.UsageAccount{Provider: "claude", Local: true, Machines: []string{"Mac"}, SampledAt: now, Windows: []proto.UsageWindow{w}}
	theirs := func(source string) proto.UsageAccount {
		return proto.UsageAccount{Provider: "claude", Name: "Seat", Sources: []string{source}, Ref: source + ":1", SampledAt: now, Windows: []proto.UsageWindow{w},
			Seats: []proto.UsageSeat{{Source: source, State: proto.UsageSeatAvailable, Ref: source + ":1"}}}
	}
	got := mergeUsageAccounts([]proto.UsageAccount{theirs("src-2"), mine, theirs("src-1")}, now)
	if len(got) != 1 || !got[0].Local || len(got[0].Seats) != 2 || got[0].Seats[0].Source != "src-1" || got[0].Seats[1].Source != "src-2" {
		t.Fatalf("merged: %+v", got)
	}

	d := newTestDevices(t)
	mine.Seats = []proto.UsageSeat{{Source: "src-1", State: proto.UsageSeatAvailable}}
	usageMac(t, d, "seat", proto.UsageSnapshot{Enabled: true, Accounts: []proto.UsageNodeAccount{{UsageAccount: mine}}}, nil)
	for _, a := range d.usageWin.read(t.Context(), d.usageSources(), now) {
		if len(a.Seats) != 0 {
			t.Errorf("a node's word on seats was taken: %+v", a.Seats)
		}
	}
}

// A source may name an Antigravity group in the window, in its group or only in the account's name.
func TestScopedUsageWindowsNameTheirAntigravityGroup(t *testing.T) {
	w := proto.UsageWindow{Label: "7d", WindowMinutes: 10080}
	grouped, modeled := w, w
	grouped.Group, modeled.Model = "Claude and GPT models", "Gemini Models"
	in := []proto.UsageAccount{
		{Provider: "antigravity", Name: "Pro · Gemini 2", Windows: []proto.UsageWindow{w}},
		{Provider: "antigravity", Name: "Pro", Windows: []proto.UsageWindow{grouped, modeled, w}},
		{Provider: "claude", Name: "Pro · Gemini", Windows: []proto.UsageWindow{w}},
	}
	want := [][]string{{"gemini"}, {"claude/gpt", "gemini", ""}, {""}}
	for i, a := range in {
		for j, got := range scopedUsageWindows(a) {
			if got.ModelScope != want[i][j] || in[i].Windows[j].ModelScope != "" {
				t.Errorf("%s window %d: scope %q, want %q; the kept row is untouched: %q", a.Name, j, got.ModelScope, want[i][j], in[i].Windows[j].ModelScope)
			}
		}
	}
}
