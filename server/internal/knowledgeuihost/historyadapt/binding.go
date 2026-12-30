package historyadapt

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

type controls struct {
	host     knowledgeuihost.Host
	calls    sync.Mutex
	statusMu sync.Mutex
	sample   *pressureSnapshot
	seen     map[alertKey]bool
	instance string
	review   stepReview
	closed   atomic.Bool
}

type halt struct{ why historyReason }

func (e *halt) Error() string { return e.why.String() }

func New(h knowledgeuihost.Host) (knowledgeuihost.Controls, knowledgeuihost.Dispatch) {
	c := &controls{host: h, instance: rand.Text()}
	return c, c.dispatch
}

func (c *controls) Call(ctx context.Context, slot knowledgeuihost.Installation, name string, args json.RawMessage) (string, error) {
	switch name {
	case "kb_history_status":
		var a struct {
			Source string `json:"source"`
			Chats  bool   `json:"chats"`
		}
		if err := unmarshalToolArgs(args, &a); err != nil {
			return "", err
		}
		assets, err := c.host.HistoryAssets(ctx)
		if err != nil {
			return "", err
		}
		return c.historyStatusText(ctx, slot, assets, a.Source, a.Chats), nil
	case "kb_history_plan", "kb_history_resume":
	default:
		return c.ownerTool(ctx, slot, name, args)
	}
	if err := checkVersion(ctx, slot); err != nil {
		if text := actionText(c.host.Lang(ctx), err); text != "" {
			return text, nil
		}
		return "", err
	}
	return c.review.review(ctx, c.host, func(ctx context.Context, name string, args json.RawMessage) (string, error) {
		return c.ownerTool(ctx, slot, name, args)
	}, name, args, slot.BindMessaging)
}

func (c *controls) dispatch(ctx context.Context, slot knowledgeuihost.Installation, bindErr error) error {
	if c.closed.Load() {
		return nil
	}
	a, err := c.host.HistoryAssets(ctx)
	if err != nil || a.ReadOnly() {
		return err
	}
	if _, stop := a.ReadStop(); stop {
		return nil
	}
	if bindErr == nil {
		bindErr = checkVersion(ctx, slot)
	}
	if bindErr != nil {
		c.notifyPending(ctx, a, bindErr)
		return bindErr
	}
	r := &session{ctx: ctx, assets: a, ctl: c, slot: slot, now: time.Now, closed: func() { c.closed.Store(true) }}
	return r.run()
}

func (*controls) ChatsProblem(err error, lang i18n.Lang) (string, string) {
	var h *halt
	switch {
	case errors.Is(err, errUnavailable):
		return "no_history", ""
	case errors.As(err, &h):
		return "stopped", historyReasonText(lang, h.why)
	}
	return "failed", errCode(err)
}

// hostPressureSource is an optional capability on knowledgeuihost.Host reporting
// live foreground DB pool and foreground request counters.
type hostPressureSource interface {
	HostPressure(ctx context.Context) (fgWaiting int64, fgUtil int, saturatedTotal int64, lockNotAvailTotal int64, fgActive int64)
}

func (c *controls) stopped(ctx context.Context, src string, why historyReason) {
	s := c.host
	s.JobWake(src)
	lang := s.Lang(ctx)
	title, body := "assistant-kb_history.stopped_title", "assistant-kb_history.stopped_body"
	reason := historyReasonText(lang, why)
	switch why.Code {
	case "not_approved":
		title, body = "assistant-kb_history.plan_changed_title", "assistant-kb_history.approval_needed_body"
	case "no_plan", "plan_gone":
		title, body = "assistant-kb_history.plan_changed_title", "assistant-kb_history.resume_no_plan"
	case "plan_unreadable":
		body = "assistant-kb_history.plan_unreadable"
	case "plan_changed":
		title, body = "assistant-kb_history.plan_changed_title", "assistant-kb_history.plan_changed_body"
	}
	s.Notify(ctx, i18n.T(lang, title), i18n.T(lang, body, i18n.Args{"source": src, "reason": reason, "count": why.Args["count"]}))
}

// An installation-wide failure applies only to approvals that are still
// actionable. The notification ID is independent of language and process.
func (c *controls) notifyPending(ctx context.Context, a assistantwire.KBHistoryAssets, err error) {
	cfg := c.host.History(ctx)
	if actionKey(err) == "" || !cfg.On() {
		return
	}
	archives, _ := c.host.Archives(ctx)
	for _, src := range cfg.Sources {
		p, ok, e := a.LoadPlan(src.Name)
		archive := historyArchive(archives, src.Name)
		if e == nil && ok && pendingImport(a, p, archive != nil && archive.HistoryAnchors) {
			notifyImport(ctx, c.host, p, err)
		}
	}
}

func notifyImport(ctx context.Context, h knowledgeuihost.Host, p assistantwire.KBHistoryPlan, err error) {
	key := actionKey(err)
	if key == "" || p.ApprovedAt() == nil || ctx.Err() != nil {
		return
	}
	if w, _, e := p.Check(); e != nil || w.Changed {
		return
	}
	digest := sha256.Sum256([]byte(p.Source() + "\x00" + p.ApprovedAt().UTC().Format(time.RFC3339Nano) + "\x00" + key))
	ctx = context.WithValue(ctx, knowledgeuihost.NoticeKey{}, fmt.Sprintf("ntf_%x", digest[:16]))
	h.Notify(ctx, i18n.T(h.Lang(ctx), "assistant-kb_history.step_action_title"), actionText(h.Lang(ctx), err))
}

func actionKey(err error) string {
	if errors.Is(err, errVersion) {
		return "assistant-kb_history.step_update"
	}
	var msg *i18n.Message
	if errors.As(err, &msg) {
		switch msg.Key {
		case "assistant-kb_history.step_handoff", "assistant-kb_history.step_account", "extension-status.sandbox_required":
			return msg.Key
		case "hub-extension_sandbox.start_blocked":
			return "assistant-kb_history.step_sandbox"
		}
	}
	return ""
}

func actionText(lang i18n.Lang, err error) string {
	key := actionKey(err)
	if key == "" {
		return ""
	}
	var msg *i18n.Message
	if errors.As(err, &msg) {
		return i18n.T(lang, key, msg.Args)
	}
	return i18n.T(lang, key)
}

// A read-only probe of an approved plan. Only the approval flow may
// supply a confirmation time or change the saved account.
func checkHandoff(ctx context.Context, a assistantwire.KBHistoryAssets, source, owner string, media bool) error {
	ok, err := a.Handoff(ctx, source, owner, media, nil, 0)
	var key string
	switch {
	case errors.Is(err, assistantwire.ErrHistoryAccountMismatch):
		key = "assistant-kb_history.step_account"
	case err == nil && !ok:
		key = "assistant-kb_history.step_handoff"
	default:
		return err
	}
	return fmt.Errorf("%w: %w", history.ErrHistoryNotApproved, i18n.Err(key, i18n.Args{"source": source}))
}
