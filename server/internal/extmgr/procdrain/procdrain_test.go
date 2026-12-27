package procdrain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/extension"
)

// program answers a drain with answer.
type program struct {
	asked  []extension.DrainParams
	answer func(ctx context.Context) (extension.DrainResult, bool, error)
}

func (p *program) Drain(ctx context.Context, params extension.DrainParams) (extension.DrainResult, bool, error) {
	p.asked = append(p.asked, params)
	return p.answer(ctx)
}

func ext(drains, on bool, hub ...string) *extension.Extension {
	m := &extension.Manifest{}
	if err := json.Unmarshal(fmt.Appendf(nil, `{"upgrade":{"writer_drain":%v}}`, drains), m); err != nil {
		panic(err)
	}
	return &extension.Extension{Record: extension.Record{ID: "x", Enabled: on, Granted: extension.Permissions{Hub: hub}}, Manifest: m}
}

// Only a program that says it drains is asked, and only while its extension keeps all it had.
func TestOnlyAnExtensionThatKeepsEverythingMayFinish(t *testing.T) {
	started := ext(true, true, "kb.read", "models")
	less, broken := ext(true, true, "kb.read", "models"), ext(true, true, "kb.read", "models")
	less.Record.DisabledContributions = []string{"api:x"}
	broken.Problem = "no such program"
	for name, tc := range map[string]struct {
		started, now *extension.Extension
		asked        bool
	}{
		"a restart":                     {started, ext(true, true, "kb.read", "models"), true},
		"more permissions":              {started, ext(true, true, "kb.read", "models", "kb.write"), true},
		"it does not drain":             {ext(false, true), ext(false, true), false},
		"switched off":                  {started, ext(true, false, "kb.read", "models"), false},
		"uninstalled":                   {started, nil, false},
		"a permission less":             {started, ext(true, true, "kb.read"), false},
		"a contribution less":           {started, less, false},
		"it cannot run":                 {started, broken, false},
		"what was started is not known": {nil, started, false},
	} {
		p := &program{answer: func(context.Context) (extension.DrainResult, bool, error) {
			return extension.DrainResult{Drained: true, SafeToCutover: true}, true, nil
		}}
		if why := BeforeRestart(t.Context(), p, tc.started, tc.now); why != "" || (len(p.asked) == 1) != tc.asked {
			t.Errorf("%s: asked %d times (%q), want asked %v", name, len(p.asked), why, tc.asked)
		}
		if tc.asked && (p.asked[0].Reason != RestartReason || p.asked[0].Action != extension.DrainActionDrain) {
			t.Errorf("%s: asked %+v", name, p.asked[0])
		}
	}
}

// A program that does not finish, or fails, holds a restart up for RestartWait at most.
func TestARestartWaitsNoLongerThanRestartWait(t *testing.T) {
	for name, tc := range map[string]struct {
		answer func(ctx context.Context) (extension.DrainResult, bool, error)
		took   time.Duration
		why    string
	}{
		"no answer": {func(ctx context.Context) (extension.DrainResult, bool, error) {
			<-ctx.Done()
			return extension.DrainResult{}, true, ctx.Err()
		}, RestartWait, "deadline"},
		"never done": {func(context.Context) (extension.DrainResult, bool, error) {
			return extension.DrainResult{Committing: true}, true, nil
		}, RestartWait, "deadline"},
		"it fails": {func(context.Context) (extension.DrainResult, bool, error) {
			return extension.DrainResult{}, true, errors.New("no disk")
		}, 0, "no disk"},
		"an older program": {func(context.Context) (extension.DrainResult, bool, error) {
			return extension.DrainResult{}, false, nil
		}, 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				from := time.Now()
				why := BeforeRestart(t.Context(), &program{answer: tc.answer}, ext(true, true), ext(true, true))
				if took := time.Since(from); took != tc.took || !strings.Contains(why, tc.why) || (why == "") != (tc.why == "") {
					t.Fatalf("took %v, %q; want %v, %q", took, why, tc.took, tc.why)
				}
			})
		})
	}
}

// Whatever a program was started with and whatever changed since, it may finish only when it says it drains, its
// extension is on and can run, and neither a permission nor a contribution is lost. What it gained does not matter.
func TestWhoMayFinishIsWhoLostNothing(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		some := func(label string, of []string) []string {
			return rapid.SliceOfNDistinct(rapid.SampledFrom(of), 0, len(of), rapid.ID).Draw(t, label)
		}
		drains, on, broken := rapid.Bool().Draw(t, "drains"), rapid.Bool().Draw(t, "on"), rapid.Bool().Draw(t, "broken")
		started, now := ext(drains, true), ext(drains, on)
		lost := false
		// change draws a set as it was at the start and as it is now, and notes whether something of it is gone.
		change := func(label string, of []string) (before, after []string) {
			before = some(label, of)
			gone := []string{}
			if len(before) > 0 && rapid.Bool().Draw(t, label+" lost") {
				gone = rapid.SliceOfNDistinct(rapid.SampledFrom(before), 1, len(before), rapid.ID).Draw(t, label+" gone")
			}
			lost = lost || len(gone) > 0
			after = slices.DeleteFunc(slices.Clone(before), func(v string) bool { return slices.Contains(gone, v) })
			for _, v := range some(label+" gained", of) {
				if !slices.Contains(before, v) {
					after = append(after, v)
				}
			}
			return before, after
		}
		started.Record.Granted.Hub, now.Record.Granted.Hub = change("scopes", []string{"kb.read", "models", "schedule", "notify"})
		started.Record.Granted.Network, now.Record.Granted.Network = change("hosts", []string{"a.example.com", "b.example.com"})
		contributions := []string{"api:x", "events:x", "ui:x"}
		before, after := change("contributions", contributions)
		off := func(in []string) []string {
			return slices.DeleteFunc(slices.Clone(contributions), func(v string) bool { return slices.Contains(in, v) })
		}
		started.Record.DisabledContributions, now.Record.DisabledContributions = off(before), off(after)
		if broken {
			now.Problem = "no such program"
		}
		if got, want := mayFinish(started, now), drains && on && !broken && !lost; got != want {
			t.Fatalf("mayFinish = %v, want %v", got, want)
		}
	})
}

// Whatever a program answers and however slowly, a restart waits RestartWait at most, asks it to drain once and after
// that only how far it is, and calls it finished only when it said so.
func TestADrainBeforeARestartEndsInTime(t *testing.T) {
	type reply struct {
		After              time.Duration
		Done, Fails, Knows bool
	}
	rapid.Check(t, func(rt *rapid.T) {
		replies := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) reply {
			return reply{time.Duration(rapid.IntRange(0, 8000).Draw(t, "ms")) * time.Millisecond, rapid.Bool().Draw(t, "done"),
				rapid.IntRange(0, 9).Draw(t, "fails") == 0, rapid.IntRange(0, 9).Draw(t, "knows") != 0}
		}), 1, 6).Draw(rt, "replies")
		var took time.Duration
		var why string
		var end *reply // the answer that settled it, when it came in time
		p := &program{}
		p.answer = func(ctx context.Context) (extension.DrainResult, bool, error) {
			r := replies[min(len(p.asked), len(replies))-1]
			select {
			case <-ctx.Done():
				return extension.DrainResult{}, true, ctx.Err()
			case <-time.After(r.After):
			}
			if r.Fails || r.Done || !r.Knows {
				end = &r
			}
			if r.Fails {
				return extension.DrainResult{}, true, errors.New("no disk")
			}
			return extension.DrainResult{Drained: r.Done, SafeToCutover: r.Done, Committing: !r.Done}, r.Knows, nil
		}
		synctest.Test(t, func(t *testing.T) {
			from := time.Now()
			why = BeforeRestart(t.Context(), p, ext(true, true), ext(true, true))
			took = time.Since(from)
		})
		finished := end != nil && !end.Fails && (end.Knows || len(p.asked) == 1)
		if took > RestartWait || (why == "") != finished {
			rt.Fatalf("took %v, %q; finished %v", took, why, finished)
		}
		for i, asked := range p.asked {
			if (asked.Action == extension.DrainActionDrain) != (i == 0) || i > 0 && asked.Action != extension.DrainActionStatus {
				rt.Fatalf("request %d was %q", i, asked.Action)
			}
		}
	})
}
