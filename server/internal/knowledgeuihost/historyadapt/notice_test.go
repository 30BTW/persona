package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

type importNoticeHost struct {
	*stepFixture
	proc    *pairProgram
	leasing bool
	*pageHost
	list               []history.ArchiveSource
	notices            []string
	recorded           map[string]bool
	discovery, program error
	account            string
	offered            int
}

func newImportNoticeHost(t *testing.T) *importNoticeHost {
	t.Helper()
	f := newStepFixture(t, "dm")
	return &importNoticeHost{proc: runProgram(t), stepFixture: f, pageHost: f.h, account: f.owner, list: []history.ArchiveSource{{ID: "private-source", History: true}}}
}

func (h *importNoticeHost) Archives(context.Context) ([]history.ArchiveSource, error) {
	return h.list, h.discovery
}
func (h *importNoticeHost) HistoryChats(context.Context, string) ([]history.HistoryChat, error) {
	return []history.HistoryChat{{ID: "raw-thread", Kind: "dm"}}, nil
}
func (*importNoticeHost) RefreshNames(context.Context, string, []history.HistoryChat) {}

func (h *importNoticeHost) Notify(ctx context.Context, _, body string) {
	id, _ := ctx.Value(knowledgeuihost.NoticeKey{}).(string)
	if h.recorded == nil {
		h.recorded = map[string]bool{}
	}
	if id != "" && h.recorded[id] {
		return
	}
	h.recorded[id] = true
	h.notices = append(h.notices, body)
}
func (h *importNoticeHost) BindMessaging(context.Context, string) (string, func(func() error) error, error) {
	return h.account, h.bind(), nil
}
func (h *importNoticeHost) CallJSON(ctx context.Context, method, path string, data json.RawMessage, lang string, out any) (string, error) {
	if h.program != nil {
		return "", h.program
	}
	var req engineRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return "", err
	}
	// Let the real engine check the saved checkpoints. Count a grant
	// only once the lease was acquired, then end before the first page.
	if h.leasing && req.Kind == "reply" && req.Result == true {
		h.offered++
		req.Result = false
		data, _ = json.Marshal(req)
	}
	kind, err := h.proc.CallJSON(ctx, method, path, data, lang, out)
	var op engineOp
	h.leasing = err == nil && json.Unmarshal(*out.(*json.RawMessage), &op) == nil && op.Op == "lease"
	return kind, err
}

func TestImportBusyIsQuiet(t *testing.T) {
	for _, lease := range []bool{false, true} {
		t.Run(fmt.Sprintf("lease=%t", lease), func(t *testing.T) {
			h := newImportNoticeHost(t)
			lock, err := lockHistory(h.store.Dir, "other", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if lease {
				if err = lock.f.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				defer lock.release()
			}
			_, dispatch := New(h)
			if err := dispatch(t.Context(), h, nil); err != nil || len(h.notices) > 0 || h.offered != 0 {
				t.Fatalf("busy: err=%v notices=%v offered=%d", err, h.notices, h.offered)
			}
		})
	}
}

func TestImportTransientFailureIsQuiet(t *testing.T) {
	for _, name := range []string{"archives", "not ready", "timeout", "alternating", "same error text"} {
		t.Run(name, func(t *testing.T) {
			h := newImportNoticeHost(t)
			_, dispatch := New(h)
			for i := 0; i < 6; i++ {
				switch name {
				case "archives":
					h.config.Sources[0].Name = "not-approved"
					h.discovery = errors.New("discovery interrupted")
				case "not ready":
					h.program = errors.New("process not running")
				case "same error text":
					h.program = errors.New(errVersion.Error()) // same wording, no version failure
				case "timeout":
					h.program = context.DeadlineExceeded
				case "alternating":
					h.program = nil
					if i%2 == 0 {
						h.program = context.DeadlineExceeded
					}
				}
				err := dispatch(t.Context(), h, nil)
				want := h.program
				if h.discovery != nil {
					want = nil // No approved source, so discovery is unnecessary.
				}
				if !errors.Is(err, want) {
					t.Fatalf("got %v, want %v", err, want)
				}
			}
			if len(h.notices) > 0 {
				t.Fatalf("temporary failure sent %d notices", len(h.notices))
			}
		})
	}
}

func TestImportActionNotice(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		key  string
	}{
		{"version", errVersion, "assistant-kb_history.step_update"},
		{"account", nil, "assistant-kb_history.step_account"},
		{"sandbox disabled", i18n.Err("extension-status.sandbox_required"), "extension-status.sandbox_required"},
		{"sandbox unavailable", i18n.Err("hub-extension_sandbox.start_blocked"), "assistant-kb_history.step_sandbox"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newImportNoticeHost(t)
			controls, dispatch := New(h)
			for i := 0; i < 6; i++ {
				h.program, h.account = nil, h.owner
				if i%2 == 0 {
					if tc.err == nil {
						h.account = "different"
					} else {
						h.program = fmt.Errorf("probe: %w", tc.err)
					}
				}
				_ = dispatch(t.Context(), h, nil)
				if i == 0 {
					text, err := controls.Call(t.Context(), h, "kb_history_status", nil)
					if err != nil || !strings.Contains(text, i18n.T("en", tc.key, i18n.Args{"source": "private-source"})) || !strings.Contains(text, "private-source") {
						t.Errorf("status lacks reason or progress: %q (%v)", text, err)
					}
				}
			}
			want := i18n.T("en", tc.key, i18n.Args{"source": "private-source"})
			if len(h.notices) != 1 || !strings.Contains(h.notices[0], want) {
				t.Fatalf("notices=%v, want one %q", h.notices, want)
			}
		})
	}
}

func (h *importNoticeHost) addPendingSource(t *testing.T) history.KBHistorySource {
	t.Helper()
	cfg := h.config.Sources[0]
	cfg.Name = "second-source"
	h.config.Sources = append(h.config.Sources, cfg)
	h.list = append(h.list, history.ArchiveSource{ID: cfg.Name, History: true})
	p, _, err := h.assets.LoadPlan(cfg.Name)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.Regenerate([]history.HistoryChat{{ID: "thread", Kind: "dm"}}, h.now); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Approve(h.now); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestImportPendingSource(t *testing.T) {
	h := newImportNoticeHost(t)
	cfg := h.addPendingSource(t)
	controls, dispatch := New(h)
	for range 2 {
		if err := dispatch(t.Context(), h, nil); err != nil {
			t.Fatal(err)
		}
	}
	if h.offered != 2 {
		t.Fatalf("working source offered %d times", h.offered)
	}
	want := i18n.T("en", "assistant-kb_history.step_handoff", i18n.Args{"source": cfg.Name})
	if len(h.notices) != 1 || !strings.Contains(h.notices[0], want) || !strings.Contains(h.notices[0], cfg.Name) || strings.Contains(h.notices[0], "private-source") {
		t.Errorf("wrong handoff notice: %v", h.notices)
	}
	text, err := controls.Call(t.Context(), h, "kb_history_status", nil)
	if err != nil || !strings.Contains(text, want) {
		t.Errorf("missing handoff status: %q (%v)", text, err)
	}
	filtered, err := controls.Call(t.Context(), h, "kb_history_status", json.RawMessage(`{"source":"private-source"}`))
	if err != nil || strings.Contains(filtered, cfg.Name) || !strings.Contains(filtered, "private-source") {
		t.Fatal("status filter", filtered, err)
	}
	if ok, err := h.assets.Handoff(t.Context(), cfg.Name, h.owner, false, nil, 0); ok || err != nil {
		t.Fatalf("status granted access: %v %v", ok, err)
	}
}

func (h *importNoticeHost) finishSource(t *testing.T, name string) {
	t.Helper()
	p, found, err := h.assets.LoadPlan(name)
	if err != nil || !found {
		t.Fatal("plan", err)
	}
	for _, r := range planReading(p, h.assets.Selection()) {
		st := history.HistoryState{Source: r.chat.Source, Connector: name, SourceID: history.HistoryChatID(r.chat.ID), State: history.HistoryDone, Plan: &r.need, Read: 1, Written: 1, UpdatedAt: h.now}
		if err := seedHistory(t, h.assets.DataDir(), archiveID(r.chat.Source, r.chat.ID), st); err != nil {
			t.Fatal(err)
		}
	}
}

func TestImportFinishedIsQuiet(t *testing.T) {
	for _, reason := range []string{"version", "sandbox_required", "start_blocked", "handoff", "account"} {
		t.Run(reason, func(t *testing.T) {
			h := newImportNoticeHost(t)
			cfg := h.addPendingSource(t)
			h.finishSource(t, "private-source")
			h.finishSource(t, cfg.Name)
			var startup error
			switch reason {
			case "version":
				h.program = errVersion
			case "sandbox_required":
				startup = i18n.Err("extension-status.sandbox_required")
			case "start_blocked":
				startup = i18n.Err("hub-extension_sandbox.start_blocked")
			case "account":
				h.account = "different"
			}
			for range 2 {
				controls, dispatch := New(h)
				if startup != nil {
					_ = dispatch(t.Context(), nil, startup)
				} else {
					_ = dispatch(t.Context(), h, nil)
				}
				text, err := controls.Call(t.Context(), h, "kb_history_status", nil)
				if err != nil || !strings.Contains(text, "private-source: done") || !strings.Contains(text, "second-source: done") ||
					strings.Contains(text, i18n.T("en", "assistant-kb_history.step_update")) ||
					strings.Contains(text, i18n.T("en", "assistant-kb_history.step_handoff", i18n.Args{"source": cfg.Name})) ||
					strings.Contains(text, i18n.T("en", "assistant-kb_history.step_account", i18n.Args{"source": "private-source"})) {
					t.Errorf("finished status: %s (%v)", text, err)
				}
			}
			if len(h.notices) != 0 || h.offered != 0 {
				t.Errorf("finished import got %d notices, %d offers", len(h.notices), h.offered)
			}
			if reason == "handoff" {
				ctl, _ := New(h)
				plan, err := ctl.Call(t.Context(), h, "kb_history_plan", nil)
				if err != nil || strings.Count(plan, i18n.T("en", "assistant-kb_history.step_review")) != 1 {
					t.Fatal("explicit review must offer the unbound source once", plan, err)
				}
			}
		})
	}
}

func TestImportMixedCompletionNotice(t *testing.T) {
	h := newImportNoticeHost(t)
	cfg := h.addPendingSource(t)
	h.finishSource(t, "private-source")
	h.account = "different"
	controls, dispatch := New(h)
	for range 2 {
		_ = dispatch(t.Context(), h, nil)
	}
	if len(h.notices) != 1 || !strings.Contains(h.notices[0], cfg.Name) || strings.Contains(h.notices[0], "private-source") {
		t.Fatalf("only the pending source needs a handoff: %v", h.notices)
	}
	h.program = errVersion
	text, err := controls.Call(t.Context(), h, "kb_history_status", json.RawMessage(`{"source":"private-source"}`))
	if err != nil || !strings.Contains(text, "private-source: done") || strings.Contains(text, i18n.T("en", "assistant-kb_history.step_update")) {
		t.Fatalf("finished source status: %q, %v", text, err)
	}
	text, err = controls.Call(t.Context(), h, "kb_history_status", json.RawMessage(`{"source":"second-source"}`))
	if err != nil || !strings.Contains(text, i18n.T("en", "assistant-kb_history.step_update")) {
		t.Fatalf("pending source status: %q, %v", text, err)
	}
}

func TestImportSandboxNeedsApprovedWork(t *testing.T) {
	for _, key := range []string{"extension-status.sandbox_required", "hub-extension_sandbox.start_blocked"} {
		t.Run(key, func(t *testing.T) {
			h := newImportNoticeHost(t)
			h.config.Sources[0].Name = "unapproved"
			_, dispatch := New(h)
			for range 2 {
				_ = dispatch(t.Context(), nil, i18n.Err(key))
			}
			if len(h.notices) != 0 {
				t.Errorf("missing plan got %d notices", len(h.notices))
			}
			p, _, err := h.assets.LoadPlan("unapproved")
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Regenerate([]history.HistoryChat{{ID: "unapproved-chat", Kind: "dm"}}, h.now); err != nil {
				t.Fatal(err)
			}
			if _, err = p.Review(true); err != nil {
				t.Fatal(err)
			}
			_ = dispatch(t.Context(), nil, i18n.Err(key))
			if len(h.notices) != 0 {
				t.Errorf("unapproved plan got %d notices", len(h.notices))
			}
			h.config.Sources[0].Name = "private-source"
			for range 2 {
				_ = dispatch(t.Context(), nil, i18n.Err(key))
			}
			if len(h.notices) != 1 {
				t.Fatalf("pending plan got %d notices", len(h.notices))
			}
		})
	}
}

func TestImportUnreadableProgressIsPending(t *testing.T) {
	h := newImportNoticeHost(t)
	h.finishSource(t, "private-source")
	path := filepath.Join(h.store.Dir, "history", "state", archiveID("private-source", "raw-thread")+".json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	h.program = errVersion
	_, dispatch := New(h)
	_ = dispatch(t.Context(), h, nil)
	if len(h.notices) != 1 || h.notices[0] != i18n.T("en", "assistant-kb_history.step_update") {
		t.Fatalf("unreadable checkpoint treated as finished: %v", h.notices)
	}
}

func TestImportFailedChatNeedsExplicitReview(t *testing.T) {
	h := newImportNoticeHost(t)
	src := h.addPendingSource(t)
	h.finishSource(t, "private-source")
	h.finishSource(t, src.Name)
	id := archiveID(src.Name, "thread")
	state, ok, err := h.assets.HistoryState(id)
	if err != nil || !ok {
		t.Fatal("missing checkpoint", err)
	}
	state.State = history.HistoryError
	if err := seedHistory(t, h.assets.DataDir(), id, state); err != nil {
		t.Fatal(err)
	}
	_, dispatch := New(h)
	if err := dispatch(t.Context(), h, nil); err != nil || len(h.notices) != 0 || h.offered != 0 {
		t.Fatalf("automatic wake retried a failed chat: %v, %v", err, h.notices)
	}
	ctl, _ := New(h)
	plan, err := ctl.Call(t.Context(), h, "kb_history_plan", nil)
	if err != nil || strings.Count(plan, i18n.T("en", "assistant-kb_history.step_review")) != 1 {
		t.Fatalf("explicit review omitted the failed chat: %q, %v", plan, err)
	}
}
