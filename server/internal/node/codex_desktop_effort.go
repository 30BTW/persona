package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/proto"
)

// The model and effort a chat of the Codex App runs its next turn with, changed from the phone (#5575) as with the
// App's own picker: the window that owns the chat is asked over the App's bus (codex_desktop.go) to update the thread's
// settings for its next turn (thread-follower-update-thread-settings), so a running turn goes on as it was, and the
// App's picker shows the new model and effort too. The change counts once the window's read-model-settings shows it.
//
// The levels offered are what the chat's model takes on the App's own codex (model/list), as for a thread on an
// app-server (codex_effort.go); the phone's choice is shown until a turn starts after it, whose record then tells.

// codexAppPick is the model and/or effort the phone set for a chat of the Codex App's next turn, and when.
type codexAppPick struct {
	model     string
	modelAt   time.Time
	effort    string
	hasEffort bool
	effortAt  time.Time
}

// codexAppModelsTTL: the App's model list is asked again after this long, in the background (the rows meanwhile offer
// the list kept).
const codexAppModelsTTL = 10 * time.Minute

var codexAppModelLists = struct {
	sync.Mutex
	at     map[string]time.Time
	got    map[string]map[string]agentexec.CodexModelEfforts // home → model → its efforts
	failed map[string]string                                 // home → the failure last logged, not logged again on each retry (#9845)
	flight singleflight.Group
}{at: map[string]time.Time{}, got: map[string]map[string]agentexec.CodexModelEfforts{}, failed: map[string]string{}}

// readCodexAppModels asks the codex the App bundles (codexAppCLI) for the models it lists for home, hidden ones too (a
// chat may run one), falling back to <home>/models_cache.json when the CLI is unavailable or empty. A variable: tests
// answer their own.
var readCodexAppModels = func(ctx context.Context, home string) (map[string]agentexec.CodexModelEfforts, error) {
	cli, err := codexAppCLI()
	if err == nil {
		if s, startErr := startCodexStdio(ctx, cli, home, os.TempDir()); startErr == nil {
			defer s.close()
			if got, callErr := readCodexModels(ctx, s.call); callErr == nil && len(got) > 0 {
				return got, nil
			} else if callErr != nil {
				err = callErr
			}
		} else {
			err = startErr
		}
	}
	if cached, ok := readCodexHomeModelEfforts(home); ok {
		return cached, nil
	}
	return nil, err
}

func (n *Node) codexAppModelMeta(home, model string) (agentexec.CodexModelEfforts, bool) {
	codexAppModelLists.Lock()
	at, ok := codexAppModelLists.at[home]
	models := codexAppModelLists.got[home]
	codexAppModelLists.Unlock()
	if !ok || time.Since(at) >= codexAppModelsTTL {
		codexAppModelLists.flight.DoChan(home, func() (any, error) {
			ctx, cancel := context.WithTimeout(context.Background(), codexAppSeedWait)
			defer cancel()
			got, err := readCodexAppModels(ctx, home)
			codexAppModelLists.Lock()
			repeated := err != nil && codexAppModelLists.failed[home] == err.Error()
			if err != nil {
				got = models // the list kept, if any; asked again after the TTL
				codexAppModelLists.failed[home] = err.Error()
			} else {
				delete(codexAppModelLists.failed, home)
			}
			codexAppModelLists.Unlock()
			if err != nil && !repeated {
				n.logf("codex app %s: model/list: %v; its chats offer every effort level", home, err)
			}
			codexAppModelLists.Lock()
			codexAppModelLists.at[home], codexAppModelLists.got[home] = time.Now(), got
			codexAppModelLists.Unlock()
			if err == nil && !ok {
				n.notifyCodex() // the rows can offer their models' own levels
			}
			return nil, nil
		})
	}
	if model == "" {
		return agentexec.CodexModelEfforts{}, false
	}
	e, found := models[model]
	return e, found
}

// codexAppEfforts are the levels a chat of the Codex App running model may be set to: the model's on the App's codex,
// else (a model it does not list, a list not read yet or that could not be read) Codex's whole list, as on an
// app-server (codex_effort.go). Empty: the model takes no effort. The list is read in the background, never here: the
// rows are listed again once it comes.
func (n *Node) codexAppEfforts(home, model string) []string {
	if e, found := n.codexAppModelMeta(home, model); found {
		return e.Levels
	}
	return codexEffortLevels
}

func (n *Node) codexDesktopEffortRowIn(s *proto.Session, src codexSource, m quickMeta, pass *codexRound) {
	if s.Capabilities != nil {
		s.Capabilities.Model = proto.Bool(true)
	}
	app, p := pass.rolloutFacts().appThreads(src.home)[src.thread], n.codexAppPickOf(s.SessionID)
	s.Model = cmp.Or(s.Model, app.Model)
	if p != nil && p.model != "" && p.modelAt.After(m.modelAt) {
		s.Model = p.model
	}
	s.Efforts, s.Effort = n.codexAppEfforts(src.home, cmp.Or(s.Model, m.model)), ""
	if len(s.Efforts) == 0 {
		s.Efforts = nil
		return
	}
	s.Effort = cmp.Or(m.effort, app.Effort)
	if p != nil && p.hasEffort && p.effortAt.After(m.effortAt) {
		s.Effort = p.effort
	}
}

func (n *Node) codexAppPickOf(id string) *codexAppPick {
	n.mu.Lock()
	defer n.mu.Unlock()
	if p := n.modes[id].App; p != nil {
		cp := *p
		return &cp
	}
	return nil
}

// codexDesktopModes is session.modes for a chat of the Codex App: its model and effort. Permission modes remain the
// App's to change.
func (n *Node) codexDesktopModes(ctx context.Context, id string, src codexSource, model, mode, effort string) error {
	if mode != "" {
		return fmt.Errorf("Codex 的会话在手机上只能改思考强度和模型，权限模式要在电脑上改")
	}
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	if model == "" && effort == "" {
		return nil
	}
	if _, _, err := n.codexOwner(id); err == nil {
		return refusal("codex_read_only", "这个会话没有终端或启动器控制能力，请在原 app-server 中操作", nil)
	} else if !errors.Is(err, errCodexNoOwner) {
		return refusal("codex_read_only", err.Error(), nil)
	}
	var pending sessionState
	if n.state != nil {
		if err := n.state.loaded(ctx); err != nil {
			return err
		}
		pending, _ = n.state.get(id)
	}
	wanted := cmp.Or(effort, pending.DesktopPendingEffort)
	if model != "" && effort == "" && pending.DesktopPendingEffort != "" {
		if meta, known := n.codexAppModelMeta(src.home, model); known && !slices.Contains(meta.Levels, pending.DesktopPendingEffort) {
			// Changing the model supersedes an initial effort that the new model cannot use, just as a normal model
			// change reconciles the current effort. The UI may choose its new effort in a subsequent request.
			wanted = codex.ReconcileEffort(effortsOf(meta))
		}
	}
	// A partial change also resolves the rest of the original setup before acknowledging it. Otherwise the first
	// message could replay older settings or reconcile its effort against a model the change never read back.
	if err := n.setCodexDesktopSettings(ctx, id, src, cmp.Or(model, pending.DesktopPendingModel), wanted); err != nil {
		return err
	}
	if pending.DesktopPendingModel != "" || pending.DesktopPendingEffort != "" {
		n.state.confirmDesktopPending(id, pending.DesktopPendingModel, pending.DesktopPendingEffort)
	}
	return nil
}

// setCodexDesktopSettings sets the model and/or effort of the next turn of a chat of the Codex App
// (codexdesktop.Driver.SetSettings), and keeps what the window then has as the phone's choice.
func (n *Node) setCodexDesktopSettings(ctx context.Context, id string, src codexSource, model, effort string) error {
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	if model == "" && effort == "" {
		return nil
	}
	if !codexdesktop.CodexDesktopBusAvailable(src.home) {
		return codexdesktop.CodexDesktopUnavailable(ctx)
	}
	if model != "" && !proto.ValidModelID(model) {
		return fmt.Errorf("invalid model %q", model)
	}
	m, app, prev := n.metaOf(id), codexAppThreads(src.home)[src.thread], n.codexAppPickOf(id)
	curModel, curEffort, cleared := cmp.Or(m.model, app.Model), cmp.Or(m.effort, app.Effort), false
	if prev != nil && prev.model != "" && prev.modelAt.After(m.modelAt) {
		curModel = prev.model
	}
	if prev != nil && prev.hasEffort && prev.effortAt.After(m.effortAt) {
		curEffort, cleared = prev.effort, prev.effort == ""
	}
	takesNone := false
	if effort != "" {
		levels := n.codexAppEfforts(src.home, cmp.Or(model, curModel))
		if len(levels) == 0 {
			return fmt.Errorf("这个会话的模型不支持设置思考强度")
		}
		if !slices.Contains(levels, effort) {
			return fmt.Errorf("这个会话的模型不支持思考强度 %s（可选：%s）", effort, strings.Join(levels, " / "))
		}
	} else if meta, known := n.codexAppModelMeta(src.home, model); known {
		if takesNone = len(meta.Levels) == 0; !takesNone && (cleared || curEffort != "" && !slices.Contains(meta.Levels, curEffort)) {
			effort = codex.ReconcileEffort(effortsOf(meta))
		}
	}
	read, err := n.cdxDriver().SetSettings(ctx, toCdxSource(src), model, effort)
	if err != nil {
		return err
	}
	effort = cmp.Or(effort, read)
	now := time.Now()
	n.mu.Lock()
	if n.modes == nil {
		n.modes = map[string]sessionModes{}
	}
	kept, pick := n.modes[id], codexAppPick{}
	if kept.App != nil {
		pick = *kept.App
	}
	if model != "" {
		pick.model, pick.modelAt = model, now
	}
	switch {
	case takesNone:
		pick.effort, pick.hasEffort, pick.effortAt = "", true, now
	case effort != "":
		pick.effort, pick.hasEffort, pick.effortAt = effort, true, now
	case cleared && pick.hasEffort && pick.effort == "":
		pick.hasEffort, pick.effortAt = false, time.Time{}
	}
	kept.App = &pick
	n.modes[id] = kept
	n.mu.Unlock()
	n.notifyCodex()
	return nil
}
