package driver

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/apprun"
)

// ensureApp returns the shared app-server, starting it once. The caller's
// context bounds startup.
func (d *Driver) ensureApp(ctx context.Context) (*apprun.Server, error) {
	d.appMu.Lock()
	if d.app != nil {
		app := d.app
		d.appMu.Unlock()
		return app, nil
	}
	factory := d.cfg.NewAppServer
	d.appMu.Unlock()

	var app *apprun.Server
	var err error
	if factory != nil {
		app, err = factory(ctx, d.handleAppEvent, d.handleApproval)
	} else {
		app, err = apprun.Start(ctx, apprun.Config{
			Bin:          d.cfg.Bin,
			Args:         d.cfg.AppArgs,
			Home:         d.home,
			Env:          d.cfg.AppEnv,
			StartTimeout: 20 * time.Second,
			NewClient: func(tr appserver.Transport) *appserver.Client {
				return appserver.NewClient(tr,
					appserver.WithEventHandler(d.handleAppEvent),
					appserver.WithApprovalHandler(d.handleApproval))
			},
		})
	}
	if err != nil {
		return nil, err
	}

	d.appMu.Lock()
	if d.app != nil {
		// A concurrent start won; close the loser.
		winner := d.app
		d.appMu.Unlock()
		_ = app.Close()
		return winner, nil
	}
	d.app = app
	d.appMu.Unlock()
	return app, nil
}

func (d *Driver) currentApp() *apprun.Server {
	d.appMu.Lock()
	defer d.appMu.Unlock()
	return d.app
}

// WaitAppExit blocks until the app-server subprocess exits or the timeout
// elapses. It is primarily for lifecycle/leak verification.
func (d *Driver) WaitAppExit(timeout time.Duration) error {
	app := d.currentApp()
	if app == nil {
		return nil
	}
	return app.WaitExit(timeout)
}

// AppProcessExited reports whether the app-server child has exited.
func (d *Driver) AppProcessExited() bool {
	app := d.currentApp()
	return app == nil || app.Exited()
}

// AppPID returns the app-server child PID (0 when not started).
func (d *Driver) AppPID() int {
	app := d.currentApp()
	if app == nil {
		return 0
	}
	return app.PID()
}

// handleAppEvent translates app-server notifications into runtime.sock
// session.delta / session.items pushes. It runs on the app-server read
// goroutine and must not block.
func (d *Driver) handleAppEvent(method string, p *appserver.EventParams) {
	if p == nil {
		return
	}
	sid := d.resolveSessionID(p.ThreadID)
	switch method {
	case appserver.NotifyAgentMessageDelta:
		if p.Delta == "" || sid == "" {
			return
		}
		_ = d.rt.PushSessionDelta(sid, p.Delta)
	case appserver.NotifyItemCompleted:
		if sid == "" || p.Item == nil {
			return
		}
		text := p.Item.Text
		if text == "" {
			return
		}
		d.pushItem(sid, runtimesdk.SessionItem{
			Kind: "text", Role: "assistant", Text: text,
			ToolName: p.Item.Type,
		})
	case appserver.NotifyTurnCompleted:
		// Empty delta is the stream-end boundary the node uses to clear the
		// live buffer; then push a completion item so the transcript has a
		// terminal record.
		if sid != "" {
			_ = d.rt.PushSessionDelta(sid, "")
			d.pushItem(sid, runtimesdk.SessionItem{
				Kind: "turn_end", Role: "system",
			})
		}
	}
}

func (d *Driver) resolveSessionID(threadID string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, st := range d.sessions {
		if st.AppThread == threadID || st.ID == threadID {
			return st.ID
		}
	}
	// App-server thread ids are the canonical rollout thread ids for resumed
	// sessions; use them directly as the runtime session id.
	if threadID != "" {
		d.sessions[threadID] = &sessionState{ID: threadID, AppThread: threadID}
	}
	return threadID
}

func (d *Driver) pushItem(sid string, item runtimesdk.SessionItem) {
	d.mu.Lock()
	st := d.sessions[sid]
	if st == nil {
		st = &sessionState{ID: sid}
		d.sessions[sid] = st
	}
	st.readSeq++
	item.Seq = st.readSeq
	d.mu.Unlock()
	_ = d.rt.PushSessionItems(runtimesdk.SessionItemsEvent{
		SessionID: sid,
		Items:     []runtimesdk.SessionItem{item},
		ToSeq:     item.Seq,
	})
}

// handleApproval is the strict fail-closed approval bridge. With no Approver
// configured it returns an error, which the app-server client sends as a JSON-RPC
// error; it never auto-allows. With an Approver it maps the decision to the
// explicit app-server decision object. A rejected/timeout decision returns an
// explicit decline result.
func (d *Driver) handleApproval(ctx context.Context, req *appserver.ServerRequest, p *appserver.ApprovalRequest) (any, error) {
	d.approverMu.RLock()
	approver := d.approver
	d.approverMu.RUnlock()
	if approver == nil {
		return nil, errors.New("traex: no approval handler configured; failing closed")
	}
	sid := p.ThreadID
	decision, reason, err := approver(ctx, sid, p)
	if err != nil {
		// Transport/timeout failure: explicit decline, never allow.
		return appserver.Decline("approval unavailable: " + err.Error()), nil
	}
	switch decision {
	case DecisionAccept:
		return appserver.Accept(), nil
	case DecisionAcceptSession:
		return appserver.AcceptForSession(), nil
	case DecisionDecline:
		return appserver.Decline(reason), nil
	default:
		return appserver.Decline(fmt.Sprintf("unknown decision %d", decision)), nil
	}
}
