package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// told is what the channel's extension is answered: the first *rpc.Error of err, as a connection sends it.
func told(t *testing.T, err error) rpc.Error {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("%v is no coded answer", err)
	}
	return *re
}

// Each refusal of a visitor's start is answered as a text for the visitor, in the language they wrote in, that says
// nothing of the owner's computers, launchers or sessions; the owner's log and audit keep what it was.
func TestARefusedStartIsToldInTheVisitorsLanguage(t *testing.T) {
	const private = "studio-mac /Users/owner/work my-launcher 9e1a2b3c-4d5e-4f6a-8b9c-0d1e2f3a4b5c"
	questions := map[i18n.Lang]string{i18n.En: "How is it going?", i18n.ZhHans: "进展如何？", i18n.Ja: "進み具合はどうですか？"}
	for _, c := range []struct {
		err error
		key string
	}{
		{&rpc.Error{Code: proto.CodeNodeOutdated, Message: private}, "_outdated"},
		{refusedAs(codeVisitorUnsupported, private), "_launcher"},
		{&rpc.Error{Code: proto.CodeLauncherIncompatible, Message: private}, "_launcher"},
		{i18n.Err("assistant-start.launcher_no_substitute", i18n.Args{"launcher": "my-launcher", "machine": "studio-mac"}), "_launcher"},
		{i18n.Err("assistant-start.launcher_not_main_chat", i18n.Args{"launcher": "my-launcher", "machine": "studio-mac"}), "_launcher"},
		{i18n.Err("assistant-start.launcher_not_main_chat_instead", i18n.Args{"launcher": "my-launcher", "machine": "studio-mac", "instead": "my-chat"}), "_launcher"},
		{fmt.Errorf("pick: %w", i18n.Err("external-adapter.scope_required")), "_launcher"},
		{i18n.Err("assistant-models.err_not_launcher"), "_launcher"},
		{i18n.Err("external-adapter.purpose_unsupported"), "_launcher"},
		{i18n.Err("assistant-models.err_api_as_launcher"), "_launcher"},
		{rpc.NotSent(&rpc.Error{Code: proto.CodeLauncherOutOfScope, Message: private}), "_launcher"},
		{&rpc.Error{Code: proto.CodeLauncherOwnService, Message: private}, "_launcher"},
		{apierr.OnMachine(&rpc.Error{Code: proto.CodeLauncherKindMissing, Message: private}, "studio-mac"), "_launcher"},
		{refusedAs(ErrOwnershipUnavailable.Code, private), "_records"},
		{rpc.NotSent(ErrOwnershipUnavailable), "_records"},
		{RecordsUnavailable(errors.New(private)), "_records"},
		{refusedAs("visitor_start_unconfirmed", private), ""},
		{errors.Join(errors.New(private), refusedAs("visitor_start_unconfirmed", private)), ""},
		{fmt.Errorf("start: %w", &rpc.Error{Code: "visitor_session_mismatch", Message: private}), ""},
	} {
		for lang, question := range questions {
			h := &testHost{store: &testStore{}, startErr: c.err}
			s := &Service{}
			s.Bind(h)
			turn := basePhase1Turn()
			turn.FullSession, turn.Question = true, question
			err := s.Start(t.Context(), turn)
			answer := told(t, err)
			want := i18n.T(lang, "assistant-feishu.larkx_dm_start_refused"+c.key)
			if answer.Code != assistantwire.CodeGuestStartRefused || answer.Message != want || answer.Data != nil || strings.Contains(want, "assistant-feishu") {
				t.Errorf("%v in %s is told as %+v, want %q", c.err, lang, answer, want)
			}
			if !errors.Is(err, c.err) || !slices.ContainsFunc(h.audits, func(a string) bool { return strings.Contains(a, "failed") }) {
				t.Errorf("%v: the cause is lost to the owner: %v, audits %v", c.err, err, h.audits)
			}
		}
	}
}

// What is no refusal, and a shadow turn's refusal, is not told: the visitor is shown nothing of either.
func TestOtherFailuresAreNotTold(t *testing.T) {
	for _, c := range []struct {
		mode string
		err  error
	}{{"auto", errors.New("studio-mac went away")}, {"auto", &rpc.Error{Code: "timeout", Message: "studio-mac"}}, {"shadow", ErrNodeNeedsVisitorUpdate},
		{"auto", &rpc.Error{Code: "node_unreachable", Message: "studio-mac"}}, {"auto", rpc.ErrClosed}, {"auto", context.DeadlineExceeded},
		{"auto", &rpc.Error{Code: "bad_request", Message: "unknown effort level"}}} {
		s := &Service{}
		s.Bind(&testHost{store: &testStore{}, startErr: c.err})
		turn := basePhase1Turn()
		turn.FullSession, turn.Mode = true, c.mode
		if err := s.Start(t.Context(), turn); err != c.err {
			t.Errorf("%s %v came back as %v", c.mode, c.err, err)
		}
	}
}

// Only this package says what a visitor reads: an error that comes with the code of such an answer is a failure like any
// other, and its own text is not passed on under that code.
func TestOnlyTheVisitorsOwnTextIsAnsweredAsARefusal(t *testing.T) {
	const private = "studio-mac /Users/owner/work"
	for _, mode := range []string{"auto", "shadow"} {
		for _, full := range []bool{true, false} {
			for _, from := range []error{&rpc.Error{Code: assistantwire.CodeGuestStartRefused, Message: private},
				fmt.Errorf("start: %w", &rpc.Error{Code: assistantwire.CodeGuestStartRefused, Message: private})} {
				h := &testHost{store: &testStore{}, startErr: from}
				s := &Service{}
				s.Bind(h)
				turn := basePhase1Turn()
				turn.FullSession, turn.Mode = full, mode
				err := s.Start(t.Context(), turn)
				var re *rpc.Error
				if err == nil || errors.As(err, &re) && re.Code == assistantwire.CodeGuestStartRefused {
					t.Errorf("%s, full %v: %v came back as %v", mode, full, from, re)
				}
			}
		}
	}
}

// A bare trigger's text is larkx's, in Chinese whoever sent it, so its refusal is in the owner's language.
func TestARefusedBareTriggerIsToldInTheOwnersLanguage(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, question := range []string{"（只发了 /agent：看上面的上下文和引用的消息，判断要做什么。）", "", " "} { // i18n-ignore: larkx's empty-request text
			h := &testHost{store: &testStore{}, startErr: ErrNodeNeedsVisitorUpdate, lang: lang}
			s := &Service{}
			s.Bind(h)
			turn := basePhase1Turn()
			turn.FullSession, turn.Question = true, question
			if got, want := told(t, s.Start(t.Context(), turn)).Message, i18n.T(lang, "assistant-feishu.larkx_dm_start_refused_outdated"); got != want {
				t.Errorf("%q with the owner's language %s is told as %q, want %q", question, lang, got, want)
			}
		}
	}
}

// What KeepStart refuses is told apart: a launcher that cannot hold a visitor's session, and records that cannot be read.
func TestKeepStartsRefusalsAreToldApart(t *testing.T) {
	h := &testHost{store: &testStore{}}
	s := &Service{}
	s.Bind(h)
	known := func(string) (bool, error) { return false, nil }
	for _, c := range []struct {
		name, root, launcher, agent string
		ownID                       bool
		before                      error
		key                         string
	}{
		{"a launcher that picks its own id", "full", "opencode", "opencode", true, nil, "_launcher"},
		{"Pi with no route", "full", "pi", "", true, nil, "_launcher"},
		{"a tree that cannot be told", Unsure, "claude", "claude", false, nil, "_records"},
		{"Pi in a tree that cannot be told", Unsure, "pi-web", "pi", true, nil, "_records"},
		{"sessions that cannot be listed", "full", "claude", "claude", false, errors.New("no list"), "_records"},
	} {
		_, _, err := s.KeepStart(t.Context(), c.root, map[string]string{"pi-web": "parent"}[c.launcher], "studio-mac", assistantwire.DeviceAssistantSend, map[string]any{"launcher": c.launcher, "text": "hi"},
			func(context.Context, string, string) (string, string, bool) { return c.agent, "", c.ownID },
			func(context.Context, string) (func(string) (bool, error), error) { return known, c.before })
		if err == nil {
			t.Errorf("%s was not refused", c.name)
			continue
		}
		if got := startRefusalKey(told(t, err).Code); got != "assistant-feishu.larkx_dm_start_refused"+c.key {
			t.Errorf("%s is told as %q (%v)", c.name, got, err)
		}
	}
}

// A visitor's book that cannot be read, or not saved, is told too, before any computer is asked.
func TestRecordsThatCannotBeKeptAreTold(t *testing.T) {
	store := &flakyStore{testStore: &testStore{}, down: true}
	h := storeHost{stopHost{&testHost{store: store.testStore}, &[]string{}}, store}
	s := &Service{newID: h.allocSessionID}
	s.Bind(h)
	turn := basePhase1Turn()
	turn.FullSession = true
	want := i18n.T(noticeLangFromQuestion(turn.Question, i18n.En), "assistant-feishu.larkx_dm_start_refused_records")
	if answer := told(t, s.Start(t.Context(), turn)); answer.Message != want || len(h.startReqs) != 0 {
		t.Errorf("a book that cannot be read: %+v, %d starts", answer, len(h.startReqs))
	}
	store.down, store.unsaved = false, true
	if answer := told(t, s.Start(t.Context(), turn)); answer.Message != want || len(h.startReqs) != 0 {
		t.Errorf("a book that cannot be saved: %+v, %d starts", answer, len(h.startReqs))
	}
	store.unsaved = false
	h.startReturnID = func(testStartCall) string { store.unsaved = true; return "codex-thread" }
	if raw, _ := json.Marshal(told(t, s.Start(t.Context(), turn))); !strings.Contains(string(raw), assistantwire.CodeGuestStartRefused) || strings.Contains(string(raw), "codex-thread") {
		t.Errorf("a session that could not be bound: %s", raw)
	}
}

// A private chat's Pi start that fails says what failed: a computer that is offline, slow or cut off refused nothing, and
// a refusal keeps its reason. In the visitor's tree elsewhere the same failure is a definite refusal, so that no session
// is looked for as its outcome.
func TestAPiStartsFailureKeepsItsReason(t *testing.T) {
	outdated := rpc.NotSent(ErrNodeNeedsVisitorUpdate)
	for _, c := range []struct {
		name      string
		err       error
		key, tree string // what the visitor is told ("" nothing), and the code elsewhere in their tree
	}{
		{"timeout", &rpc.Error{Code: "timeout", Message: "studio-mac"}, "", "visitor_start_unconfirmed"},
		{"deadline", context.DeadlineExceeded, "", "visitor_start_unconfirmed"},
		{"offline", rpc.NotSent(&rpc.Error{Code: "node_unreachable", Message: "studio-mac"}), "", "visitor_start_unconfirmed"},
		{"cut off", rpc.ErrClosed, "", "visitor_start_unconfirmed"},
		{"outdated", outdated, "_outdated", proto.CodeNodeOutdated},
		{"launcher", &rpc.Error{Code: proto.CodeLauncherIncompatible, Message: "studio-mac"}, "_launcher", proto.CodeLauncherIncompatible},
		{"someone else's", &rpc.Error{Code: "visitor_session_mismatch", Message: "studio-mac"}, "", "visitor_session_mismatch"},
	} {
		for _, at := range []string{"prepare", "first input"} {
			for _, dm := range []bool{true, false} {
				h := stopHost{&testHost{store: &testStore{}}, &[]string{}}
				s := &Service{}
				s.Bind(h)
				must := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				p, root := map[string]any{"launcher": "pi-web", "new_session_id": "given", "text": "hi"}, "given"
				if !dm {
					root = "visit"
				}
				must(h.store.PutSetting(t.Context(), sessionsKey, map[string]*record{"dm": {FullSession: true, MachineID: "box", SessionID: root, State: stateAsked}}))
				known := func(string) (bool, error) { return false, nil }
				kept, before, err := s.KeepStart(t.Context(), root, "", "box", assistantwire.DeviceAssistantSend, p,
					func(context.Context, string, string) (string, string, bool) { return "pi", "", true },
					func(context.Context, string) (func(string) (bool, error), error) { return known, nil })
				must(err)
				var prepare error
				if at == "prepare" {
					prepare = c.err
				} else {
					h.sendErr = c.err
				}
				out, err := s.KeepAnswer(t.Context(), kept, "box", assistantwire.DeviceAssistantSend, p, json.RawMessage(`{"session_id":"actual"}`), prepare, before)
				if err == nil || out != nil {
					t.Fatalf("%s at %s (dm %v): answered %s, %v", c.name, at, dm, out, err)
				}
				if !dm {
					if got := told(t, err).Code; got != c.tree || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, rpc.ErrClosed) {
						t.Errorf("%s at %s elsewhere in the tree: %q (%v), want a definite %q", c.name, at, got, err, c.tree)
					}
					continue
				}
				if !errors.Is(err, c.err) {
					t.Errorf("%s at %s: the cause is lost: %v", c.name, at, err)
				}
				if at == "first input" && callerror.StartNotSent(err) {
					t.Errorf("%s: a session was made, and its start counts as never sent: %v", c.name, err)
				}
				want := ""
				if c.key != "" || c.tree == "visitor_session_mismatch" {
					want = "assistant-feishu.larkx_dm_start_refused" + c.key
				}
				if got := startRefusalKey(refusalCode(err)); got != want {
					t.Errorf("%s at %s is told as %q, want %q", c.name, at, got, want)
				}
			}
		}
	}
}

// A book that cannot be saved while Pi starts is told as that, before anything is asked of the computer and after.
func TestAPiStartsUnsavedRecordsAreTold(t *testing.T) {
	for _, at := range []string{"reservation", "claim", "reply target"} {
		st := &flakyStore{testStore: &testStore{}}
		h := storeHost{stopHost{&testHost{store: st.testStore}, &[]string{}}, st}
		s := &Service{}
		s.Bind(h)
		if err := st.PutSetting(t.Context(), sessionsKey, map[string]*record{"dm": {FullSession: true, MachineID: "box", SessionID: "given", State: stateAsked}}); err != nil {
			t.Fatal(err)
		}
		p := map[string]any{"launcher": "pi-web", "new_session_id": "given", "text": "hi"}
		st.unsaved = at == "reservation"
		root, known, err := s.KeepStart(t.Context(), "given", "", "box", assistantwire.DeviceAssistantSend, p,
			func(context.Context, string, string) (string, string, bool) { return "pi", "", true },
			func(context.Context, string) (func(string) (bool, error), error) {
				return func(string) (bool, error) { return false, nil }, nil
			})
		if at != "reservation" {
			if err != nil {
				t.Fatal(err)
			}
			st.unsaved = at == "claim"
			st.unsavedKey = map[string]string{"reply target": sessionsKey}[at]
			_, err = s.KeepAnswer(t.Context(), root, "box", assistantwire.DeviceAssistantSend, p, json.RawMessage(`{"session_id":"actual"}`), nil, known)
		}
		if err == nil || startRefusalKey(refusalCode(err)) != "assistant-feishu.larkx_dm_start_refused_records" || len(h.starts) != 0 {
			t.Errorf("%s: %v, %d inputs", at, err, len(h.starts))
		}
	}
}

// A narrow guest's start that is not theirs is told as one that could not be confirmed.
func TestANarrowGuestsUnboundSessionIsTold(t *testing.T) {
	for _, answered := range []string{"", "another"} {
		_, err := RunStartGuest(false, nil, nil, func([]string) error { return nil }, func([]string) (string, error) { return answered, nil }, func() {},
			"box", "u/oc", "given", func(string) (GuestSessionEntry, bool) { return GuestSessionEntry{}, false })
		if startRefusalKey(refusalCode(err)) != "assistant-feishu.larkx_dm_start_refused" {
			t.Errorf("answered as %q: %v", answered, err)
		}
	}
}
