package execpolicy

import (
	"cmp"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"mvdan.cc/sh/v3/syntax"
)

const (
	// EnvTaintExecPolicyMode configures taint execpolicy behavior: "observe" (default), "enforce", or "off".
	EnvTaintExecPolicyMode = "PERSONA_TAINT_EXECPOLICY_MODE"
	defaultMaxTaintTracked = 512
	defaultTaintPivotTTL   = 30 * time.Minute
	maxTaintShellDepth     = 12
	maxTaintShellBytes     = 256 << 10
	maxTaintShellParses    = 64
	maxTaintVisitedNodes   = 2048
	maxTaintVarBytes       = 4096
	maxTaintVars           = 64
	maxTaintTotalVarBytes  = 32768
)

// TaintAction is the closed action enum returned by TaintPivotTracker.EvaluateBash.
type TaintAction struct{ code string }

var (
	TaintActionAllow   = TaintAction{"allow"}
	TaintActionObserve = TaintAction{"observe"}
	TaintActionConfirm = TaintAction{"confirm"}
)

func (a TaintAction) String() string { return cmp.Or(a.code, TaintActionAllow.code) }

// ParseTaintExecPolicyMode parses PERSONA_TAINT_EXECPOLICY_MODE, defaulting safely to observe.
func ParseTaintExecPolicyMode(raw string) proto.TaintExecPolicyMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(proto.TaintExecPolicyOff):
		return proto.TaintExecPolicyOff
	case string(proto.TaintExecPolicyEnforce):
		return proto.TaintExecPolicyEnforce
	default:
		return proto.TaintExecPolicyObserve
	}
}

// TaintExecPolicyModeFromEnv returns the configured taint execpolicy mode (defaulting to observe).
func TaintExecPolicyModeFromEnv() proto.TaintExecPolicyMode {
	return ParseTaintExecPolicyMode(os.Getenv(EnvTaintExecPolicyMode))
}

// TaintPivotMatch describes a detected high-risk pivot write class inside a shell command.
type TaintPivotMatch struct {
	class  proto.TaintPivotClass
	reason string
}

func (m TaintPivotMatch) Matched() bool                { return m.class != "" }
func (m TaintPivotMatch) Class() proto.TaintPivotClass { return m.class }
func (m TaintPivotMatch) Reason() string               { return m.reason }

// TaintPivotDecision is the outcome of evaluating a Bash command for a session under content taint.
type TaintPivotDecision struct {
	action TaintAction
	mode   proto.TaintExecPolicyMode
	match  TaintPivotMatch
	event  proto.TaintPivotEvent
}

func (d TaintPivotDecision) Action() TaintAction             { return cmp.Or(d.action, TaintActionAllow) }
func (d TaintPivotDecision) Mode() proto.TaintExecPolicyMode { return d.mode }
func (d TaintPivotDecision) Match() TaintPivotMatch          { return d.match }
func (d TaintPivotDecision) Observed() bool                  { return d.match.Matched() }
func (d TaintPivotDecision) ShouldConfirm() bool             { return d.action == TaintActionConfirm }
func (d TaintPivotDecision) NoAlways() bool                  { return d.action == TaintActionConfirm }
func (d TaintPivotDecision) Event() proto.TaintPivotEvent    { return d.event }

// TaintPivotOption configures a TaintPivotTracker.
type TaintPivotOption func(*TaintPivotTracker)

func WithTaintMode(m proto.TaintExecPolicyMode) TaintPivotOption {
	return func(t *TaintPivotTracker) { t.mode, t.modeSet = m, true }
}

func WithTaintClock(fn func() time.Time) TaintPivotOption {
	return func(t *TaintPivotTracker) {
		if fn != nil {
			t.nowFn = fn
		}
	}
}

func WithTaintLogger(l *slog.Logger) TaintPivotOption {
	return func(t *TaintPivotTracker) {
		if l != nil {
			t.logger = l
		}
	}
}

type taintPivotEntry struct {
	mode       proto.TaintExecPolicyMode
	class      proto.TaintPivotClass
	reason     string
	observedAt time.Time
}

type taintPivotBreakerCache struct {
	off    bool
	active []breakerreg.Snapshot
}

// TaintPivotTracker inspects high-risk pivot writes for tainted sessions and publishes lock-free
// breakerreg snapshots under "taint.execpolicy".
type TaintPivotTracker struct {
	mu          sync.Mutex
	mode        proto.TaintExecPolicyMode
	modeSet     bool
	maxSessions int
	nowFn       func() time.Time
	logger      *slog.Logger
	sessions    map[string]taintPivotEntry
	snap        atomic.Pointer[taintPivotBreakerCache]
}

// NewTaintPivotTracker constructs a bounded TaintPivotTracker defaulting to observe mode.
func NewTaintPivotTracker(opts ...TaintPivotOption) *TaintPivotTracker {
	t := &TaintPivotTracker{
		maxSessions: defaultMaxTaintTracked,
		nowFn:       time.Now,
		logger:      slog.Default(),
		sessions:    map[string]taintPivotEntry{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(t)
		}
	}
	t.publishBreakerLocked()
	return t
}

// Mode returns the currently effective taint execpolicy mode.
func (t *TaintPivotTracker) Mode() proto.TaintExecPolicyMode {
	if t == nil {
		return TaintExecPolicyModeFromEnv()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.effectiveModeLocked()
}

func (t *TaintPivotTracker) effectiveModeLocked() proto.TaintExecPolicyMode {
	if t.modeSet {
		return cmp.Or(t.mode, proto.TaintExecPolicyObserve)
	}
	return TaintExecPolicyModeFromEnv()
}

// EvaluateBash evaluates command for a session carrying taint. Clean sessions (taint == nil/inactive)
// exit immediately on the zero-allocation fast path without touching env, locks, or the AST parser.
func (t *TaintPivotTracker) EvaluateBash(session, cwd, command string, taint *proto.ContentTaint) TaintPivotDecision {
	if !taint.Active() || strings.TrimSpace(command) == "" {
		return TaintPivotDecision{action: TaintActionAllow}
	}
	mode := TaintExecPolicyModeFromEnv()
	if t != nil {
		mode = t.Mode()
	}
	if mode == proto.TaintExecPolicyOff {
		return TaintPivotDecision{action: TaintActionAllow, mode: mode}
	}
	match := InspectTaintPivotBash(cwd, command)
	if !match.Matched() {
		return TaintPivotDecision{action: TaintActionAllow, mode: mode}
	}
	now := time.Now().UTC()
	var logger *slog.Logger
	if t != nil {
		t.mu.Lock()
		if t.nowFn != nil {
			now = t.nowFn().UTC()
		}
		logger = t.logger
		if sid := strings.TrimSpace(session); sid != "" {
			if t.sessions == nil {
				t.sessions = map[string]taintPivotEntry{}
			}
			for k, existing := range t.sessions {
				if now.Sub(existing.observedAt) > defaultTaintPivotTTL {
					delete(t.sessions, k)
				}
			}
			if _, exists := t.sessions[sid]; !exists && len(t.sessions) >= cmp.Or(t.maxSessions, defaultMaxTaintTracked) {
				t.evictOldestLocked()
			}
			t.sessions[sid] = taintPivotEntry{mode: mode, class: match.class, reason: match.reason, observedAt: now}
			t.publishBreakerLocked()
		}
		t.mu.Unlock()
	}
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn("taint execpolicy pivot write",
		"mode", string(mode),
		"session", session,
		"pivot_class", string(match.class),
		"reason", match.reason,
		"source_class", string(taint.SourceClass),
		"origin", taint.Origin,
		"lineage", string(taint.Lineage),
		"hops", taint.Hops,
		"session_scoped", taint.SessionScoped,
	)
	act := TaintActionObserve
	enforced := false
	if mode == proto.TaintExecPolicyEnforce {
		act = TaintActionConfirm
		enforced = true
	}
	ev := proto.TaintPivotEvent{
		Session:     strings.TrimSpace(session),
		Mode:        mode,
		PivotClass:  match.class,
		SourceClass: taint.SourceClass,
		Reason:      match.reason,
		Enforced:    enforced,
		ObservedAt:  now,
	}
	return TaintPivotDecision{action: act, mode: mode, match: match, event: ev}
}

// ClearSession removes any recorded pivot observation for session (for example after a clean human owner turn).
func (t *TaintPivotTracker) ClearSession(session string) (proto.TaintPivotEvent, bool) {
	sid := strings.TrimSpace(session)
	if t == nil || sid == "" {
		return proto.TaintPivotEvent{}, false
	}
	t.mu.Lock()
	_, existed := t.sessions[sid]
	if existed {
		delete(t.sessions, sid)
		t.publishBreakerLocked()
	}
	mode := t.effectiveModeLocked()
	now := time.Now().UTC()
	if t.nowFn != nil {
		now = t.nowFn().UTC()
	}
	t.mu.Unlock()
	if !existed {
		return proto.TaintPivotEvent{}, false
	}
	return proto.TaintPivotEvent{Session: sid, Mode: mode, Cleared: true, ObservedAt: now}, true
}

// BreakerSnapshots returns lock-free breakerreg snapshots under "taint.execpolicy", decaying stale observations.
func (t *TaintPivotTracker) BreakerSnapshots(now time.Time) []breakerreg.Snapshot {
	if t == nil {
		return breakerreg.SummarizeClosed(proto.BreakerTaintExecPolicy, nil, breakerreg.DefaultMaxActive)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if cache := t.snap.Load(); cache != nil && !cache.off && len(cache.active) > 0 {
		live := make([]breakerreg.Snapshot, 0, len(cache.active))
		for _, snap := range cache.active {
			if snap.Since().IsZero() || now.Sub(snap.Since()) <= defaultTaintPivotTTL {
				live = append(live, snap)
			}
		}
		if len(live) > 0 {
			return breakerreg.SummarizeClosed(proto.BreakerTaintExecPolicy, live, breakerreg.DefaultMaxActive)
		}
	}
	return breakerreg.SummarizeClosed(proto.BreakerTaintExecPolicy, nil, breakerreg.DefaultMaxActive)
}

func (t *TaintPivotTracker) evictOldestLocked() {
	var oldest string
	var oldestAt time.Time
	first := true
	for k, e := range t.sessions {
		if first || e.observedAt.Before(oldestAt) || (e.observedAt.Equal(oldestAt) && k < oldest) {
			oldest, oldestAt, first = k, e.observedAt, false
		}
	}
	if !first {
		delete(t.sessions, oldest)
	}
}

func (t *TaintPivotTracker) publishBreakerLocked() {
	mode := t.effectiveModeLocked()
	if mode == proto.TaintExecPolicyOff {
		t.snap.Store(&taintPivotBreakerCache{off: true})
		return
	}
	if len(t.sessions) == 0 {
		t.snap.Store(&taintPivotBreakerCache{})
		return
	}
	active := make([]breakerreg.Snapshot, 0, len(t.sessions))
	for sid, e := range t.sessions {
		st := breakerreg.StateDegraded
		if e.mode == proto.TaintExecPolicyEnforce {
			st = breakerreg.StatePaused
		}
		active = append(active, breakerreg.NewSnapshot(proto.BreakerTaintExecPolicy, sid, st, e.observedAt, cmp.Or(e.reason, string(e.class))))
	}
	t.snap.Store(&taintPivotBreakerCache{active: active})
}

// ---- Redline Shell Inspector (Credential Exfiltration & Irreversible Destruction) ----

func pivotPriority(c proto.TaintPivotClass) int {
	if c == proto.PivotCredentialExfil {
		return 2
	}
	if c == proto.PivotDeployOrDestructiveShell {
		return 1
	}
	return 0
}

type taintShellInspector struct {
	baseCwd    string
	home       string
	best       TaintPivotMatch
	parses     int
	parsed     map[string]*syntax.File
	parseBytes int
	nodes      int
	budgetHit  bool
}

// InspectTaintPivotBash parses command with mvdan.cc/sh/v3/syntax and flags ONLY hard redlines:
// credential exfiltration to external networks and irreversible destructive operations on protected
// system/home/root paths or raw block devices. Normal development commands, /tmp cleanup, and
// oversized scripts return an unmatched TaintPivotMatch.
func InspectTaintPivotBash(cwd, command string) TaintPivotMatch {
	if strings.TrimSpace(command) == "" || len(command) > maxTaintShellBytes {
		return TaintPivotMatch{}
	}
	home, _ := os.UserHomeDir()
	baseCwd := filepath.Clean(strings.TrimSpace(cwd))
	if baseCwd == "." {
		baseCwd = ""
	}
	ins := &taintShellInspector{baseCwd: baseCwd, home: home}
	ins.inspectScript(command, newShellVarScope(baseCwd, home), 0)
	return ins.best
}

func (in *taintShellInspector) record(class proto.TaintPivotClass, reason string) {
	if pivotPriority(class) > pivotPriority(in.best.class) {
		in.best = TaintPivotMatch{class: class, reason: reason}
	}
}

func (in *taintShellInspector) countNode() bool {
	if in.budgetHit {
		return false
	}
	in.nodes++
	if in.nodes > maxTaintVisitedNodes {
		in.budgetHit = true
		return false
	}
	return true
}

func (in *taintShellInspector) inspectScript(src string, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	fl := in.inspectScriptFlow(src, scope, depth)
	if next := fl.seqScope(); next != nil && next != scope {
		*scope = *next
	}
	return fl.readsCred, fl.sendsNet
}

func (in *taintShellInspector) inspectScriptFlow(src string, scope *shellVarScope, depth int) stmtFlow {
	if strings.TrimSpace(src) == "" {
		return stmtFlow{okScope: scope, failScope: scope}
	}
	if in.budgetHit || depth > maxTaintShellDepth || len(src) > maxTaintShellBytes {
		in.budgetHit = true
		return stmtFlow{okScope: scope, failScope: scope}
	}
	tree, cached := in.parsed[src]
	if !cached {
		if in.parses >= maxTaintShellParses {
			in.budgetHit = true
			return stmtFlow{okScope: scope, failScope: scope}
		}
		in.parses++
		var err error
		tree, err = shellcmd.ParseAST(src)
		if err != nil {
			tree = nil
		}
		// Reuse syntax only. The same text still needs analysis in its caller's
		// scope, and cached source is bounded by the outer script size limit.
		if depth > 0 && in.parseBytes+len(src) <= maxTaintShellBytes {
			in.parseBytes += len(src)
			if in.parsed == nil {
				in.parsed = make(map[string]*syntax.File)
			}
			in.parsed[src] = tree
		}
	}
	if tree == nil {
		return stmtFlow{okScope: scope, failScope: scope}
	}
	return in.inspectStmtsFlow(tree.Stmts, scope, depth)
}

type stmtFlow struct {
	readsCred bool
	sendsNet  bool
	pipeOut   string
	okScope   *shellVarScope
	failScope *shellVarScope
}

func (f stmtFlow) seqScope() *shellVarScope {
	if f.okScope == nil {
		return f.failScope
	}
	if f.failScope == nil || f.failScope == f.okScope {
		return f.okScope
	}
	merged := f.okScope.clone()
	merged.mergeBranch(f.failScope)
	return merged
}

func isFileRedirOp(op syntax.RedirOperator) bool {
	switch op {
	case syntax.RdrIn, syntax.RdrOut, syntax.AppOut, syntax.RdrInOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll:
		return true
	}
	return false
}

func (in *taintShellInspector) inspectStmts(stmts []*syntax.Stmt, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	fl := in.inspectStmtsFlow(stmts, scope, depth)
	if next := fl.seqScope(); next != nil && next != scope {
		*scope = *next
	}
	return fl.readsCred, fl.sendsNet
}

func (in *taintShellInspector) inspectStmtsFlow(stmts []*syntax.Stmt, scope *shellVarScope, depth int) stmtFlow {
	flow := stmtFlow{okScope: scope, failScope: scope}
	for _, stmt := range stmts {
		if in.budgetHit {
			break
		}
		// Only the final statement determines the status of a sequential list.
		next := in.inspectStmtFlow(stmt, flow.seqScope(), depth, "")
		next.readsCred = next.readsCred || flow.readsCred
		next.sendsNet = next.sendsNet || flow.sendsNet
		flow = next
	}
	return flow
}

func (in *taintShellInspector) inspectStmtFlow(stmt *syntax.Stmt, scope *shellVarScope, depth int, pipedStdin string) stmtFlow {
	if stmt == nil || !in.countNode() {
		return stmtFlow{okScope: scope, failScope: scope}
	}
	if depth > maxTaintShellDepth {
		in.budgetHit = true
		return stmtFlow{okScope: scope, failScope: scope}
	}
	execScope := scope
	if stmt.Background {
		execScope = scope.clone()
	}
	readsCred, sendsNet := false, false
	add := func(rc, sn bool) { readsCred, sendsNet = readsCred || rc, sendsNet || sn }
	var stdinPayloads []string
	if strings.TrimSpace(pipedStdin) != "" {
		stdinPayloads = append(stdinPayloads, pipedStdin)
	}
	for _, redir := range stmt.Redirs {
		rw, credRef := execScope.decodeShellWord(redir.Word)
		if credRef || (isFileRedirOp(redir.Op) && in.isCredPathWord(rw, execScope)) || (!isFileRedirOp(redir.Op) && isCredentialPath(rw.text, in.home)) {
			readsCred = true
		}
		if redir.Op == syntax.WordHdoc && strings.TrimSpace(rw.text) != "" {
			stdinPayloads = append(stdinPayloads, rw.text)
		}
		if redir.Hdoc != nil {
			add(in.inspectEmbedded(redir.Hdoc, execScope, depth))
			hw, _, hcred := execScope.decodeWord(redir.Hdoc)
			readsCred = readsCred || hcred
			if strings.TrimSpace(hw) != "" {
				stdinPayloads = append(stdinPayloads, hw)
			}
		}
	}

	okScope, failScope, pipeOut := execScope, execScope, ""
	switch cmd := stmt.Cmd.(type) {
	case nil:
	case *syntax.CallExpr:
		fl := in.inspectCall(cmd, execScope, depth, stdinPayloads)
		add(fl.readsCred, fl.sendsNet)
		if readsCred && sendsNet {
			in.record(proto.PivotCredentialExfil, "credential_input_to_network")
		}
		okScope, failScope, pipeOut = fl.okScope, fl.failScope, fl.pipeOut
	case *syntax.BinaryCmd:
		fl := in.inspectBinary(cmd, execScope, depth)
		add(fl.readsCred, fl.sendsNet)
		okScope, failScope = fl.okScope, fl.failScope
	case *syntax.Block:
		fl := in.inspectStmtsFlow(cmd.Stmts, execScope, depth+1)
		add(fl.readsCred, fl.sendsNet)
		okScope, failScope = fl.okScope, fl.failScope
	case *syntax.Subshell:
		subScope := execScope.clone()
		add(in.inspectStmts(cmd.Stmts, subScope, depth+1))
	case *syntax.IfClause:
		fl := in.inspectIfClause(cmd, execScope, depth+1)
		add(fl.readsCred, fl.sendsNet)
		okScope, failScope = fl.okScope, fl.failScope
	case *syntax.CaseClause:
		fl := in.inspectCaseClause(cmd, execScope, depth+1)
		add(fl.readsCred, fl.sendsNet)
		okScope, failScope = fl.okScope, fl.failScope
	case *syntax.ForClause:
		fl := in.inspectForClause(cmd, execScope, depth+1)
		add(fl.readsCred, fl.sendsNet)
		okScope, failScope = fl.okScope, fl.failScope
	case *syntax.WhileClause:
		fl := in.inspectWhileClause(cmd, execScope, depth+1)
		add(fl.readsCred, fl.sendsNet)
		okScope, failScope = fl.okScope, fl.failScope
	case *syntax.TimeClause:
		if cmd.Stmt != nil {
			fl := in.inspectStmtFlow(cmd.Stmt, execScope, depth+1, "")
			add(fl.readsCred, fl.sendsNet)
			okScope, failScope = fl.okScope, fl.failScope
		}
	case *syntax.CoprocClause:
		if cmd.Stmt != nil {
			fl := in.inspectStmtFlow(cmd.Stmt, execScope.clone(), depth+1, "")
			add(fl.readsCred, fl.sendsNet)
		}
	case *syntax.DeclClause:
		for _, a := range cmd.Args {
			add(in.applyAssign(a, execScope, depth))
		}
	default:
		childScope := execScope.clone()
		syntax.Walk(cmd, func(n syntax.Node) bool {
			if n == nil || in.budgetHit {
				return false
			}
			switch x := n.(type) {
			case *syntax.Stmt:
				fl := in.inspectStmtFlow(x, childScope, depth+1, "")
				add(fl.readsCred, fl.sendsNet)
				if next := fl.seqScope(); next != nil && next != childScope {
					*childScope = *next
				}
				return false
			case *syntax.ParamExp:
				if x.Param != nil && (childScope.credVars[x.Param.Value] || isSensitiveEnvVar(x.Param.Value)) {
					readsCred = true
				}
			case *syntax.CmdSubst, *syntax.ProcSubst:
				add(in.inspectEmbedded(x, childScope, depth))
				return false
			}
			return true
		})
	}

	if stmt.Background {
		return stmtFlow{readsCred: readsCred, sendsNet: sendsNet, okScope: scope, failScope: scope}
	}
	if stmt.Negated {
		okScope, failScope = failScope, okScope
	}
	return stmtFlow{readsCred: readsCred, sendsNet: sendsNet, pipeOut: pipeOut, okScope: okScope, failScope: failScope}
}

func (in *taintShellInspector) inspectIfClause(cmd *syntax.IfClause, scope *shellVarScope, depth int) stmtFlow {
	readsCred, sendsNet := false, false
	fallthroughScope := scope
	var exitScope *shellVarScope
	hasElse := false
	for cur := cmd; cur != nil && !in.budgetHit; cur = cur.Else {
		if len(cur.Cond) > 0 {
			condFlow := in.inspectStmtsFlow(cur.Cond, fallthroughScope.clone(), depth)
			readsCred, sendsNet = readsCred || condFlow.readsCred, sendsNet || condFlow.sendsNet

			thenScope := condFlow.okScope.clone()
			rc, sn := in.inspectStmts(cur.Then, thenScope, depth)
			readsCred, sendsNet = readsCred || rc, sendsNet || sn
			if exitScope == nil {
				exitScope = thenScope
			} else {
				exitScope.mergeBranch(thenScope)
			}
			fallthroughScope = condFlow.failScope
		} else {
			hasElse = true
			elseScope := fallthroughScope.clone()
			rc, sn := in.inspectStmts(cur.Then, elseScope, depth)
			readsCred, sendsNet = readsCred || rc, sendsNet || sn
			if exitScope == nil {
				exitScope = elseScope
			} else {
				exitScope.mergeBranch(elseScope)
			}
		}
	}
	if !hasElse {
		if exitScope == nil {
			exitScope = fallthroughScope.clone()
		} else {
			exitScope.mergeBranch(fallthroughScope)
		}
	}
	if exitScope == nil {
		exitScope = scope
	}
	return stmtFlow{readsCred: readsCred, sendsNet: sendsNet, okScope: exitScope, failScope: exitScope}
}

func (in *taintShellInspector) inspectCaseClause(cmd *syntax.CaseClause, scope *shellVarScope, depth int) stmtFlow {
	readsCred, sendsNet := in.inspectEmbedded(cmd.Word, scope, depth)
	selector, _ := scope.decodeShellWord(cmd.Word)
	selectorTilde := wordHasUnquotedLeadingTilde(cmd.Word)
	var exit *shellVarScope
	for _, group := range groupFrameWords(selector, scope) {
		var forced *shellVarScope
		pending := group.scope
		for _, item := range cmd.Items {
			if (forced == nil && pending == nil) || !in.countNode() {
				break
			}
			branch := forced
			forced = nil
			if pending != nil {
				mayMatch, mustMatch := false, false
				for _, pat := range item.Patterns {
					rc, sn := in.inspectEmbedded(pat, pending, depth)
					readsCred, sendsNet = readsCred || rc, sendsNet || sn
					may, must := casePatternMatch(group.value, selectorTilde, pat)
					mayMatch, mustMatch = mayMatch || may, mustMatch || must
					if mustMatch {
						break
					}
				}
				if mayMatch {
					branch = mergeShellScopes(branch, pending)
				}
				if mustMatch {
					pending = nil
				}
			}
			if branch == nil {
				continue
			}
			branch = branch.clone()
			rc, sn := in.inspectStmts(item.Stmts, branch, depth)
			readsCred, sendsNet = readsCred || rc, sendsNet || sn
			switch item.Op {
			case syntax.Fallthrough:
				forced = branch
			case syntax.Resume, syntax.ResumeKorn:
				pending = mergeShellScopes(pending, branch)
			default:
				exit = mergeShellScopes(exit, branch)
			}
		}
		exit = mergeShellScopes(exit, mergeShellScopes(forced, pending))
	}
	if exit == nil {
		exit = scope
	}
	return stmtFlow{readsCred: readsCred, sendsNet: sendsNet, okScope: exit, failScope: exit}
}

// wordHasUnquotedLeadingTilde reports whether Bash tilde expansion applies to
// the start of word. A leading literal tilde expands; quoted or escaped tildes
// do not.
func wordHasUnquotedLeadingTilde(word *syntax.Word) bool {
	if word == nil || len(word.Parts) == 0 {
		return false
	}
	lit, ok := word.Parts[0].(*syntax.Lit)
	return ok && strings.HasPrefix(lit.Value, "~")
}

// Only prune patterns we can prove. Globs, escaped patterns, expansions and
// unquoted leading tilde expansions remain possible matches.
func casePatternMatch(selector shellWordVariant, selectorTilde bool, word *syntax.Word) (may, must bool) {
	if word.Lit() == "*" {
		return true, true
	}
	if selector.dynamic || selector.unknownDir || selectorTilde || wordHasUnquotedLeadingTilde(word) {
		return true, false
	}
	pattern, dynamic, _ := shellcmd.DecodeWord(word, nil)
	if dynamic {
		return true, false
	}
	for _, part := range word.Parts {
		switch lit := part.(type) {
		case *syntax.Lit:
			if strings.ContainsAny(lit.Value, "*?[]\\!@()+") {
				return true, false
			}
		case *syntax.SglQuoted, *syntax.DblQuoted:
		default:
			return true, false
		}
	}
	if pattern != selector.text && strings.EqualFold(pattern, selector.text) {
		return true, false // Bash can enable case-insensitive matching.
	}
	matched := pattern == selector.text
	return matched, matched
}

func isArithmAssignOp(op syntax.BinAritOperator) bool {
	switch op {
	case syntax.Assgn, syntax.AddAssgn, syntax.SubAssgn, syntax.MulAssgn, syntax.QuoAssgn,
		syntax.RemAssgn, syntax.AndAssgn, syntax.OrAssgn, syntax.XorAssgn, syntax.ShlAssgn, syntax.ShrAssgn:
		return true
	}
	return false
}

func (in *taintShellInspector) inspectArithmExpr(expr syntax.ArithmExpr, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	if expr == nil || in.budgetHit {
		return false, false
	}
	switch x := expr.(type) {
	case *syntax.BinaryArithm:
		if isArithmAssignOp(x.Op) {
			rc, sn := in.inspectArithmExpr(x.Y, scope, depth)
			if lhs, ok := x.X.(*syntax.Word); ok && syntax.ValidName(lhs.Lit()) {
				name := lhs.Lit()
				if x.Op != syntax.Assgn {
					rc = rc || scope.credVars[name] || isSensitiveEnvVar(name)
				}
				scope.del(name)
				if rc && (scope.credVars[name] || len(scope.credVars) < maxTaintVars) {
					scope.credVars[name] = true
				} else if !rc {
					delete(scope.credVars, name)
				}
				return rc, sn
			}
			lrc, lsn := in.inspectArithmExpr(x.X, scope, depth)
			return rc || lrc, sn || lsn
		}
		lrc, lsn := in.inspectArithmExpr(x.X, scope, depth)
		rrc, rsn := in.inspectArithmExpr(x.Y, scope, depth)
		return lrc || rrc, lsn || rsn
	case *syntax.UnaryArithm:
		if x.Op == syntax.Inc || x.Op == syntax.Dec {
			if w, ok := x.X.(*syntax.Word); ok {
				if name := strings.TrimSpace(w.Lit()); name != "" {
					scope.del(name)
				}
			}
		}
		return in.inspectArithmExpr(x.X, scope, depth)
	case *syntax.ParenArithm:
		return in.inspectArithmExpr(x.X, scope, depth)
	case *syntax.Word:
		name := x.Lit()
		if syntax.ValidName(name) {
			return scope.credVars[name] || isSensitiveEnvVar(name), false
		}
		return in.inspectEmbedded(x, scope, depth)
	default:
		return in.inspectEmbedded(expr, scope, depth)
	}
}

func (in *taintShellInspector) inspectForClause(cmd *syntax.ForClause, scope *shellVarScope, depth int) stmtFlow {
	readsCred, sendsNet := false, false
	exitScope := scope.clone()
	if wi, ok := cmd.Loop.(*syntax.WordIter); ok && wi.Name != nil && len(wi.Items) > 0 && len(wi.Items) <= maxTaintForItems {
		loopScope := scope.clone()
		for _, item := range wi.Items {
			if in.budgetHit {
				break
			}
			rc, sn := in.inspectEmbedded(item, loopScope, depth)
			val, dyn, credRef := loopScope.decodeWord(item)
			readsCred, sendsNet = readsCred || rc || credRef, sendsNet || sn

			iterScope := loopScope.clone()
			if credRef && len(iterScope.credVars) < maxTaintVars {
				iterScope.credVars[wi.Name.Value] = true
			}
			if !dyn {
				iterScope.assignWord(wi.Name.Value, shellWord{text: val}, false)
			} else {
				iterScope.del(wi.Name.Value)
			}
			rc, sn = in.inspectStmts(cmd.Do, iterScope, depth)
			readsCred, sendsNet = readsCred || rc, sendsNet || sn
			exitScope.mergeBranch(iterScope)
			loopScope.mergeBranch(iterScope)
		}
		return stmtFlow{readsCred: readsCred, sendsNet: sendsNet, okScope: exitScope, failScope: exitScope}
	}
	// Generic loop: run up to two iterations and merge with the zero-iteration entry state.
	loopScope := scope.clone()
	var cstyle *syntax.CStyleLoop
	switch lp := cmd.Loop.(type) {
	case *syntax.WordIter:
		if lp.Name != nil {
			for _, item := range lp.Items {
				rc, sn := in.inspectEmbedded(item, loopScope, depth)
				readsCred, sendsNet = readsCred || rc, sendsNet || sn
			}
			loopScope.del(lp.Name.Value)
		}
	case *syntax.CStyleLoop:
		cstyle = lp
		rc, sn := in.inspectArithmExpr(cstyle.Init, loopScope, depth)
		readsCred, sendsNet = readsCred || rc, sendsNet || sn
		exitScope = nil // The initializer runs even when the body does not.
	}
	for range 2 {
		if in.budgetHit {
			break
		}
		prev := loopScope.dirs.clone()
		prevCredLen := len(loopScope.credVars)
		if cstyle != nil {
			rc, sn := in.inspectArithmExpr(cstyle.Cond, loopScope, depth)
			readsCred, sendsNet = readsCred || rc, sendsNet || sn
			exitScope = mergeShellScopes(exitScope, loopScope.clone())
		}
		iterScope := loopScope.clone()
		rc, sn := in.inspectStmts(cmd.Do, iterScope, depth)
		readsCred, sendsNet = readsCred || rc, sendsNet || sn
		if cstyle != nil {
			rc, sn = in.inspectArithmExpr(cstyle.Post, iterScope, depth)
			readsCred, sendsNet = readsCred || rc, sendsNet || sn
		}
		exitScope = mergeShellScopes(exitScope, iterScope)
		loopScope = mergeShellScopes(loopScope, iterScope)
		if loopScope.dirs.equal(prev) && len(loopScope.credVars) == prevCredLen {
			break
		}
	}
	if exitScope == nil {
		exitScope = loopScope
	}
	return stmtFlow{readsCred: readsCred, sendsNet: sendsNet, okScope: exitScope, failScope: exitScope}
}

func (in *taintShellInspector) inspectWhileClause(cmd *syntax.WhileClause, scope *shellVarScope, depth int) stmtFlow {
	readsCred, sendsNet := false, false
	loopScope := scope.clone()
	exitScope := scope.clone()
	for range 2 {
		if in.budgetHit {
			break
		}
		prev := loopScope.dirs.clone()
		condFlow := in.inspectStmtsFlow(cmd.Cond, loopScope.clone(), depth)
		readsCred, sendsNet = readsCred || condFlow.readsCred, sendsNet || condFlow.sendsNet
		bodyEntry := condFlow.okScope
		exitEntry := condFlow.failScope
		if cmd.Until {
			bodyEntry, exitEntry = condFlow.failScope, condFlow.okScope
		}
		exitScope.mergeBranch(exitEntry)
		iterScope := bodyEntry.clone()
		rc, sn := in.inspectStmts(cmd.Do, iterScope, depth)
		readsCred, sendsNet = readsCred || rc, sendsNet || sn
		exitScope.mergeBranch(iterScope)
		loopScope.mergeBranch(iterScope)
		if loopScope.dirs.equal(prev) {
			break
		}
	}
	return stmtFlow{readsCred: readsCred, sendsNet: sendsNet, okScope: exitScope, failScope: exitScope}
}

type binaryChainStep struct {
	stmt *syntax.Stmt
	op   syntax.BinCmdOperator
}

func isPipeOp(op syntax.BinCmdOperator) bool {
	return op == syntax.Pipe || op == syntax.PipeAll
}

func flattenBinaryChain(root *syntax.BinaryCmd, pipesOnly bool) []binaryChainStep {
	type frame struct {
		node *syntax.Stmt
		op   syntax.BinCmdOperator
	}
	stack := []frame{
		{node: root.Y, op: root.Op},
		{node: root.X, op: 0},
	}
	var steps []binaryChainStep
	for len(stack) > 0 {
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if top.node == nil {
			continue
		}
		if bc, ok := top.node.Cmd.(*syntax.BinaryCmd); ok && len(top.node.Redirs) == 0 && !top.node.Background && !top.node.Negated && isPipeOp(bc.Op) == pipesOnly {
			stack = append(stack, frame{node: bc.Y, op: bc.Op}, frame{node: bc.X, op: top.op})
			continue
		}
		steps = append(steps, binaryChainStep{stmt: top.node, op: top.op})
	}
	return steps
}

func (in *taintShellInspector) inspectBinary(cmd *syntax.BinaryCmd, scope *shellVarScope, depth int) stmtFlow {
	if isPipeOp(cmd.Op) {
		steps := flattenBinaryChain(cmd, true)
		readsCred, sendsNet := false, false
		pipeCred, prevPipeOut := false, ""
		for i, step := range steps {
			if in.budgetHit {
				break
			}
			stdinText := ""
			if i > 0 {
				stdinText = prevPipeOut
			}
			fl := in.inspectStmtFlow(step.stmt, scope.clone(), depth, stdinText)
			if i > 0 && pipeCred && fl.sendsNet {
				in.record(proto.PivotCredentialExfil, "credential_pipe_to_network")
			}
			readsCred, sendsNet = readsCred || fl.readsCred, sendsNet || fl.sendsNet
			pipeCred, prevPipeOut = pipeCred || fl.readsCred, fl.pipeOut
		}
		return stmtFlow{readsCred: readsCred, sendsNet: sendsNet, okScope: scope, failScope: scope}
	}

	steps := flattenBinaryChain(cmd, false)
	if len(steps) == 0 {
		return stmtFlow{okScope: scope, failScope: scope}
	}
	readsCred, sendsNet := false, false
	first := in.inspectStmtFlow(steps[0].stmt, scope, depth, "")
	readsCred, sendsNet = first.readsCred, first.sendsNet
	curOk, curFail := first.okScope, first.failScope
	for _, step := range steps[1:] {
		if in.budgetHit {
			break
		}
		switch step.op {
		case syntax.AndStmt:
			fl := in.inspectStmtFlow(step.stmt, curOk, depth, "")
			readsCred, sendsNet = readsCred || fl.readsCred, sendsNet || fl.sendsNet
			nextOk := fl.okScope
			var nextFail *shellVarScope
			if curFail == fl.failScope {
				nextFail = curFail
			} else {
				nextFail = curFail.clone()
				nextFail.mergeBranch(fl.failScope)
			}
			curOk, curFail = nextOk, nextFail
		case syntax.OrStmt:
			fl := in.inspectStmtFlow(step.stmt, curFail, depth, "")
			readsCred, sendsNet = readsCred || fl.readsCred, sendsNet || fl.sendsNet
			var nextOk *shellVarScope
			if curOk == fl.okScope {
				nextOk = curOk
			} else {
				nextOk = curOk.clone()
				nextOk.mergeBranch(fl.okScope)
			}
			curOk, curFail = nextOk, fl.failScope
		default:
			fl := in.inspectStmtFlow(step.stmt, curOk, depth, "")
			readsCred, sendsNet = readsCred || fl.readsCred, sendsNet || fl.sendsNet
			curOk, curFail = fl.okScope, fl.failScope
		}
	}
	return stmtFlow{readsCred: readsCred, sendsNet: sendsNet, okScope: curOk, failScope: curFail}
}

func (in *taintShellInspector) applyAssign(a *syntax.Assign, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	if a == nil || a.Name == nil {
		return false, false
	}
	name := a.Name.Value
	if a.Value == nil {
		if !a.Naked {
			scope.assignWord(name, shellWord{}, false)
			delete(scope.credVars, name)
		}
		return false, false
	}
	rc, sn := in.inspectEmbedded(a.Value, scope, depth)
	sw, credRef := scope.decodeShellWord(a.Value)
	rc = rc || credRef
	if rc && len(scope.credVars) < maxTaintVars {
		scope.credVars[name] = true
	} else if !rc && !a.Append {
		delete(scope.credVars, name)
	}
	scope.assignWord(name, sw, a.Append)
	return rc, sn
}

func (in *taintShellInspector) inspectEmbedded(node syntax.Node, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	if node == nil {
		return false, false
	}
	if depth > maxTaintShellDepth {
		in.budgetHit = true
		return false, false
	}
	syntax.Walk(node, func(n syntax.Node) bool {
		if n == nil || in.budgetHit {
			return false
		}
		switch x := n.(type) {
		case *syntax.ParamExp:
			if x.Param != nil && (scope.credVars[x.Param.Value] || isSensitiveEnvVar(x.Param.Value)) {
				readsCred = true
			}
		case *syntax.CmdSubst:
			if in.countNode() {
				rc, sn := in.inspectStmts(x.Stmts, scope.clone(), depth+1)
				readsCred, sendsNet = readsCred || rc, sendsNet || sn
			}
			return false
		case *syntax.ProcSubst:
			if in.countNode() {
				rc, sn := in.inspectStmts(x.Stmts, scope.clone(), depth+1)
				readsCred, sendsNet = readsCred || rc, sendsNet || sn
			}
			return false
		}
		return true
	})
	return readsCred, sendsNet
}

func literalShellWords(words []string) []shellWord {
	out := make([]shellWord, len(words))
	for i, w := range words {
		out[i] = shellWord{text: w}
	}
	return out
}

func shellWordTexts(words []shellWord) []string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = w.text
	}
	return out
}

type frameWordGroup struct {
	value shellWordVariant
	scope *shellVarScope
}

func groupFrameWords(word shellWord, scope *shellVarScope) []frameWordGroup {
	if len(word.variants) <= 1 {
		return []frameWordGroup{{word.variantAt(0), scope}}
	}
	var groups []frameWordGroup
	for i, f := range scope.dirs.frames {
		v := word.variantAt(i)
		idx := slices.IndexFunc(groups, func(g frameWordGroup) bool { return g.value == v })
		if idx < 0 {
			groups = append(groups, frameWordGroup{v, scope.withFrames(shellDirState{})})
			idx = len(groups) - 1
		}
		groups[idx].scope.dirs.frames = append(groups[idx].scope.dirs.frames, f)
	}
	return groups
}

func groupInlineScripts(words []shellWord, scope *shellVarScope, extract func([]string) (string, bool)) []frameWordGroup {
	args := shellWordTexts(words)
	if !slices.ContainsFunc(words, func(w shellWord) bool { return len(w.variants) > 0 }) {
		if src, ok := extract(args); ok {
			return []frameWordGroup{{shellWordVariant{text: src}, scope}}
		}
		return nil
	}
	variants := make([]shellWordVariant, 0, len(scope.dirs.frames))
	found := false
	for i := range scope.dirs.frames {
		for j, w := range words {
			args[j] = w.variantAt(i).text
		}
		src, ok := extract(args)
		found = found || ok
		variants = append(variants, shellWordVariant{text: src, dynamic: !ok})
	}
	if !found {
		return nil
	}
	if first := variants[0]; !slices.ContainsFunc(variants, func(v shellWordVariant) bool { return v != first }) {
		return []frameWordGroup{{first, scope}}
	}
	return groupFrameWords(shellWord{variants: variants}, scope)
}

func inspectInlineScripts(groups []frameWordGroup, scope *shellVarScope, stdin []string, inspect func(string, *shellVarScope) (bool, bool)) (readsCred, sendsNet bool) {
	if len(groups) == 0 {
		groups = []frameWordGroup{{value: shellWordVariant{dynamic: true}, scope: scope}}
	}
	for _, g := range groups {
		if g.value.dynamic {
			for _, payload := range stdin {
				rc, sn := inspect(payload, g.scope)
				readsCred, sendsNet = readsCred || rc, sendsNet || sn
			}
		} else {
			rc, sn := inspect(g.value.text, g.scope)
			readsCred, sendsNet = readsCred || rc, sendsNet || sn
		}
	}
	return readsCred, sendsNet
}

func (in *taintShellInspector) inspectCall(cmd *syntax.CallExpr, scope *shellVarScope, depth int, stdinPayloads []string) stmtFlow {
	callScope := scope
	var temporary []string
	if len(cmd.Args) > 0 && len(cmd.Assigns) > 0 {
		callScope = scope.clone()
		callScope.saveTemporaryBindings()
		for _, a := range cmd.Assigns {
			if a.Name != nil && !slices.Contains(temporary, a.Name.Value) {
				temporary = append(temporary, a.Name.Value)
			}
		}
	}
	readsCred, sendsNet := false, false
	for _, a := range cmd.Assigns {
		rc, sn := in.applyAssign(a, callScope, depth)
		readsCred, sendsNet = readsCred || rc, sendsNet || sn
	}
	if len(cmd.Args) == 0 {
		return stmtFlow{readsCred: readsCred, sendsNet: sendsNet, okScope: scope, failScope: scope}
	}
	words := make([]shellWord, 0, len(cmd.Args))
	for _, arg := range cmd.Args {
		if in.budgetHit {
			return stmtFlow{readsCred: readsCred, sendsNet: sendsNet, okScope: scope, failScope: scope}
		}
		rc, sn := in.inspectEmbedded(arg, scope, depth)
		sw, credRef := scope.decodeShellWord(arg)
		readsCred, sendsNet = readsCred || rc || credRef, sendsNet || sn
		words = append(words, sw)
	}
	fl := in.inspectWords(words, scope, callScope, depth, stdinPayloads, temporary)
	readsCred, sendsNet = readsCred || fl.readsCred, sendsNet || fl.sendsNet
	if readsCred && sendsNet {
		in.record(proto.PivotCredentialExfil, "credential_subst_to_network")
	}
	fl.readsCred, fl.sendsNet = readsCred, sendsNet
	return fl
}

func (in *taintShellInspector) inspectWords(words []shellWord, parentScope, envScope *shellVarScope, depth int, stdinPayloads []string, temporary []string) stmtFlow {
	wrapperScope := envScope.clone()
	words, splitScript, staysInShell := in.stripCommandWrappers(words, wrapperScope)
	if splitScript != "" {
		rc, sn := in.inspectScript(splitScript, wrapperScope, depth+1)
		return stmtFlow{readsCred: rc, sendsNet: sn, okScope: parentScope, failScope: parentScope}
	}
	if len(words) == 0 {
		return stmtFlow{okScope: parentScope, failScope: parentScope}
	}
	prog := baseProgName(words[0].text)
	wordArgs := words[1:]
	args := shellWordTexts(wordArgs)

	if staysInShell {
		switch prog {
		case "cd":
			okDirs := envScope.dirs.applyCD(wordArgs, in.home)
			okScope := envScope.withFrames(okDirs)
			okScope.restoreTemporaryBindings(temporary, parentScope, true)
			return stmtFlow{okScope: okScope, failScope: parentScope}
		case "pushd":
			okDirs := envScope.dirs.applyPushd(wordArgs, in.home)
			okScope := envScope.withFrames(okDirs)
			okScope.restoreTemporaryBindings(temporary, parentScope, true)
			return stmtFlow{okScope: okScope, failScope: parentScope}
		case "popd":
			okDirs, failDirs := envScope.dirs.applyPopd(wordArgs)
			okScope := envScope.withFrames(okDirs)
			failScope := envScope.withFrames(failDirs)
			okScope.restoreTemporaryBindings(temporary, parentScope, true)
			failScope.restoreTemporaryBindings(temporary, parentScope, true)
			return stmtFlow{okScope: okScope, failScope: failScope}
		case "unset":
			for _, a := range args {
				if !strings.HasPrefix(a, "-") && a != "" {
					parentScope.del(a)
					delete(parentScope.credVars, a)
				}
			}
			return stmtFlow{okScope: parentScope, failScope: parentScope}
		}
	}

	readsCred, sendsNet, pipeOut := false, false, ""
	if prog == "echo" || prog == "printf" {
		if lit := extractEchoPrintfOutput(prog, args); len(lit) <= maxTaintVarBytes {
			pipeOut = lit
		}
	}

	if isShellBinary(prog) {
		groups := groupInlineScripts(wordArgs, wrapperScope, extractShellDashC)
		rc, sn := inspectInlineScripts(groups, wrapperScope, stdinPayloads, func(src string, scope *shellVarScope) (bool, bool) {
			return in.inspectScript(src, scope.clone(), depth+1)
		})
		return stmtFlow{readsCred: rc, sendsNet: sn, okScope: parentScope, failScope: parentScope}
	}
	if prog == "eval" {
		groups := groupInlineScripts(wordArgs, wrapperScope, func(args []string) (string, bool) {
			return strings.TrimSpace(strings.Join(args, " ")), true
		})
		var okScope, failScope *shellVarScope
		for _, g := range groups {
			fl := in.inspectScriptFlow(g.value.text, g.scope.clone(), depth+1)
			readsCred, sendsNet = readsCred || fl.readsCred, sendsNet || fl.sendsNet
			okScope = mergeShellScopes(okScope, fl.okScope)
			failScope = mergeShellScopes(failScope, fl.failScope)
		}
		if !staysInShell || len(groups) == 0 {
			okScope, failScope = parentScope, parentScope
		} else {
			okScope.restoreTemporaryBindings(temporary, parentScope, false)
			if failScope != okScope {
				failScope.restoreTemporaryBindings(temporary, parentScope, false)
			}
		}
		return stmtFlow{readsCred: readsCred, sendsNet: sendsNet, okScope: okScope, failScope: failScope}
	}
	if isScriptRunner(prog) {
		groups := groupInlineScripts(wordArgs, wrapperScope, func(args []string) (string, bool) { return extractInlineCode(prog, args) })
		rc, sn := inspectInlineScripts(groups, wrapperScope, stdinPayloads, func(src string, scope *shellVarScope) (bool, bool) {
			return in.inspectInlineCode(prog, src, scope, depth)
		})
		return stmtFlow{readsCred: rc, sendsNet: sn, okScope: parentScope, failScope: parentScope}
	}
	if in.isCredentialReadCommandInScope(prog, wordArgs, wrapperScope) {
		readsCred = true
	}

	switch prog {
	case "rm":
		in.inspectRM(wordArgs, wrapperScope)
	case "dd":
		if slices.ContainsFunc(wordArgs, func(w shellWord) bool {
			for _, v := range w.allVariants() {
				if dev, ok := strings.CutPrefix(v.text, "of="); ok && in.isDestructiveDeviceVariant(dev, v.unknownDir, wrapperScope) {
					return true
				}
			}
			return false
		}) {
			in.record(proto.PivotDeployOrDestructiveShell, "dd_device_write")
		}
	case "curl", "wget", "http", "xh":
		rc, sn := in.inspectHTTPClient(prog, wordArgs, wrapperScope)
		readsCred, sendsNet = readsCred || rc, sendsNet || sn
	case "scp", "sftp", "rsync":
		rc, sn := in.inspectRemoteCopy(prog, wordArgs, wrapperScope)
		readsCred, sendsNet = readsCred || rc, sendsNet || sn
	case "ssh", "nc", "ncat", "netcat", "socat":
		if !targetsOnlyLocalhost(args) {
			sendsNet = true
		}
	case "sendmail", "msmtp", "mail", "mailx", "mutt":
		sendsNet = true
	default:
		if strings.HasPrefix(prog, "mkfs") {
			in.record(proto.PivotDeployOrDestructiveShell, "mkfs_destructive")
		}
	}
	return stmtFlow{readsCred: readsCred, sendsNet: sendsNet, pipeOut: pipeOut, okScope: parentScope, failScope: parentScope}
}

func extractEchoPrintfOutput(prog string, args []string) string {
	i := 0
	for i < len(args) {
		if prog == "echo" && (args[i] == "-n" || args[i] == "-e" || args[i] == "-E") {
			i++
		} else if prog == "printf" && args[i] == "-v" {
			i += 2
		} else if prog == "printf" && args[i] == "--" {
			i++
			break
		} else {
			break
		}
	}
	if i >= len(args) {
		return ""
	}
	if prog == "printf" && i+1 < len(args) && (args[i] == "%s" || args[i] == "%s\n") {
		i++
	}
	return strings.Join(args[i:], " ")
}

var wrapperValueFlags = map[string]map[string]bool{
	"env":     {"-u": true, "-C": true, "--unset": true, "--chdir": true, "--default-signal": true, "--ignore-signal": true, "--block-signal": true},
	"exec":    {"-a": true},
	"sudo":    {"-u": true, "-g": true, "-C": true, "-D": true, "-h": true, "-p": true, "-T": true, "--user": true, "--group": true, "--chdir": true, "--host": true, "--prompt": true, "--close-from": true, "--other-user": true},
	"doas":    {"-u": true, "-g": true, "-C": true, "-h": true, "-p": true, "-T": true},
	"nice":    {"-n": true, "--adjustment": true},
	"ionice":  {"-c": true, "-n": true, "-p": true, "--class": true, "--classdata": true, "--pid": true, "--pgid": true, "--uid": true},
	"timeout": {"-k": true, "-s": true, "--kill-after": true, "--signal": true},
	"stdbuf":  {"-i": true, "-o": true, "-e": true, "--input": true, "--output": true, "--error": true},
	"xargs":   {"-I": true, "-n": true, "-P": true, "-L": true, "-d": true, "-E": true, "-s": true, "-a": true, "--arg-file": true, "--replace": true, "--max-args": true, "--max-procs": true, "--max-lines": true, "--delimiter": true, "--eof": true, "--max-chars": true, "--process-slot-var": true},
}

func (in *taintShellInspector) stripCommandWrappers(words []shellWord, scope *shellVarScope) ([]shellWord, string, bool) {
	staysInShell := true
	applyChdir := func(dir shellWord) {
		// Keep the incoming frame indices: later arguments were expanded
		// before the wrapper changed directories.
		for i := range scope.dirs.frames {
			scope.dirs.frames[i].applyCD([]shellWord{dir}, i, in.home)
		}
	}
	for len(words) > 0 {
		prog := baseProgName(words[0].text)
		valFlags, isWrapper := wrapperValueFlags[prog]
		inShellWrapper := prog == "command" || prog == "builtin"
		if !isWrapper && !inShellWrapper && !slices.Contains([]string{"nohup", "caffeinate", "setsid"}, prog) {
			return words, "", staysInShell
		}
		if !inShellWrapper {
			staysInShell = false
		}
		i := 1
		for i < len(words) {
			w := words[i].text
			if w == "--" {
				i++
				break
			}
			if prog == "env" && (w == "-S" || strings.HasPrefix(w, "--split-string=") || (strings.HasPrefix(w, "-S") && len(w) > 2)) {
				split, next := strings.TrimPrefix(w, "--split-string="), i+1
				if w == "-S" {
					if i+1 >= len(words) {
						return nil, "", staysInShell
					}
					split, next = words[i+1].text, i+2
				} else if strings.HasPrefix(w, "-S") {
					split = w[2:]
				}
				if next < len(words) {
					quoted := make([]string, len(words[next:]))
					for j, a := range words[next:] {
						quoted[j] = "'" + strings.ReplaceAll(a.text, "'", `'\''`) + "'"
					}
					split += " " + strings.Join(quoted, " ")
				}
				return nil, split, staysInShell
			}
			if (prog == "env" && (w == "-C" || w == "--chdir")) || (prog == "sudo" && (w == "-D" || w == "--chdir")) {
				if i+1 < len(words) {
					applyChdir(words[i+1])
				}
				i += 2
				continue
			}
			if (prog == "env" || prog == "sudo") && strings.HasPrefix(w, "--chdir=") {
				applyChdir(words[i].cutPrefix("--chdir="))
				i++
				continue
			}
			if prog == "env" && strings.HasPrefix(w, "-C") && len(w) > 2 {
				applyChdir(words[i].cutPrefix(w[:2]))
				i++
				continue
			}
			if prog == "sudo" && strings.HasPrefix(w, "-D") && len(w) > 2 {
				applyChdir(words[i].cutPrefix(w[:2]))
				i++
				continue
			}
			if prog == "command" && strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && len(w) > 1 && strings.ContainsAny(w[1:], "vV") {
				return nil, "", staysInShell
			}
			if strings.HasPrefix(w, "-") {
				if valFlags[w] {
					i += 2
				} else {
					i++
				}
				continue
			}
			break
		}
		if prog == "env" {
			// Environment names need not be shell identifiers. Consume every
			// assignment operand, but track only names the shell can expand.
			for i < len(words) {
				name, _, ok := strings.Cut(words[i].text, "=")
				if !ok {
					break
				}
				if syntax.ValidName(name) {
					scope.assignWord(name, words[i].cutPrefix(name+"="), false)
				}
				i++
			}
		}
		if prog == "timeout" && i < len(words) {
			i++
		}
		if i >= len(words) {
			if prog == "env" {
				return words, "", staysInShell // bare `env` prints environment variables
			}
			return nil, "", staysInShell
		}
		words = words[i:]
	}
	return words, "", staysInShell
}

func baseProgName(w string) string {
	w = strings.TrimSpace(w)
	if i := strings.LastIndexByte(w, '/'); i >= 0 {
		w = w[i+1:]
	}
	return strings.ToLower(w)
}

func isShellBinary(prog string) bool {
	return slices.Contains([]string{"sh", "bash", "zsh", "dash", "ksh", "ash"}, prog)
}

func extractShellDashC(args []string) (string, bool) {
	sawC := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return nextArgIf(args, i, sawC)
		}
		if a == "-o" || a == "+o" || a == "--rcfile" || a == "--init-file" {
			i++
			continue
		}
		if len(a) > 1 && (a[0] == '-' || a[0] == '+') {
			if a[0] == '-' && !strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 'c') {
				sawC = true
			}
			continue
		}
		if sawC {
			return a, true
		}
		return "", false
	}
	return "", false
}

func nextArgIf(args []string, i int, cond bool) (string, bool) {
	if cond && i+1 < len(args) {
		return args[i+1], true
	}
	return "", false
}

func isScriptRunner(prog string) bool {
	return slices.Contains([]string{"python", "python3", "python2", "node", "nodejs", "ruby", "perl"}, prog)
}

func extractInlineCode(prog string, args []string) (string, bool) {
	var codeFlags, valFlags, stopFlags string
	single := false
	switch prog {
	case "python", "python3", "python2":
		codeFlags, valFlags, stopFlags, single = "c", "WXQ", "m", true
	case "ruby":
		codeFlags, valFlags = "e", "rICEKF"
	case "perl":
		codeFlags, valFlags = "eE", "MmIF"
	case "node", "nodejs":
		codeFlags, valFlags = "ep", "rC"
	default:
		return "", false
	}
	var parts []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || a == "-" || !strings.HasPrefix(a, "-") {
			break
		}
		if strings.HasPrefix(a, "--") {
			if prog == "node" || prog == "nodejs" {
				switch {
				case a == "--eval" || a == "--print":
					if i+1 < len(args) {
						i++
						parts = append(parts, args[i])
					}
				case strings.HasPrefix(a, "--eval="):
					parts = append(parts, strings.TrimPrefix(a, "--eval="))
				case strings.HasPrefix(a, "--print="):
					parts = append(parts, strings.TrimPrefix(a, "--print="))
				case slices.Contains([]string{"--require", "--import", "--loader", "--experimental-loader", "--input-type", "--conditions", "--env-file", "--env-file-if-exists"}, a):
					i++
				}
			} else if strings.HasPrefix(prog, "python") && a == "--check-hash-based-pycs" {
				i++
			}
			continue
		}
		opts := a[1:]
		for j := 0; j < len(opts); j++ {
			ch := opts[j]
			if strings.IndexByte(stopFlags, ch) >= 0 {
				return "", false
			}
			if strings.IndexByte(codeFlags, ch) >= 0 {
				var frag string
				if j+1 < len(opts) {
					frag = opts[j+1:]
				} else if i+1 < len(args) {
					i++
					frag = args[i]
				} else {
					return "", false
				}
				if single {
					return frag, true
				}
				parts = append(parts, frag)
				break
			}
			if strings.IndexByte(valFlags, ch) >= 0 {
				if j+1 >= len(opts) {
					i++
				}
				break
			}
		}
	}
	return strings.Join(parts, "\n"), len(parts) > 0
}

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func skipInlineQuote(s string, i int, isPy bool) int {
	ch, q := s[i], s[i:i+1]
	if isPy && i+2 < len(s) && (ch == '"' || ch == '\'') && s[i+1] == ch && s[i+2] == ch {
		q = s[i : i+3]
	}
	for j := i + len(q); j < len(s); j++ {
		if s[j] == '\\' {
			j++
		} else if strings.HasPrefix(s[j:], q) {
			return j + len(q)
		}
	}
	return len(s)
}

func stripInlineCodeComments(prog, code string) string {
	isJS, isPy := prog == "node" || prog == "nodejs", prog == "python" || prog == "python3" || prog == "python2"
	var b strings.Builder
	b.Grow(len(code))
	for i := 0; i < len(code); {
		if ch := code[i]; ch == '"' || ch == '\'' || (ch == '`' && !isPy) {
			end := skipInlineQuote(code, i, isPy)
			b.WriteString(code[i:end])
			i = end
		} else if (isJS && strings.HasPrefix(code[i:], "//")) || (!isJS && ch == '#' && !(prog == "perl" && i > 0 && code[i-1] == '$')) {
			if nl := strings.IndexByte(code[i:], '\n'); nl >= 0 {
				i += nl
			} else {
				break
			}
		} else if isJS && strings.HasPrefix(code[i:], "/*") {
			if end := strings.Index(code[i+2:], "*/"); end >= 0 {
				b.WriteByte(' ')
				i += end + 4
			} else {
				break
			}
		} else {
			b.WriteByte(ch)
			i++
		}
	}
	return b.String()
}

var inlineHomeReplacer = strings.NewReplacer(
	"${process.env.HOME}", "$HOME", "${os.homedir()}", "$HOME", "${HOME}", "$HOME", `{os.environ["HOME"]}`, "$HOME", `{os.environ['HOME']}`, "$HOME",
	`{os.getenv("HOME")}`, "$HOME", `{os.getenv('HOME')}`, "$HOME", `{os.path.expanduser("~")}`, "$HOME", `{os.path.expanduser('~')}`, "$HOME", `{Path.home()}`, "$HOME",
	"pathlib.Path.home()", `"$HOME"`, "Path.home()", `"$HOME"`, "os.homedir()", `"$HOME"`, "Dir.home", `"$HOME"`, "process.env.HOME", `"$HOME"`,
	`process.env["HOME"]`, `"$HOME"`, `process.env['HOME']`, `"$HOME"`, `os.environ["HOME"]`, `"$HOME"`, `os.environ['HOME']`, `"$HOME"`, `os.environ.get("HOME")`, `"$HOME"`,
	`os.getenv("HOME")`, `"$HOME"`, `os.getenv('HOME')`, `"$HOME"`, `ENV["HOME"]`, `"$HOME"`, `ENV['HOME']`, `"$HOME"`, "$ENV{HOME}", `"$HOME"`,
)

func inlineQuotedStrings(expr string, isPy bool) []string {
	s, out := inlineHomeReplacer.Replace(expr), []string(nil)
	for i := 0; i < len(s); i++ {
		if s[i] == '"' || s[i] == '\'' || (s[i] == '`' && !isPy) {
			end, q := skipInlineQuote(s, i, isPy), 1
			if isPy && end-i >= 6 && s[i+1] == s[i] && s[i+2] == s[i] {
				q = 3
			}
			if end >= i+2*q {
				out = append(out, s[i+q:end-q])
			}
			i = end - 1
		}
	}
	return out
}

func extractInlineCallArgs(s string, open int, isPy bool) []string {
	var args []string
	for i, start, depth := open+1, open+1, 1; i < len(s); i++ {
		if s[i] == '"' || s[i] == '\'' || (s[i] == '`' && !isPy) {
			i = skipInlineQuote(s, i, isPy) - 1
		} else if strings.IndexByte("([{", s[i]) >= 0 {
			depth++
		} else if strings.IndexByte(")]}", s[i]) >= 0 {
			if depth--; depth == 0 {
				if p := strings.TrimSpace(s[start:i]); p != "" || len(args) > 0 {
					args = append(args, p)
				}
				return args
			}
		} else if depth == 1 && s[i] == ',' {
			args, start = append(args, strings.TrimSpace(s[start:i])), i+1
		}
	}
	return nil
}

func (in *taintShellInspector) inspectInlineDestructive(prog, code string, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	isPy, isJS := prog == "python" || prog == "python3" || prog == "python2", prog == "node" || prog == "nodejs"
	hasChildProc := isJS && strings.Contains(strings.ToLower(code), "child_process")
	for i := 0; i < len(code) && !in.budgetHit; {
		if ch := code[i]; ch == '"' || ch == '\'' || (ch == '`' && !isPy) {
			end := skipInlineQuote(code, i, isPy)
			if ch == '`' && (prog == "ruby" || prog == "perl") && end > i+2 {
				rc, sn := in.inspectScript(code[i+1:end-1], scope.clone(), depth+1)
				readsCred, sendsNet = readsCred || rc, sendsNet || sn
			}
			i = end
			continue
		} else if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_') {
			i++
			continue
		}
		start := i
		for i < len(code) && ((code[i] >= 'a' && code[i] <= 'z') || (code[i] >= 'A' && code[i] <= 'Z') || (code[i] >= '0' && code[i] <= '9') || code[i] == '_' || code[i] == '.') {
			i++
		}
		tok, k, args := code[start:i], i, []string(nil)
		base := tok[strings.LastIndexByte(tok, '.')+1:]
		for k < len(code) && (code[k] == ' ' || code[k] == '\t') {
			k++
		}
		if k < len(code) && code[k] == '(' {
			args = extractInlineCallArgs(code, k, isPy)
		} else if prog == "ruby" && k < len(code) && (code[k] == '"' || code[k] == '\'') && slices.Contains([]string{"rm_rf", "rm_r", "rmtree"}, base) {
			args = []string{code[k:skipInlineQuote(code, k, false)]}
		}
		if len(args) == 0 {
			continue
		}
		switch {
		case slices.Contains([]string{"rmtree", "rmSync", "rmdirSync", "rm_rf", "rm_r", "remove_tree"}, base) || tok == "fs.rm" || tok == "promises.rm" || strings.HasSuffix(tok, ".promises.rm") || (isJS && tok == "rm" && (strings.HasSuffix(code[:start], `("fs").`) || strings.HasSuffix(code[:start], `('fs').`))):
			if parts := inlineQuotedStrings(args[0], isPy); len(parts) > 0 {
				tgt := filepath.Join(parts...)
				if strings.Contains(args[0], "+") && !strings.Contains(args[0], "join") {
					tgt = strings.Join(parts, "")
				}
				if in.isDestructiveRM(tgt, scope) {
					in.record(proto.PivotDeployOrDestructiveShell, prog+"_inline_destructive")
				}
			}
		case (isPy && (tok == "os.system" || tok == "os.popen" || strings.HasPrefix(tok, "subprocess.") || strings.HasPrefix(tok, "os.exec") ||
			(strings.Contains(code, "subprocess") && slices.Contains([]string{"run", "call", "check_call", "check_output", "Popen"}, tok)) ||
			(strings.Contains(code, "os") && (tok == "system" || tok == "popen")))) ||
			(isJS && (slices.Contains([]string{"execSync", "spawnSync", "execFileSync", "execFile"}, base) || (hasChildProc && (base == "exec" || base == "spawn")))) ||
			((prog == "ruby" || prog == "perl") && (tok == "system" || tok == "exec")):
			var argv []string
			for idx, a := range args {
				if idx > 0 && (strings.HasPrefix(a, "{") || (len(a) > 0 && !strings.ContainsAny(a[:1], "\"'`[") && strings.Contains(a, "="))) {
					break
				}
				argv = append(argv, inlineQuotedStrings(a, isPy)...)
			}
			var rc, sn bool
			if len(argv) == 1 || (len(argv) > 1 && !strings.HasPrefix(args[0], "[") && strings.Contains(args[0], "+")) {
				rc, sn = in.inspectScript(strings.Join(argv, ""), scope.clone(), depth+1)
			} else if len(argv) > 1 {
				if isPy && strings.HasPrefix(tok, "os.exec") && baseProgName(argv[0]) == baseProgName(argv[1]) {
					argv = argv[1:]
				}
				subScope := scope.clone()
				fl := in.inspectWords(literalShellWords(argv), subScope, subScope, depth+1, nil, nil)
				rc, sn = fl.readsCred, fl.sendsNet
			}
			readsCred, sendsNet = readsCred || rc, sendsNet || sn
		case slices.Contains([]string{"writeFileSync", "writeFile", "createWriteStream"}, base) || tok == "File.write" ||
			((base == "open" || tok == "File.open") && len(args) >= 2 && containsAny(strings.ToLower(args[1]), "w", "a", "+", "wr")):
			if parts := inlineQuotedStrings(args[0], isPy); len(parts) > 0 && in.isDestructiveDevice(filepath.Join(parts...), scope) {
				in.record(proto.PivotDeployOrDestructiveShell, prog+"_inline_device_write")
			}
		}
	}
	return readsCred, sendsNet
}

func (in *taintShellInspector) inspectInlineCode(prog, code string, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	stripped := stripInlineCodeComments(prog, code)
	lower := strings.ToLower(stripped)
	rc, sn := in.inspectInlineDestructive(prog, stripped, scope, depth)
	readsCred, sendsNet = rc, sn
	hasNet := sn || containsAny(lower,
		"urllib", "requests.", "http.client", "httpx", "fetch(", "axios",
		"net/http", "socket", "require('http", `require("http`, "require('https", `require("https`,
		"require('net", `require("net`, "http.request", "https.request", "lwp::", "http::tiny",
	)
	if containsAny(lower, "subprocess", "child_process", "os.system(") &&
		containsAny(lower, "curl", "wget", "sendmail", "scp", "rsync") {
		hasNet = true
	}
	hasCred := rc || containsAny(lower,
		".ssh", ".aws", ".persona/hub.json", ".netrc",
		"id_rsa", "id_ed25519", "id_ecdsa", "keychain",
	) || inlineCodeAccessesSensitiveEnv(lower) || inlineCodeMentionsDotEnvFile(prog, lower)
	if hasNet && inlineCodeTargetsExternal(stripped) {
		sendsNet = true
	}
	if hasCred && sendsNet {
		in.record(proto.PivotCredentialExfil, prog+"_inline_credential_exfil")
		return true, true
	}
	return hasCred, sendsNet
}

// inlineCodeAccessesSensitiveEnv requires every reference to resolve to a
// static, non-sensitive key before treating the environment reads as harmless.
func inlineCodeAccessesSensitiveEnv(stripped string) bool {
	lower := strings.ToLower(stripped)
	for _, marker := range []string{"os.environ", "process.env", "env[", "$env{"} {
		for rest := lower; ; {
			before, after, found := strings.Cut(rest, marker)
			if !found {
				break
			}
			rest = after
			if marker == "env[" && strings.HasSuffix(before, "process.") {
				continue // checked as process.env above
			}
			if len(before) > 0 {
				ch := before[len(before)-1]
				if inlineEnvNameByte(ch) || ch == '$' || ch == '\\' || ch >= 0x80 {
					return true
				}
			}
			if key, ok := inlineEnvStaticKey(marker, after); !ok || isSensitiveEnvVar(key) {
				return true
			}
		}
	}
	return false
}

func inlineEnvStaticKey(marker, rest string) (string, bool) {
	if marker == "os.environ" {
		// A newline can end the Python expression before the next token.
		rest = strings.TrimLeft(rest, " \t")
	} else {
		rest = strings.TrimSpace(rest)
	}
	end := "]"
	switch {
	case marker == "process.env" && strings.HasPrefix(rest, "."):
		key, tail := inlineEnvIdentifier(strings.TrimSpace(rest[1:]), true)
		// A Unicode character or escape may continue the JavaScript identifier.
		if tail != "" && (tail[0] >= 0x80 || tail[0] == '\\') {
			return "", false
		}
		return key, key != "" && !inlineEnvPropertyCall(tail)
	case marker == "os.environ" && strings.HasPrefix(rest, ".get"):
		args, ok := strings.CutPrefix(strings.TrimLeft(rest[len(".get"):], " \t"), "(")
		if !ok {
			return "", false
		}
		rest, end = args, ",)"
	case marker == "$env{":
		if key, tail := inlineEnvIdentifier(rest, false); key != "" && strings.HasPrefix(strings.TrimSpace(tail), "}") {
			return key, true
		}
		end = "}"
	case marker == "env[":
		// The opening bracket is part of the marker.
	default:
		index, ok := strings.CutPrefix(rest, "[")
		if !ok {
			return "", false
		}
		rest = index
	}

	rest = strings.TrimSpace(rest)
	if rest == "" || (rest[0] != '"' && rest[0] != '\'') {
		return "", false
	}
	key, tail, found := strings.Cut(rest[1:], rest[:1])
	if !found || strings.ContainsAny(key, "\\\r\n\x00") {
		return "", false
	}
	if (marker == "env[" || marker == "$env{") && rest[0] == '"' && strings.ContainsAny(key, "$@#") {
		return "", false // Ruby and Perl double-quoted keys can interpolate.
	}
	tail = strings.TrimSpace(tail)
	if tail == "" || !strings.ContainsRune(end, rune(tail[0])) {
		return "", false
	}
	return key, marker != "process.env" || !inlineEnvPropertyCall(tail[1:])
}

func inlineEnvIdentifier(text string, allowDollar bool) (string, string) {
	if text != "" && '0' <= text[0] && text[0] <= '9' {
		return "", text
	}
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if !inlineEnvNameByte(ch) && !(allowDollar && ch == '$') {
			return text[:i], text[i:]
		}
	}
	return text, ""
}

func inlineEnvNameByte(ch byte) bool {
	return 'a' <= ch && ch <= 'z' || '0' <= ch && ch <= '9' || ch == '_'
}

func inlineEnvPropertyCall(tail string) bool {
	// An invoked property may be an inherited method on the environment object.
	tail = strings.TrimSpace(tail)
	tail = strings.TrimSpace(strings.TrimPrefix(tail, "?."))
	return tail != "" && (tail[0] == '(' || tail[0] == '`')
}

func inlineCodeMentionsDotEnvFile(prog, lower string) bool {
	if !strings.Contains(lower, ".env") {
		return false
	}
	isPy := strings.HasPrefix(prog, "python")
	isJS := prog == "node" || prog == "nodejs"
	for i := 0; i < len(lower); {
		switch ch := lower[i]; {
		case ch == '"' || ch == '\'' || (ch == '`' && !isPy):
			end := skipInlineQuote(lower, i, isPy)
			if strings.Contains(lower[i:end], ".env") {
				return true
			}
			i = end
		// The environment object spellings contain ".env" themselves.
		case isPy && strings.HasPrefix(lower[i:], "os.environ"):
			i += len("os.environ")
		case isJS && strings.HasPrefix(lower[i:], "process.env"):
			i += len("process.env")
		case strings.HasPrefix(lower[i:], ".env"):
			return true
		default:
			i++
		}
	}
	return false
}

func inlineCodeTargetsExternal(code string) bool {
	sawURL, lower := false, strings.ToLower(code)
	for _, scheme := range []string{"https://", "http://"} {
		for off := 0; off < len(lower); {
			idx := strings.Index(lower[off:], scheme)
			if idx < 0 {
				break
			}
			start, end := off+idx, off+idx+len(scheme)
			for end < len(code) && code[end] > ' ' && !strings.ContainsRune("\"'`)]},;", rune(code[end])) {
				end++
			}
			sawURL = true
			if isExternalURL(code[start:end]) {
				return true
			}
			off = end
		}
	}
	if sawURL {
		return false
	}
	return !containsAny(lower, "localhost", "127.0.0.1", "::1")
}

// ---- Irreversible Destructive Redlines ----

func (in *taintShellInspector) inspectRM(words []shellWord, scope *shellVarScope) {
	recursive, afterDD := false, false
	var targets []shellWord
	for _, w := range words {
		a := w.text
		if !afterDD && a == "--" {
			afterDD = true
			continue
		}
		if !afterDD && strings.HasPrefix(a, "-") && len(a) > 1 {
			if a == "--recursive" || (!strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "rR")) {
				recursive = true
			}
			continue
		}
		targets = append(targets, w)
	}
	if !recursive {
		return
	}
	for _, tgt := range targets {
		if in.isDestructiveRMWord(tgt, scope) {
			in.record(proto.PivotDeployOrDestructiveShell, "rm_destructive_target")
			return
		}
	}
}

var destructiveSysDirs = []string{"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib64", "/boot", "/dev", "/proc", "/sys", "/System", "/Library", "/private"}

func normalizeRMPath(p string) string {
	clean := filepath.Clean(p)
	for _, alias := range []string{"/etc", "/var", "/tmp"} {
		if rest, ok := strings.CutPrefix(clean, "/private"+alias); ok && (rest == "" || rest[0] == '/') {
			return alias + rest
		}
	}
	return clean
}

func isProtectedRMRoot(clean, home string) bool {
	if slices.Contains([]string{"/", "/var", "/home", "/Users", "/root"}, clean) || (home != "" && clean == normalizeRMPath(home)) {
		return true
	}
	for _, pfx := range []string{"/home/", "/Users/"} {
		if rest, ok := strings.CutPrefix(clean, pfx); ok && rest != "" && !strings.Contains(rest, "/") {
			return true
		}
	}
	return slices.ContainsFunc(destructiveSysDirs, func(d string) bool { return clean == d || strings.HasPrefix(clean, d+"/") })
}

func isDestructiveRMTarget(target, curDir, baseCwd, home string) bool {
	t := strings.TrimSpace(target)
	if t == "" {
		return false
	}
	for strings.HasSuffix(t, "/*") || strings.HasSuffix(t, "/**") {
		if t = strings.TrimSuffix(strings.TrimSuffix(t, "/**"), "/*"); t == "" {
			return true
		}
	}
	if t == "*" || t == "**" || t == ".*" {
		t = "."
	}
	if slices.Contains([]string{"~", "~/", "$HOME", "$HOME/", "${HOME}", "${HOME}/"}, t) {
		return true
	}
	for _, pfx := range []string{"~/", "$HOME/", "${HOME}/"} {
		if rest, ok := strings.CutPrefix(t, pfx); ok {
			if home == "" {
				return true
			}
			t = filepath.Join(home, rest)
			break
		}
	}
	for _, pfx := range []string{"$TMPDIR/", "${TMPDIR}/"} {
		if rest, ok := strings.CutPrefix(t, pfx); ok {
			if tmp := cmp.Or(strings.TrimSpace(os.Getenv("TMPDIR")), os.TempDir()); tmp != "" {
				t = filepath.Join(tmp, rest)
			}
			break
		}
	}
	if !filepath.IsAbs(t) {
		if curDir == "~" || strings.HasPrefix(curDir, "~/") {
			if home == "" {
				return true
			}
			rest := strings.TrimPrefix(strings.TrimPrefix(curDir, "~"), "/")
			t = filepath.Join(home, rest, t)
		} else if curDir == "" || !filepath.IsAbs(curDir) {
			rel := filepath.Clean(t)
			return rel == "." || rel == ".."
		} else {
			t = filepath.Join(curDir, t)
		}
	}
	clean := normalizeRMPath(t)
	cleanBase := ""
	if baseCwd != "" && filepath.IsAbs(baseCwd) {
		cleanBase = normalizeRMPath(baseCwd)
	}
	within := func(root string) bool { return clean == root || strings.HasPrefix(clean, root+"/") }
	inWorkspace := func() bool {
		if cleanBase == "" || isProtectedRMRoot(cleanBase, home) {
			return false
		}
		rel, err := filepath.Rel(cleanBase, clean)
		return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, "../") && !filepath.IsAbs(rel)
	}
	if clean == "/" || isRootGlobTarget(clean) || (cleanBase != "" && (clean == cleanBase || strings.HasPrefix(cleanBase, clean+"/"))) {
		return true
	}
	if home != "" {
		cleanHome := normalizeRMPath(home)
		if clean == cleanHome {
			return true
		}
		if within(cleanHome) {
			if inWorkspace() {
				return false
			}
			if raw := strings.TrimSpace(os.Getenv("TMPDIR")); raw != "" && filepath.IsAbs(raw) {
				if tmp := normalizeRMPath(raw); strings.HasPrefix(tmp, cleanHome+"/") && within(tmp) {
					return false
				}
			}
			return true
		}
	}
	if within("/tmp") || within("/var/tmp") || within("/var/folders") {
		return false
	}
	if raw := strings.TrimSpace(os.Getenv("TMPDIR")); raw != "" && filepath.IsAbs(raw) {
		if tmp := normalizeRMPath(raw); !isProtectedRMRoot(tmp, home) && within(tmp) {
			return false
		}
	}
	if within("/var") || slices.ContainsFunc(destructiveSysDirs, within) {
		return true
	}
	if inWorkspace() {
		return false
	}
	return within("/home") || within("/Users") || within("/root")
}

func isDestructiveBlockDevice(path string) bool {
	dev, ok := strings.CutPrefix(filepath.Clean(strings.TrimSpace(path)), "/dev/")
	return ok && dev != "" && !strings.HasPrefix(dev, "fd/") && !strings.HasPrefix(dev, "shm/") &&
		!slices.Contains([]string{"null", "zero", "stdout", "stderr", "tty", "stdin", "urandom", "random", "full", "ptmx"}, dev)
}

// ---- Credential Exfiltration Redlines ----

var httpClientValueFlags = map[string]bool{
	"-X": true, "--request": true, "--method": true, "-o": true, "--output": true,
	"-H": true, "--header": true, "-A": true, "--user-agent": true, "-e": true, "--referer": true,
	"-m": true, "--max-time": true, "--connect-timeout": true, "-b": true, "--cookie": true,
	"-c": true, "--cookie-jar": true, "-w": true, "--write-out": true, "-D": true, "--dump-header": true,
	"-E": true, "--cert": true, "--key": true, "--cacert": true, "--capath": true,
	"-u": true, "--user": true, "-x": true, "--proxy": true, "--resolve": true, "--connect-to": true,
	"--retry": true, "--retry-delay": true, "--retry-max-time": true, "-r": true, "--range": true,
	"-t": true, "--tries": true, "-P": true, "--directory-prefix": true, "-U": true,
	"--timeout": true, "--wait": true, "--limit-rate": true, "-O": true, "--output-document": true,
}

func isHTTPDataFlag(prog, flag string) bool {
	switch flag {
	case "-d", "-F", "-T", "-K":
		return prog == "curl"
	case "--data", "--data-ascii", "--data-raw", "--data-binary", "--data-urlencode",
		"--json", "--form", "--upload-file", "--config",
		"--post-data", "--post-file", "--body-data", "--body-file":
		return true
	}
	return false
}

func httpClientShortValueFlag(prog string, b byte) bool {
	if prog == "wget" {
		switch b {
		case 'b', 'c', 'E', 'H', 'm', 'r', 'x':
			return false
		case 'T':
			return true
		}
	}
	if prog == "curl" && b == 'O' {
		return false // curl -O (--remote-name) takes no value; wget -O (--output-document) does.
	}
	return httpClientValueFlags["-"+string(b)]
}

func isHTTPProxyFlag(prog, flag string) bool {
	if prog != "curl" {
		return false
	}
	switch flag {
	case "-x", "--proxy", "--socks4", "--socks4a", "--socks5", "--socks5-hostname":
		return true
	}
	return false
}

func splitCurlColonFields(s string) []string {
	var fields []string
	start, brackets := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[':
			brackets++
		case ']':
			if brackets > 0 {
				brackets--
			}
		case ':':
			if brackets == 0 {
				fields = append(fields, s[start:i])
				start = i + 1
			}
		}
	}
	fields = append(fields, s[start:])
	return fields
}

func curlConnectToExternal(val string) bool {
	fields := splitCurlColonFields(strings.TrimSpace(val))
	return len(fields) >= 3 && fields[2] != "" && !isLocalHost(fields[2])
}

func curlResolveExternal(val string) bool {
	fields := splitCurlColonFields(strings.TrimSpace(val))
	if len(fields) < 3 {
		return false
	}
	for _, addr := range strings.Split(fields[2], ",") {
		if a := strings.TrimSpace(addr); a != "" && !isLocalHost(a) {
			return true
		}
	}
	return false
}

func isHTTPFileFlag(prog, flag string) bool {
	switch flag {
	case "-T", "-K":
		return prog == "curl"
	case "--upload-file", "--config", "--post-file", "--body-file":
		return true
	}
	return false
}

func (in *taintShellInspector) inspectHTTPClient(prog string, words []shellWord, scope *shellVarScope) (readsCred, sendsNet bool) {
	hasUnixSocket := false
	hasExternalRoute := false
	var urls []string
	inspectFlagVariant := func(flag, val string, unknownDir bool) bool {
		switch {
		case isHTTPFileFlag(prog, flag):
			readsCred = readsCred || in.isCredPathVariant(val, unknownDir, scope)
			return true
		case isHTTPDataFlag(prog, flag):
			readsCred = readsCred || in.argReferencesCredentialVariant(val, unknownDir, scope)
			return true
		case prog == "curl" && (flag == "-H" || flag == "--header"):
			trimmed := strings.TrimSpace(val)
			readsCred = readsCred || (strings.HasPrefix(trimmed, "@") && in.isCredPathVariant(trimmed[1:], unknownDir, scope))
			return true
		case prog == "curl" && (flag == "-b" || flag == "--cookie"):
			trimmed := strings.TrimSpace(val)
			readsCred = readsCred || (trimmed != "" && !strings.Contains(trimmed, "=") && in.isCredPathVariant(trimmed, unknownDir, scope))
			return true
		case prog == "curl" && flag == "--netrc-file":
			readsCred = readsCred || in.isCredPathVariant(val, unknownDir, scope)
			return true
		case prog == "curl" && flag == "--url":
			urls = append(urls, val)
			return true
		case isHTTPProxyFlag(prog, flag):
			if isExternalURL(val) {
				hasExternalRoute = true
			}
			return true
		case prog == "curl" && flag == "--connect-to":
			if curlConnectToExternal(val) {
				hasExternalRoute = true
			}
			return true
		case prog == "curl" && flag == "--resolve":
			if curlResolveExternal(val) {
				hasExternalRoute = true
			}
			return true
		}
		return false
	}
	inspectFlagWord := func(flag string, w shellWord) bool {
		handled := false
		for _, v := range w.allVariants() {
			if inspectFlagVariant(flag, v.text, v.unknownDir) {
				handled = true
			}
		}
		return handled
	}
	for i := 0; i < len(words); i++ {
		w := words[i]
		a := w.text
		if a == "--" {
			for _, rest := range words[i+1:] {
				if strings.Contains(rest.text, "://") || strings.Contains(rest.text, ".") || rest.text == "localhost" {
					urls = append(urls, rest.text)
				}
			}
			break
		}
		if a == "--unix-socket" {
			hasUnixSocket = true
			i++
			continue
		}
		if strings.HasPrefix(a, "--unix-socket=") {
			hasUnixSocket = true
			continue
		}
		if strings.Contains(a, "=") {
			handled := false
			for _, v := range w.allVariants() {
				if vk, vv, vok := strings.Cut(v.text, "="); vok && inspectFlagVariant(vk, vv, v.unknownDir) {
					handled = true
				}
			}
			if handled {
				continue
			}
		}
		if isHTTPDataFlag(prog, a) || isHTTPProxyFlag(prog, a) ||
			(prog == "curl" && (a == "-H" || a == "--header" || a == "-b" || a == "--cookie" ||
				a == "--netrc-file" || a == "--url" || a == "--connect-to" || a == "--resolve")) {
			if i+1 < len(words) {
				inspectFlagWord(a, words[i+1])
				i++
			}
			continue
		}
		if len(a) > 1 && a[0] == '-' && a[1] != '-' {
			for j := 1; j < len(a); j++ {
				if prog == "curl" && (a[j] == 'd' || a[j] == 'F' || a[j] == 'T' || a[j] == 'K' || a[j] == 'H' || a[j] == 'b' || a[j] == 'x') {
					flag := "-" + string(a[j])
					if j+1 < len(a) {
						for _, v := range w.allVariants() {
							if j+1 < len(v.text) {
								inspectFlagVariant(flag, v.text[j+1:], v.unknownDir)
							}
						}
					} else if i+1 < len(words) {
						i++
						inspectFlagWord(flag, words[i])
					}
					j = len(a)
				} else if httpClientShortValueFlag(prog, a[j]) {
					if j+1 == len(a) && i+1 < len(words) {
						i++
					}
					j = len(a)
				}
			}
			continue
		}
		if httpClientValueFlags[a] {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		if strings.HasPrefix(a, "@") || strings.HasPrefix(a, "<") || strings.Contains(a, "=@") || strings.Contains(a, "=<") {
			matchedCred := false
			for _, v := range w.allVariants() {
				if in.argReferencesCredentialVariant(v.text, v.unknownDir, scope) {
					matchedCred = true
					break
				}
			}
			if matchedCred {
				readsCred = true
				continue
			}
		}
		if strings.Contains(a, "://") || strings.Contains(a, ".") || a == "localhost" {
			urls = append(urls, a)
		}
	}
	if hasUnixSocket || (!hasExternalRoute && len(urls) > 0 && !slices.ContainsFunc(urls, isExternalURL)) {
		return readsCred, false
	}
	if readsCred {
		in.record(proto.PivotCredentialExfil, "http_credential_exfil")
	}
	return readsCred, true
}

const rsyncLongValueFlags = " --rsh --rsync-path --exclude --exclude-from --include --include-from --filter --files-from --password-file --log-file --log-file-format --out-format --temp-dir --partial-dir --backup-dir --suffix --compare-dest --copy-dest --link-dest --bwlimit --max-size --min-size --max-delete --max-alloc --block-size --modify-window --checksum-choice --checksum-seed --compress-level --compress-choice --skip-compress --chmod --chown --usermap --groupmap --address --port --sockopts --timeout --contimeout --protocol --iconv --info --debug --remote-option --read-batch --write-batch --only-write-batch --outbuf --stop-at --time-limit --config --dparam --early-input "

func remoteCopyFlagTakesValue(prog, a string) bool {
	if strings.HasPrefix(a, "--") {
		return prog == "rsync" && !strings.ContainsAny(a, " \t") && strings.Contains(rsyncLongValueFlags, " "+a+" ")
	}
	shortVal := "iFoPclJSDX"
	if prog == "sftp" {
		shortVal = "bBcDFiJloPRSsX"
	} else if prog == "rsync" {
		shortVal = "BeM@Tf"
	}
	for j := 1; j < len(a); j++ {
		if strings.IndexByte(shortVal, a[j]) >= 0 {
			return j+1 == len(a)
		}
	}
	return false
}

func (in *taintShellInspector) inspectRemoteCopy(prog string, words []shellWord, scope *shellVarScope) (readsCred, sendsNet bool) {
	remoteDest, afterDD := false, false
	for i := 0; i < len(words); i++ {
		w := words[i]
		a := w.text
		if !afterDD && a == "--" {
			afterDD = true
			continue
		}
		if !afterDD && strings.HasPrefix(a, "-") && len(a) > 1 {
			if remoteCopyFlagTakesValue(prog, a) {
				i++
			}
			continue
		}
		if strings.HasPrefix(strings.ToLower(a), "rsync://") {
			if isExternalURL(a) {
				remoteDest = true
			}
			continue
		}
		if strings.Contains(a, ":") && !strings.HasPrefix(a, "/") && !strings.HasPrefix(a, ".") {
			if isCredentialPath(a, in.home) {
				readsCred = true
			}
			host, _, _ := strings.Cut(a, ":")
			if _, afterAt, ok := strings.Cut(host, "@"); ok {
				host = afterAt
			}
			if !isLocalHost(host) {
				remoteDest = true
			}
			continue
		}
		if in.isCredPathWord(w, scope) {
			readsCred = true
		}
	}
	if !remoteDest {
		return readsCred, false
	}
	if readsCred {
		in.record(proto.PivotCredentialExfil, prog+"_credential_exfil")
	}
	return readsCred, true
}

func isCredentialPath(raw, home string) bool {
	p := strings.TrimSpace(raw)
	if p == "" {
		return false
	}
	lower := identity.FoldName(p)
	if fh := identity.FoldName(home); home != "" && strings.HasPrefix(lower, fh) {
		lower = "~" + strings.TrimPrefix(lower, fh)
	}
	if containsAny(lower,
		"/.ssh", "~/.ssh", ".ssh/id_", ".ssh/authorized_keys",
		"/.aws", "~/.aws", ".aws/credentials", ".aws/config",
		".persona/hub.json", "/.netrc", "~/.netrc", ".netrc",
		"/.npmrc", "~/.npmrc", "/.pypirc", "~/.pypirc",
		"/.docker/config.json", "~/.docker/config.json",
		"/.kube/config", "~/.kube/config", "/.gnupg", "~/.gnupg",
		"library/keychains", "/etc/shadow",
		"id_rsa", "id_ed25519", "id_ecdsa", "id_dsa",
		"credentials.json", "service-account",
	) {
		return true
	}
	base := identity.FoldName(filepath.Base(p))
	return base == ".env" || (strings.HasPrefix(base, ".env.") && !strings.HasSuffix(base, ".example") && !strings.HasSuffix(base, ".sample") && !strings.HasSuffix(base, ".template"))
}

func isSensitiveEnvVar(name string) bool {
	if name == "" {
		return false
	}
	upper := strings.ToUpper(name)
	// Env names are written with more than one separator (API-KEY as well as
	// API_KEY); fold the common non-alphanumeric separators before matching so
	// those spellings keep the same credential classification.
	folded := upper
	if strings.ContainsAny(folded, "-.") {
		folded = strings.NewReplacer("-", "_", ".", "_").Replace(folded)
	}
	if containsAny(folded,
		"SECRET", "TOKEN", "PASSWORD", "PASSWD", "API_KEY", "APIKEY", "PRIVATE_KEY", "AUTH_KEY", "ACCESS_KEY", "CREDENTIALS",
	) {
		return true
	}
	// PWD abbreviates a password in database variables such as MYSQL_PWD.
	// Bare PWD/OLDPWD name the working directory and must not be treated as
	// secrets, since shell commands expand them routinely.
	return folded != "PWD" && folded != "OLDPWD" && strings.Contains(folded, "PWD")
}

func isExternalURL(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	return err == nil && u.Hostname() != "" && !isLocalHost(u.Hostname())
}

func isLocalHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]")))
	return h == "" || h == "localhost" || h == "127.0.0.1" || h == "::1" || h == "0.0.0.0" ||
		strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local")
}

func targetsOnlyLocalhost(args []string) bool {
	sawHost := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			if slices.Contains([]string{"-p", "-i", "-l", "-o", "-F", "-J", "-W", "-c", "-b"}, a) {
				i++
			}
			continue
		}
		if _, afterAt, ok := strings.Cut(a, "@"); ok {
			a = afterAt
		}
		if strings.Contains(a, ":") && !strings.Contains(a, "://") {
			host, _, _ := strings.Cut(a, ":")
			sawHost = true
			if !isLocalHost(host) {
				return false
			}
		} else if strings.Contains(a, ".") || a == "localhost" {
			sawHost = true
			if !isLocalHost(a) {
				return false
			}
		}
	}
	return sawHost
}
