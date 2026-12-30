package devices

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// scoped is one window of a model scope; a zero resets means that the source reported none.
func scoped(model string, minutes int, used float64, resets time.Time) proto.UsageWindow {
	w := uw(proto.WindowLabel(minutes), minutes, used, resets)
	w.Model = model
	if resets.IsZero() {
		w.ResetsAt = nil
	}
	return w
}

// deepCopy shares no memory with v, so a later reflect.DeepEqual also finds a change behind a pointer, in a backing array
// or in a field that JSON leaves out.
func deepCopy[T any](v T) T {
	return deepCopyValue(reflect.ValueOf(v)).Interface().(T)
}

func deepCopyValue(v reflect.Value) reflect.Value {
	out := reflect.New(v.Type()).Elem()
	out.Set(v)
	switch {
	case v.Kind() == reflect.Pointer && !v.IsNil():
		out.Set(reflect.New(v.Type().Elem()))
		out.Elem().Set(deepCopyValue(v.Elem()))
	case v.Kind() == reflect.Slice && !v.IsNil():
		out.Set(reflect.MakeSlice(v.Type(), v.Len(), v.Len()))
		for i := range v.Len() {
			out.Index(i).Set(deepCopyValue(v.Index(i)))
		}
	case v.Kind() == reflect.Map && !v.IsNil():
		out.Set(reflect.MakeMap(v.Type()))
		for _, k := range v.MapKeys() {
			out.SetMapIndex(k, deepCopyValue(v.MapIndex(k)))
		}
	case v.Kind() == reflect.Struct && v.Type() != reflect.TypeFor[time.Time]():
		for i := range v.NumField() {
			out.Field(i).Set(deepCopyValue(v.Field(i)))
		}
	}
	return out
}

// A computer that went offline keeps its last sample for days. Its untouched model scope has no reset to match, so it
// used to stay behind as a stale row of its own next to the healthy external row of the same account.
func TestAntigravityUntouchedScopeFoldsWithItsMatchedAccount(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	five, week := now.Add(2*time.Hour), now.Add(5*24*time.Hour)
	for _, tc := range []struct {
		name, localTimed, localIdle, extTimed, extIdle string
	}{
		{"untouched Claude/GPT", "Gemini Models", "Claude and GPT models", "Gemini Models", "partner"},
		{"untouched Gemini", "Claude and GPT models", "Gemini Models", "partner", "gemini"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := proto.UsageNodeAccount{
				UsageAccount: proto.UsageAccount{Provider: "agy", Name: "Antigravity", SampledAt: now.Add(-usageHubStaleAfter - 15*time.Minute),
					Windows: []proto.UsageWindow{
						scoped(tc.localTimed, 300, 11, five), scoped(tc.localTimed, 10080, 21, week),
						scoped(tc.localIdle, 300, 0, time.Time{}), scoped(tc.localIdle, 10080, 0, time.Time{}),
					}},
				AccountKey: "example-key", SourceKey: "runtime:agy", Launchers: []string{"agy", "agy-alt"},
			}
			external := gw("Gateway", "seat", "antigravity", "Gateway seat", now.Add(-time.Minute),
				scoped(tc.extTimed, 300, 14, five), scoped(tc.extTimed, 10080, 24, week),
				scoped(tc.extIdle, 300, 0, time.Time{}), scoped(tc.extIdle, 10080, 0, time.Time{}))
			external.Origin, external.Forwarded = external.Ref, &proto.ForwardedUsage{AccountLabel: "Writing"}

			manager := usageWindowsHub{gateways: func(time.Time) []proto.UsageAccount { return []proto.UsageAccount{external} }}
			cache := manager.poll(t.Context(), []usageSource{{id: "box", name: "Computer", online: true,
				ask: func(context.Context) (proto.UsageSnapshot, error) {
					return proto.UsageSnapshot{Enabled: true, Accounts: []proto.UsageNodeAccount{node}}, nil
				}}}, now)
			if len(cache) != 2 || !cache[1].Stale || !cache[1].Local {
				t.Fatalf("want the external row and a stale local row before the fold: %+v", cache)
			}
			before := deepCopy(cache)

			got := usageWindowsAnswer(cache, nil, now)["accounts"].([]proto.UsageAccount)
			if len(got) != 1 {
				t.Fatalf("the untouched scope left a stale row behind: %+v", got)
			}
			row, seat := got[0], cache[0]
			if row.ID != seat.ID || !row.Local || !slices.Equal(row.Sources, external.Sources) || !slices.Equal(row.Machines, []string{"Computer"}) ||
				!slices.Equal(row.MachineIDs, []wireids.MachineID{"box"}) ||
				!reflect.DeepEqual(row.MachineLaunchers, map[string][]string{"box": {"agy", "agy-alt"}}) {
				t.Errorf("the row should keep the external identity and name the computer: %+v", row)
			}
			if row.Stale || !row.SampledAt.Equal(seat.SampledAt) || !row.StaleAt.Equal(*seat.StaleAt) || row.Problem != "" || !row.HideStaleWindows {
				t.Errorf("the stale local sample changed the fresh row's age: %+v", row)
			}
			if !reflect.DeepEqual(row.Windows, seat.Windows) {
				t.Errorf("windows = %+v, want the fresh external readings %+v", row.Windows, seat.Windows)
			}
			if !reflect.DeepEqual(row.LocalReadings, cache[1].LocalReadings) {
				t.Errorf("four folded windows should bring the local reading along once: %+v", row.LocalReadings)
			}

			d := newTestDevices(t)
			d.usageWin.mu.Lock()
			d.usageWin.merged, d.usageWin.at = cache, time.Now().Add(time.Hour) // stays fresh however slowly the test runs
			d.usageWin.mu.Unlock()
			if rows := d.UsageAccounts(t.Context()); !reflect.DeepEqual(rows, before) {
				t.Errorf("scheduling should still read both whole rows: %+v, want %+v", rows, before)
			}
		})
	}
}

func TestAntigravityUntouchedScopeStaysSeparate(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	five, week, other := now.Add(2*time.Hour), now.Add(5*24*time.Hour), now.Add(6*24*time.Hour)
	const gemini, claude, partner, third = "Gemini Models", "Claude and GPT models", "partner", "third model"
	g5, g7 := scoped(gemini, 300, 11, five), scoped(gemini, 10080, 21, week)
	c5, c7 := scoped(claude, 300, 0, time.Time{}), scoped(claude, 10080, 0, time.Time{})
	p5, p7 := scoped(partner, 300, 0, time.Time{}), scoped(partner, 10080, 0, time.Time{})
	t7 := scoped(third, 10080, 5, other)
	node := func(origin string, wins ...proto.UsageWindow) proto.UsageAccount {
		a := local("antigravity", "Antigravity", now.Add(-time.Minute), wins...)
		a.Origin = origin
		return a
	}
	seat := func(id string, wins ...proto.UsageWindow) proto.UsageAccount {
		a := gw("Gateway", id, "antigravity", "Gateway seat", now, wins...)
		a.Origin = id
		return a
	}
	named := func(a proto.UsageAccount, name string) proto.UsageAccount {
		a.Name = name
		return a
	}
	labelled := func(a proto.UsageAccount, label string) proto.UsageAccount {
		a.AccountLabel = label
		return a
	}
	const claudeLeft = "claude/gpt/300 claude/gpt/10080"
	runAntigravityFolds(t, now, []antigravityFold{
		{"external row has no such scope", []proto.UsageAccount{node("a", g5, g7, c5, c7), seat("x", g5, g7)},
			map[string]string{"a": claudeLeft}},
		{"another external row has the scope", []proto.UsageAccount{node("a", g5, g7, c5, c7), seat("x", g5, g7), seat("y", p5, p7)},
			map[string]string{"a": claudeLeft}},
		{"local scope is used", []proto.UsageAccount{node("a", g5, g7, c5, scoped(claude, 10080, 1, time.Time{})), seat("x", g5, g7, p5, p7)},
			map[string]string{"a": claudeLeft}},
		{"local scope counts down", []proto.UsageAccount{node("a", g5, g7, c5, scoped(claude, 10080, 0, other)), seat("x", g5, g7, p5, p7)},
			map[string]string{"a": claudeLeft}},
		{"external scope is used", []proto.UsageAccount{node("a", g5, g7, c5, c7), seat("x", g5, g7, p5, scoped(partner, 10080, 1, time.Time{}))},
			map[string]string{"a": claudeLeft}},
		{"external scope counts down", []proto.UsageAccount{node("a", g5, g7, c5, c7), seat("x", g5, g7, p5, scoped(partner, 10080, 0, other))},
			map[string]string{"a": claudeLeft}},
		{"external scope has a length twice", []proto.UsageAccount{node("a", g5, g7, c5, c7), seat("x", g5, g7, p5, p7, p7)},
			map[string]string{"a": claudeLeft}},
		{"local scope has a length twice", []proto.UsageAccount{node("a", g5, g7, c5, c5), seat("x", g5, g7, p5, p7)},
			map[string]string{"a": "claude/gpt/300 claude/gpt/300"}},
		{"external scope lacks a length", []proto.UsageAccount{node("a", g5, g7, c5, c7), seat("x", g5, g7, p5)},
			map[string]string{"a": claudeLeft}},
		{"scope is unknown", []proto.UsageAccount{node("a", g5, g7, scoped("", 300, 0, time.Time{})), seat("x", g5, g7, scoped("", 300, 0, time.Time{}))},
			map[string]string{"a": "/300"}},
		{"accounts have different names", []proto.UsageAccount{named(node("a", g5, g7, c5, c7), "alice@example.com"), named(seat("x", g5, g7, p5, p7), "bob@example.com")},
			map[string]string{"a": "gemini/300 gemini/10080 " + claudeLeft}},
		{"accounts have different labels", []proto.UsageAccount{labelled(node("a", g5, g7, c5, c7), "alice@example.com"), labelled(seat("x", g5, g7, p5, p7), "bob@example.com")},
			map[string]string{"a": "gemini/300 gemini/10080 " + claudeLeft}},
		{"another timed window of the matched scope disagrees",
			[]proto.UsageAccount{node("a", g5, g7, c5, c7), seat("x", scoped(gemini, 300, 11, five.Add(time.Minute)), g7, p5, p7)},
			map[string]string{"a": "gemini/300 " + claudeLeft}},
		{"external row mixes two resets in the matched slot",
			[]proto.UsageAccount{node("a", g7, c5, c7), seat("x", g7, scoped(gemini, 10080, 40, other), p5, p7)},
			map[string]string{"a": claudeLeft}},
		{"another timed scope matches a different external row",
			[]proto.UsageAccount{node("a", g5, g7, c5, c7, t7), seat("x", g5, g7, p5, p7), seat("y", t7)},
			map[string]string{"a": claudeLeft}},
		{"another timed scope matches two external rows",
			[]proto.UsageAccount{node("a", g5, g7, c5, c7, t7), seat("x", g5, g7, p5, p7, t7), seat("y", t7)},
			map[string]string{"a": claudeLeft + " third model/10080"}},
		{"two local accounts share the external row's reset",
			[]proto.UsageAccount{named(node("a", g5, g7, c5, c7), "alice"), named(node("b", g5, g7, c5, c7), "bob"), seat("x", g5, g7, p5, p7)},
			map[string]string{"a": "gemini/300 gemini/10080 " + claudeLeft, "b": "gemini/300 gemini/10080 " + claudeLeft}},
		{"two local accounts match different scopes of the external row",
			[]proto.UsageAccount{node("a", g5, g7, c5, c7), node("b", t7, c5, c7), seat("x", g5, g7, p5, p7, t7)},
			map[string]string{"a": claudeLeft, "b": claudeLeft}},
		{"another local account does not match", []proto.UsageAccount{node("a", g5, g7, c5, c7), node("b", scoped(gemini, 10080, 3, other), c5, c7), seat("x", g5, g7, p5, p7)},
			map[string]string{"b": "gemini/10080 " + claudeLeft}},
	})
}

// What else a row carries does not hold back a scope that has its match, and is not taken along with it.
func TestAntigravityUntouchedScopeFoldsNextToOtherWindows(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	five, week := now.Add(2*time.Hour), now.Add(5*24*time.Hour)
	g5, g7 := scoped("Gemini Models", 300, 11, five), scoped("Gemini Models", 10080, 21, week)
	c5, c7 := scoped("Claude and GPT models", 300, 0, time.Time{}), scoped("Claude and GPT models", 10080, 0, time.Time{})
	p5, p7 := scoped("partner", 300, 0, time.Time{}), scoped("partner", 10080, 0, time.Time{})
	node := local("antigravity", "Antigravity", now.Add(-time.Minute))
	seat := gw("Gateway", "x", "antigravity", "Gateway seat", now, g5, g7, p5, p7)
	node.Origin, seat.Origin = "a", "x"
	with := func(a proto.UsageAccount, wins ...proto.UsageWindow) proto.UsageAccount {
		a.Windows = wins
		return a
	}
	runAntigravityFolds(t, now, []antigravityFold{
		{"matched scope has an idle window that the external row counts down",
			[]proto.UsageAccount{with(node, scoped("Gemini Models", 300, 0, time.Time{}), g7, c5, c7), seat}, map[string]string{"a": "gemini/300"}},
		{"external scope has one more untouched length", []proto.UsageAccount{with(node, g5, g7, c5), seat}, map[string]string{}},
		{"matched scope has a window that ran out since the poll",
			[]proto.UsageAccount{with(node, scoped("Gemini Models", 300, 60, now.Add(-time.Minute)), g7, c5, c7), seat}, map[string]string{"a": "gemini/300"}},
	})
}

type antigravityFold struct {
	name string
	in   []proto.UsageAccount
	want map[string]string // the windows left on each local row, by Origin; a row that folded away is not listed
}

// runAntigravityFolds checks each fold in both orders of its rows. The external rows here hold the newer readings, so all
// of them must come out with the windows they went in with.
func runAntigravityFolds(t *testing.T, now time.Time, folds []antigravityFold) {
	t.Helper()
	for _, tc := range folds {
		t.Run(tc.name, func(t *testing.T) {
			external := map[string][]proto.UsageWindow{}
			for _, a := range tc.in {
				if len(a.Sources) > 0 {
					external[a.Origin] = a.Windows
				}
			}
			for _, order := range []string{"as listed", "reversed"} {
				in := slices.Clone(tc.in)
				if order == "reversed" {
					slices.Reverse(in)
				}
				before := deepCopy(in)
				left, shown := map[string]string{}, map[string][]proto.UsageWindow{}
				for _, a := range DisplayUsageAccounts(in, now) {
					if len(a.Sources) > 0 {
						shown[a.Origin] = a.Windows
						continue
					}
					var windows []string
					for _, w := range a.Windows {
						windows = append(windows, fmt.Sprintf("%s/%d", a.AntigravityQuotaScope(w), w.WindowMinutes))
					}
					left[a.Origin] = strings.Join(windows, " ")
				}
				if !reflect.DeepEqual(left, tc.want) {
					t.Errorf("%s: local windows left = %v, want %v", order, left, tc.want)
				}
				if !reflect.DeepEqual(shown, external) {
					t.Errorf("%s: external rows = %+v, want %+v", order, shown, external)
				}
				if !reflect.DeepEqual(in, before) {
					t.Errorf("%s: display changed its input: %+v, want %+v", order, in, before)
				}
			}
		})
	}
}

// The local row is the better reading here, and its 5-hour window ran out before the merge.
func TestAntigravityUntouchedScopeFoldsIntoAFailedSource(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	week := now.Add(5 * 24 * time.Hour)
	node := local("agy", "Antigravity", now.Add(-time.Minute),
		scoped("Gemini Models", 300, 60, now.Add(-time.Second)), scoped("Gemini Models", 10080, 25, week),
		scoped("Claude and GPT models", 300, 0, time.Time{}), scoped("Claude and GPT models", 10080, 0, time.Time{}))
	node.Origin = "box/0"
	external := gw("Gateway", "seat", "antigravity", "Gateway seat", now.Add(-time.Hour),
		scoped("Gemini Models", 10080, 21, week), scoped("partner", 300, 0, time.Time{}), scoped("partner", 10080, 0, time.Time{}))
	external.Stale, external.Problem = true, "unreachable"
	cache := mergeUsageAccounts([]proto.UsageAccount{node, external}, now)
	before := deepCopy(cache)
	got := DisplayUsageAccounts(cache, now)
	if len(got) != 1 || !got[0].Local || got[0].Stale || got[0].Problem != "" || !got[0].SampledAt.Equal(node.SampledAt) ||
		len(got[0].Windows) != 3 || mostUsed(got[0]) != 25 {
		t.Fatalf("want one row with the fresh local reading: %+v", got)
	}
	if !reflect.DeepEqual(cache, before) {
		t.Errorf("display changed the poll cache: %+v, want %+v", cache, before)
	}
}

// A computer's collector named its account, which the public answer never says. It still tells that account from the one
// an external row names, so the answer and the details show the same rows.
func TestAntigravityCollectorEmailKeepsAccountsApart(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	const alice, bob = "alice@example.com", "bob@example.com"
	windows := []proto.UsageWindow{scoped("Gemini Models", 10080, 20, now.Add(5*24*time.Hour)), scoped("Claude and GPT models", 10080, 0, time.Time{})}
	node := local("agy", "Antigravity", now, windows...)
	node.Origin, node.Details = "box/0", &proto.UsageAccountDetails{Email: alice}
	seat := func(name, forwarded string) proto.UsageAccount {
		a := gw("Gateway", "seat", "antigravity", name, now, windows...)
		if forwarded != "" {
			a.Forwarded = &proto.ForwardedUsage{AccountLabel: forwarded}
		}
		return a
	}
	for _, tc := range []struct {
		name     string
		external proto.UsageAccount
		rows     int
	}{
		{"gateway names no account", seat("Gateway seat", ""), 1},
		{"gateway names the same account", seat(alice, ""), 1},
		{"gateway names another account", seat(bob, ""), 2},
		{"another hub labels the same account", seat("Gateway seat", alice), 1},
		{"another hub labels another account", seat("Gateway seat", bob), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := mergeUsageAccounts([]proto.UsageAccount{node, tc.external}, now)
			namesAlice := tc.external.Name == alice || tc.external.Forwarded != nil && tc.external.Forwarded.AccountLabel == alice
			for view, in := range map[string][]proto.UsageAccount{"public": cache, "details": usageAccountDetails(cache)} {
				answer := usageWindowsAnswer(in, nil, now)
				if got := answer["accounts"].([]proto.UsageAccount); len(got) != tc.rows {
					t.Errorf("%s: want %d rows: %+v", view, tc.rows, got)
				}
				wire, err := json.Marshal(answer)
				if err != nil {
					t.Fatal(err)
				}
				if view == "public" && !namesAlice && strings.Contains(string(wire), alice) {
					t.Errorf("the public answer names the collector's email: %s", wire)
				}
			}
		})
	}
}

// A label another hub shows does not hide the email in the row's name, which stays there while the plan is unknown.
func TestAntigravityForwardedLabelDoesNotHideTheName(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	window := scoped("Gemini Models", 10080, 20, now.Add(5*24*time.Hour))
	node := local("agy", "Antigravity", now, window)
	node.Origin, node.AccountLabel = "box/0", "alice@example.com"
	for _, tc := range []struct {
		name, plan, label string
		rows              int
	}{
		{"bob@example.com", "", "Writing", 2},
		{"bob@example.com", "Google AI Pro", "Writing", 2},
		{"bob@example.com", "", "", 2},
		{"Writing", "", "bob@example.com", 2},
		{"alice@example.com", "", "Writing", 1},
		{"alice@example.com", "Google AI Pro", "Writing", 1},
	} {
		seat := gw("Gateway", "seat", "antigravity", tc.name, now, window)
		seat.Plan, seat.Forwarded = tc.plan, &proto.ForwardedUsage{AccountLabel: tc.label}
		cache := mergeUsageAccounts([]proto.UsageAccount{node, seat}, now)
		if got := DisplayUsageAccounts(cache, now); len(got) != tc.rows {
			t.Errorf("name %q, plan %q, label %q: want %d rows: %+v", tc.name, tc.plan, tc.label, tc.rows, got)
		}
	}
}

// One hub reads another hub's usage answer as a generic source. Two accounts whose quotas reset in the same second must
// not become one row, or the computer's own account disappears.
func TestAntigravityForwardedAccounts(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	week := now.Add(5 * 24 * time.Hour)
	sample := func(key, label string, used float64, resets time.Time) proto.UsageNodeAccount {
		return proto.UsageNodeAccount{AccountKey: key, SourceKey: "runtime:agy", UsageAccount: proto.UsageAccount{
			Provider: "agy", Name: "Google AI Pro", Plan: "Google AI Pro", AccountLabel: label, SampledAt: now.Add(-time.Minute),
			Windows: []proto.UsageWindow{scoped("Gemini Models", 10080, used, resets),
				scoped("Claude and GPT models", 300, 0, time.Time{}), scoped("Claude and GPT models", 10080, 0, time.Time{})}}}
	}
	collected := func(a proto.UsageNodeAccount, email string) proto.UsageNodeAccount {
		a.Details = &proto.UsageAccountDetails{Email: email}
		return a
	}
	titled := func(a proto.UsageNodeAccount, name string) proto.UsageNodeAccount { // an older title: the email, no plan
		a.Name, a.Plan = name, ""
		return a
	}
	const alice, bob = "alice@example.com", "bob@example.com"
	for _, tc := range []struct {
		name        string
		here, there proto.UsageNodeAccount
		pooled      string                    // the other hub also reads its account from a gateway, under this name
		edit        func(*proto.UsageAccount) // changes the other hub's answer
		sources     string                    // the "sources" JSON added to the other hub's row, which has none
		separate    bool
	}{
		{name: "same account", here: sample("key-a", alice, 20, week), there: sample("key-a", alice, 20, week)},
		{name: "same account without a label", here: sample("key-a", "", 20, week), there: sample("key-a", "", 20, week)},
		{name: "same account, label known here only", here: sample("key-a", alice, 20, week), there: sample("key-a", "", 20, week)},
		{name: "same account, older computer without a key there", here: sample("key-a", alice, 20, week), there: sample("", alice, 20, week)},
		{name: "same account, older computer without a key here", here: sample("", alice, 20, week), there: sample("key-a", "", 20, week)},
		{name: "same account, email from a collector there", here: sample("key-a", alice, 20, week), there: collected(sample("key-a", "", 20, week), alice)},
		{name: "same account, email from a collector here", here: collected(sample("key-a", "", 20, week), alice), there: sample("", alice, 20, week)},
		{name: "same account, emails from collectors on both", here: collected(sample("key-a", "", 20, week), alice), there: collected(sample("key-a", "", 20, week), alice)},
		{name: "same account, folded into a gateway row there", here: sample("key-a", alice, 20, week), there: sample("key-a", alice, 20, week), pooled: "Pool seat"},
		{name: "name there, key only here", here: sample("key-a", "", 20, week), there: sample("", alice, 20, week)},
		{name: "same account, empty sources there", here: sample("key-a", "", 20, week), there: sample("key-a", "", 20, week), sources: `[]`},
		{name: "same account, null sources there", here: sample("key-a", "", 20, week), there: sample("key-a", "", 20, week), sources: `null`},
		{name: "same account, sources there", here: sample("key-a", "", 20, week), there: sample("key-a", "", 20, week), sources: `["Pool"]`},
		{name: "different keys, sources there", here: sample("key-a", "", 20, week), there: sample("key-b", "", 20, week), sources: `["Pool"]`}, // the ID may be the pool's
		{name: "same account, email as the title and another label there", here: sample("key-a", alice, 20, week), there: titled(sample("key-a", "Writing", 20, week), alice)},
		{name: "same account, email as the title and another label on an older computer there", here: sample("key-a", alice, 20, week), there: titled(sample("", "Writing", 20, week), alice)},
		{name: "ordinary gateway with IDs of its own", here: sample("key-a", alice, 20, week), there: sample("key-a", "", 20, week),
			edit: func(a *proto.UsageAccount) { a.ID = "seat-1" }},
		{name: "ordinary gateway that names no computer", here: sample("key-a", alice, 20, week), there: sample("key-b", "", 20, week),
			edit: func(a *proto.UsageAccount) { a.Local = false }},

		{name: "different labels", here: sample("key-a", alice, 20, week), there: sample("key-b", bob, 20, week), separate: true},
		{name: "different labels, no key here", here: sample("", alice, 20, week), there: sample("key-b", bob, 20, week), separate: true},
		{name: "different keys without labels", here: sample("key-a", "", 20, week), there: sample("key-b", "", 20, week), separate: true},
		{name: "different keys, empty sources there", here: sample("key-a", "", 20, week), there: sample("key-b", "", 20, week), sources: `[]`, separate: true},
		{name: "different keys, null sources there", here: sample("key-a", "", 20, week), there: sample("key-b", "", 20, week), sources: `null`, separate: true},
		{name: "different keys, unnamed source there", here: sample("key-a", "", 20, week), there: sample("key-b", "", 20, week), sources: `[""]`, separate: true},
		{name: "different email as the title and another label there", here: sample("", alice, 20, week), there: titled(sample("key-b", "Writing", 20, week), bob), separate: true},
		{name: "different email as the title and another label on an older computer there", here: sample("key-a", alice, 20, week), there: titled(sample("", "Writing", 20, week), bob), separate: true},
		{name: "different email as the title, another label and sources there", here: sample("key-a", alice, 20, week), there: titled(sample("key-b", "Writing", 20, week), bob), sources: `["Pool"]`, separate: true},
		{name: "email from a collector here, different email as the title there", here: collected(sample("key-a", "", 20, week), alice), there: titled(sample("", "Writing", 20, week), bob), separate: true},
		{name: "different keys, label known here only", here: sample("key-a", alice, 20, week), there: sample("key-b", "", 20, week), separate: true},
		{name: "different keys, label known there only", here: sample("key-a", "", 20, week), there: sample("key-b", bob, 20, week), separate: true},
		{name: "different names, folded into a gateway row there", here: sample("key-a", alice, 20, week), there: sample("key-b", bob, 20, week), pooled: bob, separate: true},
		{name: "different emails from collectors", here: collected(sample("key-a", "", 20, week), alice), there: collected(sample("key-b", "", 20, week), bob), separate: true},
		{name: "email from a collector here, older computer there", here: collected(sample("key-a", "", 20, week), alice), there: sample("", bob, 20, week), separate: true},
		{name: "email from a collector here, folded into a gateway row there", here: collected(sample("key-a", "", 20, week), alice), there: sample("key-b", bob, 20, week), pooled: bob, separate: true},
		{name: "older computer there says nothing of its account", here: sample("key-a", alice, 20, week), there: sample("", "", 20, week), separate: true},
		{name: "different accounts and resets", here: sample("key-a", alice, 20, week), there: sample("key-b", bob, 20, week.Add(time.Minute)), separate: true},
		{name: "different resets without labels", here: sample("key-a", "", 20, week), there: sample("key-b", "", 20, week.Add(time.Minute)), separate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := usageWindowsHub{byMachine: map[string]usageAnswer{"there": {at: now, accounts: []proto.UsageNodeAccount{tc.there}}}}
			if tc.pooled != "" {
				seat := gw("Relay", "seat", "antigravity", tc.pooled, now, tc.there.Windows...)
				other.gateways = func(time.Time) []proto.UsageAccount { return []proto.UsageAccount{seat} }
			}
			feed := usageWindowsAnswer(other.mergeLocked([]usageSource{{id: "there", name: "Laptop"}}, now), nil, now)
			rows := feed["accounts"].([]proto.UsageAccount)
			if len(rows) != 1 || !rows[0].Local {
				t.Fatalf("the other hub should answer one row: %+v", rows)
			}
			if tc.edit != nil {
				tc.edit(&rows[0])
			}
			body, err := json.Marshal(feed)
			if err != nil {
				t.Fatal(err)
			}
			if tc.sources != "" {
				body = bytes.Replace(body, []byte(`"local":true`), []byte(`"local":true,"sources":`+tc.sources), 1)
			}
			gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(body) }))
			defer gate.Close()
			var gateway usageGateways
			gateway.init(UsageConfig{Sources: []UsageSourceConfig{{ID: "hub", Name: "Other hub", Type: "generic", URL: gate.URL, Key: "k"}}}, func() {}, t.Logf)
			gateway.pollDue(t.Context(), now)
			manager := usageWindowsHub{gateways: gateway.accounts, byMachine: map[string]usageAnswer{"here": {at: now, accounts: []proto.UsageNodeAccount{tc.here}}}}
			cache := manager.mergeLocked([]usageSource{{id: "here", name: "Desktop"}}, now)
			if len(cache) != 2 {
				t.Fatalf("scheduling must see both rows: %+v", cache)
			}
			own := cache[slices.IndexFunc(cache, func(a proto.UsageAccount) bool { return a.Local })]
			before := deepCopy(cache)

			for view, in := range map[string][]proto.UsageAccount{"answer": cache, "details": usageAccountDetails(cache)} {
				got := usageWindowsAnswer(in, nil, now)["accounts"].([]proto.UsageAccount)
				if d := tc.here.Details; view == "answer" && d != nil && !strings.Contains(string(body), d.Email) {
					if public, err := json.Marshal(got); err != nil || strings.Contains(string(public), d.Email) {
						t.Errorf("the public answer names the collector's email: %s (%v)", public, err)
					}
				}
				if !tc.separate {
					if len(got) != 1 || !got[0].Local || !slices.Equal(got[0].Sources, []string{"Other hub"}) || !slices.Equal(got[0].Machines, []string{"Desktop"}) {
						t.Errorf("%s: want one row from both: %+v", view, got)
					}
					continue
				}
				i := slices.IndexFunc(got, func(a proto.UsageAccount) bool { return a.ID == own.ID })
				if len(got) != 2 || i < 0 || !reflect.DeepEqual(got[i].Windows, own.Windows) || got[1-i].Local {
					t.Errorf("%s: want this computer's account whole next to the other: %+v", view, got)
				}
			}
			if !reflect.DeepEqual(cache, before) {
				t.Errorf("display changed the poll cache: %+v, want %+v", cache, before)
			}
		})
	}
}

// Two computers signed in to one account are one local row by the time the display folds it, so both are named on the
// external row and neither leaves an untouched scope behind.
func TestAntigravityUntouchedScopeFoldsForTwoComputersOfOneAccount(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	five, week := now.Add(2*time.Hour), now.Add(5*24*time.Hour)
	computer := func(id, name string, age time.Duration) proto.UsageAccount {
		a := local("agy", "alice@example.com", now.Add(-age),
			scoped("Gemini Models", 300, 11, five), scoped("Gemini Models", 10080, 21, week),
			scoped("Claude and GPT models", 300, 0, time.Time{}), scoped("Claude and GPT models", 10080, 0, time.Time{}))
		a.CodexAccountKey, a.Origin = "agy-key-alice", id+"/source/runtime:agy"
		a.Machines, a.MachineIDs = []string{name}, []wireids.MachineID{wireids.MachineID(id)}
		a.LocalReadings = []proto.UsageAccount{a}
		return a
	}
	external := gw("Gateway", "seat", "antigravity", "Gateway seat", now,
		scoped("Gemini Models", 300, 12, five), scoped("Gemini Models", 10080, 22, week),
		scoped("partner", 300, 0, time.Time{}), scoped("partner", 10080, 0, time.Time{}))
	cache := mergeUsageAccounts([]proto.UsageAccount{computer("m1", "Desktop", time.Hour), computer("m2", "Laptop", time.Minute), external}, now)
	got := usageWindowsAnswer(cache, nil, now)["accounts"].([]proto.UsageAccount)
	if len(got) != 1 || !slices.Equal(got[0].Machines, []string{"Desktop", "Laptop"}) || len(got[0].LocalReadings) != 2 ||
		!reflect.DeepEqual(got[0].MachineLaunchers, map[string][]string{"m1": {"agy"}, "m2": {"agy"}}) || got[0].Stale {
		t.Fatalf("want one fresh row that names both computers once: %+v", got)
	}
}
