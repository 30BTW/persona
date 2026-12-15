package lark

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBotModelsListsAndReplacesRemovedExternalModel(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub()
	s := newTestService(t, f)
	s.ch().main = "main"
	s.chat().setBotCurrent(botTarget{Kind: targetMain})

	extLauncher := proto.ExternalLauncherName("sample-adapter", "sample-target")
	saved := proto.ModelPick{Launcher: extLauncher, Model: "vendor/model-one", Effort: "high"}
	available := []proto.AgentModel{{ID: "vendor/model-two", Name: "Second model"}}
	var pickCalls int
	var pickErr error
	var mainErr error

	s.ch().mainModel = func(_ context.Context, machine, main string, _ i18n.Lang) (string, string, string, error) {
		if machine != "server" || main != "main" {
			t.Fatalf("unexpected MainModel target %s/%s", machine, main)
		}
		if mainErr != nil {
			return "", "", "", mainErr
		}
		return saved.Launcher, saved.Model, saved.Effort, nil
	}
	s.ch().launcherModels = func(_ context.Context, machine, launcher string) (proto.LauncherModels, error) {
		if machine != "server" || launcher != extLauncher {
			t.Fatalf("unexpected LauncherModels call %s/%s", machine, launcher)
		}
		return proto.LauncherModels{Agent: "claude", Models: available}, nil
	}
	s.ch().pickModel = func(_ context.Context, main, machine string, pick proto.ModelPick, _ i18n.Lang) error {
		pickCalls++
		if main != "main" || machine != "server" {
			t.Fatalf("unexpected PickModel target %s/%s", machine, main)
		}
		if pickErr != nil {
			return pickErr
		}
		saved = pick
		return nil
	}

	var notes []string
	f.answerApp(AppFeishu, FeishuText, func(raw json.RawMessage) (any, error) {
		var p struct{ Text string }
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		notes = append(notes, p.Text)
		return map[string]any{}, nil
	})
	run := func(cmd string) string {
		t.Helper()
		before := len(notes)
		handled, rest := s.chat().botCommand(ctx, FeishuFeatures{Main: true}, "om_model", cmd, "", "")
		if !handled || rest != "" || len(notes) != before+1 {
			t.Fatalf("botCommand(%q): handled=%v rest=%q notes=%d", cmd, handled, rest, len(notes)-before)
		}
		return notes[len(notes)-1]
	}

	// /modellist shows available replacements without writing.
	got := run("/modellist")
	if !strings.Contains(got, extLauncher) || !strings.Contains(got, "vendor/model-one") || !strings.Contains(got, "• vendor/model-two") {
		t.Fatalf("/modellist note = %q", got)
	}
	if pickCalls != 0 || saved.Model != "vendor/model-one" {
		t.Fatalf("/modellist mutated selection: pickCalls=%d saved=%+v", pickCalls, saved)
	}

	// Unknown model is rejected before PickModel and preserves saved selection.
	got = run("/modelchange vendor/absent")
	if !strings.Contains(got, "vendor/absent") {
		t.Fatalf("/modelchange unknown note = %q", got)
	}
	if pickCalls != 0 || saved.Model != "vendor/model-one" {
		t.Fatalf("unknown /modelchange mutated selection: pickCalls=%d saved=%+v", pickCalls, saved)
	}

	// PickModel error preserves saved selection.
	pickErr = errors.New("catalog changed")
	got = run("/modelchange vendor/model-two")
	if !strings.Contains(got, "catalog changed") || saved.Model != "vendor/model-one" {
		t.Fatalf("failed PickModel: note=%q saved=%+v", got, saved)
	}

	// Valid replacement saves on the same connection and keeps effort.
	pickErr = nil
	got = run("/modelchange vendor/model-two")
	if !strings.Contains(got, "vendor/model-two") {
		t.Fatalf("successful /modelchange note = %q", got)
	}
	if saved.Launcher != extLauncher || saved.Model != "vendor/model-two" || saved.Effort != "high" {
		t.Fatalf("saved pick after replacement = %+v", saved)
	}

	// MainModel refusal surfaces model_error without querying LauncherModels or PickModel.
	mainErr = i18n.Err("external-adapter.credentials_missing")
	beforePick := pickCalls
	s.ch().launcherModels = func(context.Context, string, string) (proto.LauncherModels, error) {
		t.Fatal("LauncherModels should not run after MainModel error")
		return proto.LauncherModels{}, nil
	}
	got = run("/modellist")
	if !strings.Contains(got, mainErr.Error()) || pickCalls != beforePick {
		t.Fatalf("MainModel error on /modellist: note=%q pickCalls=%d", got, pickCalls)
	}
	got = run("/modelchange vendor/model-two")
	if !strings.Contains(got, mainErr.Error()) || pickCalls != beforePick {
		t.Fatalf("MainModel error on /modelchange: note=%q pickCalls=%d", got, pickCalls)
	}
}

func TestModelChangeRememberedCustom(t *testing.T) {
	f := newFakeHub()
	s := newTestService(t, f)
	s.ch().main = "main"
	s.chat().setBotCurrent(botTarget{Kind: targetMain})
	const id = "vendor/sample-custom"
	s.ch().launcherModels = func(context.Context, string, string) (proto.LauncherModels, error) {
		return proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{{ID: id, Custom: true}}}, nil
	}
	var saved proto.ModelPick
	s.ch().pickModel = func(_ context.Context, _, _ string, pick proto.ModelPick, _ i18n.Lang) error {
		saved = pick
		return nil
	}
	var note struct{ Text string }
	f.answerApp(AppFeishu, FeishuText, func(raw json.RawMessage) (any, error) {
		return map[string]any{}, json.Unmarshal(raw, &note)
	})
	run := func(cmd string) {
		t.Helper()
		if handled, rest := s.chat().botCommand(t.Context(), FeishuFeatures{Main: true}, "om_model", cmd, "", ""); !handled || rest != "" {
			t.Fatalf("command %q not handled", cmd)
		}
	}
	run("/modellist")
	if !strings.Contains(note.Text, "• "+id) || saved.Model != "" {
		t.Fatalf("list = %q, saved = %+v", note.Text, saved)
	}
	run("/modelchange " + id)
	if saved.Model != id || saved.Launcher != "claude" {
		t.Fatalf("selection = %+v, note = %q", saved, note.Text)
	}
}
