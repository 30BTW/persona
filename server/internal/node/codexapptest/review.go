package codexapptest

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReviewFixture binds startup checks to a fresh node, terminal and optional
// app-server. Only the original command is allowed to carry a native prompt.
type ReviewFixture struct {
	Thread, Frame, Composer, Loading, MCP string
	Start                                 func(context.Context, string, bool, proto.StartIdempotencyKey) (proto.Session, error)
	Status                                func(proto.StartIdempotencyKey) (proto.StartStatus, error)
	Receipt                               func() (mode, op string)
	Answer                                func(func(proto.Interaction) proto.Resolution)
	Cards                                 func() []proto.Interaction
	Withdrawals                           func() []string
	Show                                  func(string)
	After                                 func(func(string, []string))
	Release                               func(string)
	Replace                               func()
	LoseKeyReply                          func()
	Used                                  func()
	Sent                                  func(string) []map[string]any
	Trace                                 func(...string) []string
	Files                                 func() []codexstart.StartFile
	Abandoned                             func() int
	Refusal                               func(error) (string, map[string]any)
	Code                                  func(error) string
	IsReview                              func(error) bool
	IsWait                                func(string) bool
}

type ReviewSetup struct {
	Prepared, Owner, FooterOnly, Tall, FailClose bool
	Count                                        string
	Wait                                         time.Duration
}
type ReviewFactory func(*testing.T, ReviewSetup) ReviewFixture

const reviewPrompt = "Inspect the sample."

func ReviewChoice(ix proto.Interaction, index int) proto.Resolution {
	q := ix.Questions[0]
	return proto.Resolution{Answers: map[string]string{q.Question: q.Options[index].Label}}
}

// CheckReviewRefusal retains the fast refusal for a start without a peer.
func CheckReviewRefusal(t *testing.T, makeRig ReviewFactory, prepared, tall, fail bool, prompt string) {
	r := makeRig(t, ReviewSetup{Prepared: prepared, Tall: tall, FailClose: fail, Wait: time.Minute})
	started := time.Now()
	_, err := r.Start(t.Context(), prompt, false, "")
	if took := time.Since(started); took > 15*time.Second {
		t.Fatalf("waited out review: %s", took)
	}
	code, data := r.Refusal(err)
	if code != proto.CodeAgentStartStalled || strings.Contains(err.Error(), "codex box late") || !strings.Contains(err.Error(), "Hooks need review") || !strings.Contains(err.Error(), "Review hooks") {
		t.Fatalf("lost review evidence: %s %v", code, err)
	}
	if keys := r.Trace("pane.send_keys"); len(keys) != 0 || len(r.Sent("turn/start")) != 0 {
		t.Fatalf("input during review: %v", keys)
	}
	if fail {
		if !strings.Contains(err.Error(), "terminal unavailable") || r.Abandoned() != 1 {
			t.Fatalf("lost failed cleanup: %v, pending=%d", err, r.Abandoned())
		}
		return
	}
	if data["delivered"] != "none" || data["reason"] != "hooks_review" {
		t.Fatalf("refusal: %v", data)
	}
	if len(r.Trace("tab.close", "pane.close")) == 0 || r.Abandoned() != 0 {
		t.Fatalf("failed cleanup: pending=%d", r.Abandoned())
	}
	if prepared && len(r.Sent("thread/unsubscribe")) == 0 {
		t.Fatal("unused preparation remains")
	}
}

// A footer on its own neither prompts the owner nor gets a key. An ordinary
// startup can recover from it and a timeout must not attribute it to hooks.
func CheckReviewFooter(t *testing.T, makeRig ReviewFactory, prepared bool) {
	for _, recovering := range []bool{true, false} {
		t.Run(map[bool]string{true: "recovers", false: "timeout"}[recovering], func(t *testing.T) {
			wait := 120 * time.Millisecond
			if recovering {
				wait = 5 * time.Second
			}
			r := makeRig(t, ReviewSetup{Prepared: prepared, FooterOnly: true, Wait: wait})
			reads := 0
			r.After(func(method string, _ []string) {
				if method == "visible" {
					reads++
					if reads == 3 && recovering {
						r.Release(reviewPrompt)
					}
				}
			})
			s, err := r.Start(t.Context(), reviewPrompt, false, "")
			if actions := r.Trace("pane.send_keys"); len(actions) > 0 {
				t.Fatalf("answered a footer: %v", actions)
			}
			if recovering {
				if err != nil || s.SessionID != r.Thread || reads < 3 || prepared && len(r.Sent("turn/start")) != 1 {
					t.Fatalf("footer recovery: %+v, reads=%d, err=%v", s, reads, err)
				}
			} else {
				if err == nil || r.IsReview(err) || strings.Contains(err.Error(), "Hooks need review") || !prepared && r.Code(err) != proto.CodeAgentStartStalled {
					t.Fatalf("wrong footer failure: %v", err)
				}
				if len(r.Sent("turn/start")) != 0 || len(r.Trace("tab.close", "pane.close")) == 0 {
					t.Fatal("timeout delivered input or leaked a pane")
				}
			}
		})
	}
}

func CheckReviewPrepared(t *testing.T, makeRig ReviewFactory) {
	const startup = 150 * time.Millisecond
	r := makeRig(t, ReviewSetup{Prepared: true, Owner: true, Count: "13", Wait: startup})
	r.Answer(func(ix proto.Interaction) proto.Resolution {
		if ix.SessionID != r.Thread || !ix.Resumable || !ix.CanCancel || ix.Reversible == nil || *ix.Reversible || !ix.Private ||
			!strings.Contains(ix.Questions[0].Question, "13") || !strings.Contains(ix.Questions[0].Question, "won’t run") {
			t.Errorf("wrong review: %+v", ix)
		}
		if len(r.Sent("turn/start")) != 0 || len(r.Trace("pane.send_keys", "tab.close")) != 0 {
			t.Error("acted before owner reply")
		}
		<-time.After(2 * startup)
		return ReviewChoice(ix, 1)
	})
	step := 0
	r.After(func(method string, keys []string) {
		if method == "pane.send_keys" {
			if !slices.Equal(keys, []string{"escape"}) {
				t.Errorf("unexpected keys: %v", keys)
			}
			r.Show(r.Loading)
			step = 1
		} else if method == "visible" && step > 0 {
			step++
			if step == 2 {
				r.Show(r.MCP)
			}
			if step == 3 {
				if len(r.Sent("turn/start")) != 0 {
					t.Error("submitted before MCP readiness")
				}
				r.Show(r.Composer)
			}
		}
	})
	s, err := r.Start(i18n.With(t.Context(), i18n.En), reviewPrompt, true, "")
	if err != nil {
		t.Fatal(err)
	}
	turns := r.Sent("turn/start")
	if s.SessionID != r.Thread || len(r.Cards()) != 1 || len(r.Trace("pane.send_keys")) != 1 || len(r.Trace("tab.close")) != 0 ||
		len(r.Sent("thread/start")) != 1 || len(turns) != 1 || turns[0]["threadId"] != r.Thread || turns[0]["sandboxPolicy"].(map[string]any)["type"] != "readOnly" {
		t.Fatalf("session=%v turns=%v keys=%v", s, turns, r.Trace("pane.send_keys"))
	}
}

func CheckReviewReceipt(t *testing.T, makeRig ReviewFactory) {
	for _, terminal := range []bool{false, true} {
		t.Run(map[bool]string{true: "terminal", false: "owner"}[terminal], func(t *testing.T) {
			r := makeRig(t, ReviewSetup{Owner: true, Count: "8"})
			key := proto.NewStartIdempotencyKey(time.Now())
			r.After(func(method string, keys []string) {
				if method == "pane.send_keys" {
					if !slices.Equal(keys, []string{"escape"}) || terminal {
						t.Errorf("unexpected keys: %v", keys)
					}
					r.Release(reviewPrompt)
				}
			})
			r.Answer(func(ix proto.Interaction) proto.Resolution {
				st, err := r.Status(key)
				if err != nil || st.State != proto.StartStatusPending || !strings.Contains(ix.Questions[0].Question, "8") {
					t.Errorf("status=%+v err=%v question=%+v", st, err, ix)
				}
				duplicate, stop := context.WithTimeout(t.Context(), 25*time.Millisecond)
				defer stop()
				if _, err := r.Start(duplicate, reviewPrompt, true, key); err == nil {
					t.Error("duplicate did not wait for the receipt")
				}
				if terminal {
					r.Release(reviewPrompt)
				}
				return ReviewChoice(ix, 1) // A late click must not type into the composer.
			})
			for range 2 {
				s, err := r.Start(t.Context(), reviewPrompt, true, key)
				if err != nil || s.SessionID != r.Thread {
					t.Fatalf("session=%v err=%v", s, err)
				}
			}
			files := r.Files()
			st, err := r.Status(key)
			mode, op := r.Receipt()
			if err != nil || st.State != proto.StartStatusStarted || st.SessionID.String() != r.Thread || mode != "plan" || op != string(key) ||
				len(files) != 1 || files[0].Prompt != reviewPrompt || !strings.Contains(strings.Join(files[0].Argv, " "), "read-only") || len(r.Trace("tab.create")) != 1 ||
				len(r.Trace("pane.send_keys")) != map[bool]int{true: 0, false: 1}[terminal] || len(r.Cards()) != 1 {
				t.Fatalf("status=%+v err=%v mode=%v launches=%d trace=%v", st, err, mode, len(files), r.Trace("tab.create", "pane.send_keys"))
			}
			for _, call := range r.Trace("pane.send_input", "agent.prompt") {
				if strings.Contains(call, reviewPrompt) {
					t.Fatal("retyped task")
				}
			}
		})
	}
}

func CheckReviewFailures(t *testing.T, makeRig ReviewFactory) {
	for _, tc := range []string{"changed", "process", "delegate", "cancel", "timeout", "lost reply", "expired", "injected keys"} {
		t.Run(tc, func(t *testing.T) {
			r := makeRig(t, ReviewSetup{Owner: true, Count: "13"})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			r.Answer(func(ix proto.Interaction) proto.Resolution {
				pick := ReviewChoice(ix, 1)
				switch tc {
				case "changed":
					r.Show(strings.Replace(r.Frame, "13 hooks", "8 hooks", 1))
				case "process":
					r.Replace()
				case "delegate":
					pick.AnsweredBy = proto.AnsweredByAssistant
				case "cancel":
					return proto.Resolution{Cancel: true}
				case "timeout":
					return proto.Resolution{Dismiss: true}
				case "lost reply":
					r.LoseKeyReply()
				case "expired":
					pick.Late = true
				case "injected keys":
					pick.Keys = []string{"enter"}
				}
				return pick
			})
			_, err := r.Start(ctx, reviewPrompt, false, "")
			want := proto.CodeAgentStartStalled
			if tc == "lost reply" || tc == "process" {
				want = proto.CodeStartOutcomeUnknown
			}
			if r.Code(err) != want || len(r.Cards()) != 1 {
				t.Fatalf("got %v cards=%v", err, r.Cards())
			}
			if len(r.Trace("pane.send_keys")) != map[bool]int{true: 1}[tc == "lost reply"] || len(r.Trace("tab.close", "pane.close")) != map[bool]int{true: 1}[want == proto.CodeAgentStartStalled] {
				t.Fatalf("actions %v", r.Trace("pane.send_keys", "tab.close", "pane.close"))
			}
		})
	}
}

func CheckReviewEmpty(t *testing.T, makeRig ReviewFactory) {
	r := makeRig(t, ReviewSetup{Owner: true, Count: "13"})
	done := make(chan struct{})
	defer close(done)
	r.Answer(func(ix proto.Interaction) proto.Resolution {
		r.Show(r.Composer)
		<-done
		return ReviewChoice(ix, 1)
	})
	s, err := r.Start(t.Context(), "", false, "")
	if err != nil || !r.IsWait(s.SessionID) || len(r.Trace("pane.send_keys", "tab.close")) != 0 {
		t.Fatalf("session=%v err=%v", s, err)
	}
	until := time.After(2 * time.Second)
	for {
		if got := r.Withdrawals(); len(got) == 1 && strings.Contains(got[0], r.Cards()[0].ID) {
			return
		}
		select {
		case <-until:
			t.Fatalf("pending question not withdrawn: %v", r.Withdrawals())
		case <-time.After(time.Millisecond):
		}
	}
}

func CheckReviewTerminal(t *testing.T, makeRig ReviewFactory) {
	for _, tc := range []string{"ready", "used", "cancel"} {
		t.Run(tc, func(t *testing.T) {
			r := makeRig(t, ReviewSetup{Prepared: true, Owner: true, Count: "8"})
			r.Answer(func(ix proto.Interaction) proto.Resolution {
				if tc == "cancel" {
					return ReviewChoice(ix, 2)
				}
				if tc == "used" {
					r.Used()
				}
				r.Show(r.Composer)
				return ReviewChoice(ix, 0)
			})
			s, err := r.Start(t.Context(), reviewPrompt, false, "")
			switch tc {
			case "ready":
				if err != nil || s.SessionID != r.Thread || len(r.Sent("turn/start")) != 1 {
					t.Fatalf("resume %v %v", s, err)
				}
			case "used":
				if r.Code(err) != proto.CodeStartOutcomeUnknown || len(r.Sent("turn/start")) != 0 || len(r.Trace("tab.close")) != 0 {
					t.Fatalf("disturbed a used start: %v", err)
				}
			case "cancel":
				if r.Code(err) != proto.CodeAgentStartStalled || len(r.Sent("turn/start")) != 0 || len(r.Sent("thread/unsubscribe")) != 1 || len(r.Trace("tab.close")) != 1 {
					t.Fatalf("cancel: %v", err)
				}
			}
			if len(r.Trace("pane.send_keys")) != 0 {
				t.Error("unexpected keys")
			}
		})
	}
}

// ReadOnlyReviewServer models the original preconfigured reporting channel.
func ReadOnlyReviewServer(thread string) func(string, map[string]any) (any, bool) {
	return func(method string, p map[string]any) (any, bool) {
		switch method {
		case "mcpServerStatus/list":
			return map[string]any{"data": []any{map[string]any{"name": "persona_reports", "runtimeStatus": "connected", "tools": map[string]any{"report_to_supervisor": map[string]any{}, "todo_decisions": map[string]any{}, "todo_repositories_get": map[string]any{}}}}}, true
		case "thread/start":
			return map[string]any{"thread": map[string]any{"id": thread}, "model": "example", "reasoningEffort": "low", "sandbox": map[string]any{"type": "readOnly", "networkAccess": true}, "approvalPolicy": "never"}, true
		}
		return nil, false
	}
}

// CheckPreparedReviewRefusals covers both read sources and retained cleanup.
func CheckPreparedReviewRefusals(t *testing.T, makeRig ReviewFactory) {
	for _, tc := range []struct {
		name       string
		tall, fail bool
	}{{"full frame", false, false}, {"footer-only recent", true, false}, {"cleanup failure", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			CheckReviewRefusal(t, makeRig, true, tc.tall, tc.fail, "Review the change.")
		})
	}
}
