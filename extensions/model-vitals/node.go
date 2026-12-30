package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

// nodeWorker runs on a user-selected Linux/macOS computer (`model-vitals node`).
// It reads local Codex, Claude Code, and Antigravity traces incrementally and returns only
// derived numeric aggregates over read-only RPC methods:
//
//   - vitals.sync      run a bounded incremental scan and return the updated 30-day Snapshot
//   - vitals.snapshot  return the latest Snapshot (running a scan if none cached yet)
//
// It makes no external network calls and never returns raw prompts, message text, or file paths.
type nodeWorker struct {
	mu           sync.Mutex
	home         string
	profilesRoot string
	stateDir     string
	tz           string
	budget       int64
	parsers      map[string]ParserFunc
	now          func() time.Time
	lastSnap     *Snapshot
}

type nodeSyncParams struct {
	Timezone  string `json:"timezone,omitempty"`
	BudgetMiB int64  `json:"budget_mib,omitempty"`
}

func newNodeWorker(home, dataDir string, cfg configSpec) *nodeWorker {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	stateDir := filepath.Join(dataDir, "node-state")
	if dataDir == "" {
		stateDir = filepath.Join(home, ".persona", "model-vitals-node")
	}
	return &nodeWorker{
		home:         home,
		profilesRoot: managedProfilesRoot(home, dataDir),
		stateDir:     stateDir,
		tz:           cfg.Timezone,
		budget:       DefaultBudget,
		parsers:      DefaultParsers(),
		now:          time.Now,
	}
}

// managedProfilesRoot is the directory holding the managed launcher profiles Persona starts Claude Code with.
// <persona home>/node-plugins/<storage>/data is this extension's data directory on the node and identifies that
// Persona home; do not infer it from HOME because PERSONA_HOME may point somewhere else.
func managedProfilesRoot(home, dataDir string) string {
	if filepath.Base(dataDir) == "data" {
		if plugins := filepath.Dir(filepath.Dir(dataDir)); filepath.Base(plugins) == "node-plugins" {
			return filepath.Join(filepath.Dir(plugins), "profiles")
		}
	}
	return filepath.Join(home, ".persona", "profiles")
}

func nodeProgram() ext.Program {
	var mu sync.Mutex
	var worker *nodeWorker
	return ext.Program{
		ID:       about.ID,
		Version:  about.Version,
		Manifest: manifest,
		Init: func(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
			var cfg configSpec
			if err := in.Config(&cfg); err != nil {
				return nil, err
			}
			home, _ := os.UserHomeDir()
			mu.Lock()
			worker = newNodeWorker(home, in.Info().DataDir, cfg)
			mu.Unlock()
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			"vitals": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				mu.Lock()
				w := worker
				mu.Unlock()
				if w == nil {
					return nil, errors.New("node worker not initialized")
				}
				return w.rpc(ctx, method, params)
			},
		},
	}
}

func cloneSnapshot(s Snapshot) Snapshot {
	cp := s
	cp.Machines = slices.Clone(s.Machines)
	cp.Sources = slices.Clone(s.Sources)
	cp.Rows = slices.Clone(s.Rows)
	return cp
}

// decodeNodeSyncParams validates node RPC JSON params strictly (UTF-8, no lone UTF-16
// surrogates, bounded size, single JSON object, no duplicate top-level keys) while tolerating
// unknown additive fields so newer hubs remain compatible with older nodes.
func decodeNodeSyncParams(raw json.RawMessage, out *nodeSyncParams) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if len(trimmed) > maxToolArgsBytes {
		return invalidArgs("arguments are too large")
	}
	if !utf8.Valid(trimmed) {
		return invalidArgs("arguments must be valid UTF-8 JSON")
	}
	if hasLoneSurrogateEscape(trimmed) {
		return invalidArgs("arguments must not contain unpaired UTF-16 surrogates")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return invalidArgs("arguments must be a single JSON object")
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return invalidArgs("arguments must be a single JSON object")
	}
	seen := map[string]struct{}{}
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return invalidArgs("arguments must be a single JSON object")
		}
		key, ok := ktok.(string)
		if !ok {
			return invalidArgs("arguments must be a single JSON object")
		}
		if _, dup := seen[key]; dup {
			return invalidArgs("invalid arguments: duplicate key")
		}
		if lower := strings.ToLower(key); (lower == "timezone" || lower == "budget_mib") && key != lower {
			return invalidArgs("invalid arguments: wrong field case")
		}
		seen[key] = struct{}{}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return invalidArgs("arguments must be a single JSON object")
		}
	}
	end, err := dec.Token()
	if err != nil {
		return invalidArgs("arguments must be a single JSON object")
	}
	if d, ok := end.(json.Delim); !ok || d != '}' {
		return invalidArgs("arguments must be a single JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return invalidArgs("arguments must contain a single JSON object")
	}
	if err := json.Unmarshal(trimmed, out); err != nil {
		return invalidArgs("invalid arguments: wrong value type or out-of-range value")
	}
	return nil
}

func (w *nodeWorker) rpc(_ context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "sync", "snapshot":
	default:
		return nil, ext.UnknownMethod("vitals." + method)
	}
	var p nodeSyncParams
	if err := decodeNodeSyncParams(params, &p); err != nil {
		return nil, err
	}
	switch method {
	case "sync":
		return w.sync(p)
	case "snapshot":
		return w.snapshot(p)
	default:
		return nil, ext.UnknownMethod("vitals." + method)
	}
}

func (w *nodeWorker) sync(p nodeSyncParams) (*Snapshot, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	tz := w.tz
	if p.Timezone != "" {
		tz = p.Timezone
	}
	budget := w.budget
	if p.BudgetMiB > 0 {
		capped := min(p.BudgetMiB, 512)
		budget = capped << 20
	}

	now := w.now()
	summary, err := RunLocalScan(w.home, w.stateDir, w.parsers, now, tz, budget, w.profilesRoot)
	if err != nil {
		if errors.Is(err, ErrScanBusy) && w.lastSnap != nil {
			wantLoc, wantZone := resolveLocationAt(tz, now)
			wantToday := now.In(wantLoc).Format("2006-01-02")
			if w.lastSnap.Zone == wantZone && w.lastSnap.Today == wantToday {
				cp := cloneSnapshot(*w.lastSnap)
				return &cp, nil
			}
		}
		return nil, sanitizeNodeError(err)
	}
	cp := cloneSnapshot(summary.Snapshot)
	w.lastSnap = &cp
	return &summary.Snapshot, nil
}

func (w *nodeWorker) snapshot(p nodeSyncParams) (*Snapshot, error) {
	w.mu.Lock()
	if w.lastSnap != nil {
		tz := w.tz
		if p.Timezone != "" {
			tz = p.Timezone
		}
		now := w.now()
		wantLoc, wantZone := resolveLocationAt(tz, now)
		wantToday := now.In(wantLoc).Format("2006-01-02")
		if w.lastSnap.Zone == wantZone && w.lastSnap.Today == wantToday {
			cp := cloneSnapshot(*w.lastSnap)
			w.mu.Unlock()
			return &cp, nil
		}
	}
	w.mu.Unlock()
	return w.sync(p)
}

var (
	safeOperationRe = regexp.MustCompile(`^[a-z_]{1,24}$`)
	safeReasonRe    = regexp.MustCompile(`^[a-z0-9 .'-]{1,80}$`)
)

// sanitizeNodeError removes host filesystem paths from errors returned over the node RPC.
// Only the filesystem operation and a generic errno reason are forwarded; wrapped PathError,
// LinkError, SyscallError and Errno values are all covered. Unknown error text is never echoed
// because it may embed a local path.
func sanitizeNodeError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrScanBusy) {
		return err
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return fmt.Errorf("local scan failed (%s): %s", safeFileOp(pathErr.Op), safeErrReason(pathErr.Err))
	}
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		return fmt.Errorf("local scan failed (%s): %s", safeFileOp(linkErr.Op), safeErrReason(linkErr.Err))
	}
	var sysErr *os.SyscallError
	if errors.As(err, &sysErr) {
		return fmt.Errorf("local scan failed (%s): %s", safeFileOp(sysErr.Syscall), safeErrReason(sysErr.Err))
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Errorf("local scan failed: %s", safeErrReason(errno))
	}
	return errors.New("local scan failed")
}

func safeFileOp(op string) string {
	if safeOperationRe.MatchString(op) {
		return op
	}
	return "filesystem"
}

func safeErrReason(err error) string {
	if err == nil {
		return "filesystem error"
	}
	reason := strings.TrimSpace(err.Error())
	if safeReasonRe.MatchString(reason) {
		return reason
	}
	return "filesystem error"
}
