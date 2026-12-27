package procdrain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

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
