package main

// hub.go is the hub-side connector program of the official imessage package. The no-argument command reads the one
// selected Mac from config, accepts only the declared credential-free grants, resolves its display name through
// machines.status when machines.read was granted, and serves the same connector RPC rules as the built-in Manager.
// Content reads and the Inbox/archive loops live in internal/hubconn.

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/hubconn"
	"github.com/nwverse/persona-extensions/extensions/imessage/internal/strictjson"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const machineStatusTimeout = 5 * time.Second

// hubConfig is the package's configuration schema (persona-extension.json "configuration"): one picked Mac id.
type hubConfig struct {
	Machines []string `json:"machines"`
}

func decodeSelectedMachine(raw json.RawMessage) (string, bool) {
	var cfg hubConfig
	if err := strictjson.DecodeObject(raw, &cfg, strictjson.Options{
		AllowUnknown:    true,
		AllowedTopLevel: []string{"machines"},
	}); err != nil {
		return "", false
	}
	if len(cfg.Machines) != 1 || !isValidMachineID(cfg.Machines[0]) {
		return "", false
	}
	return cfg.Machines[0], true
}

// isValidMachineID admits only printable, whitespace-free machine identifiers. Machine ids are echoed in status
// and error text, so control characters, Unicode format characters (bidirectional overrides, zero-width joiners)
// and line/paragraph separators are rejected before they can spoof that text.
func isValidMachineID(id string) bool {
	if id == "" || strings.TrimSpace(id) != id {
		return false
	}
	for _, r := range id {
		if unicode.IsSpace(r) || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

type nameLoad struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	aborted bool
	name    string
}

type machineNameResolver struct {
	machineID string
	allowed   bool
	initCtx   context.Context
	hub       *ext.Hub

	mu      sync.Mutex
	cached  string
	loading *nameLoad
}

func (r *machineNameResolver) Cached() string {
	r.mu.Lock()
	name := r.cached
	r.mu.Unlock()
	if name != "" {
		return name
	}
	return r.machineID
}

func (r *machineNameResolver) Resolve(reqCtx context.Context, machine string) string {
	if machine != r.machineID {
		return machine
	}
	r.mu.Lock()
	if r.cached != "" {
		name := r.cached
		r.mu.Unlock()
		return name
	}
	if !r.allowed {
		r.cached = r.machineID
		r.mu.Unlock()
		return r.machineID
	}
	if reqCtx != nil && reqCtx.Err() != nil {
		r.mu.Unlock()
		return r.machineID
	}
	load := r.loading
	if load != nil {
		load.waiters++
		r.mu.Unlock()
	} else {
		baseCtx := r.initCtx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		loadCtx, cancel := context.WithTimeout(baseCtx, machineStatusTimeout)
		load = &nameLoad{
			done:    make(chan struct{}),
			cancel:  cancel,
			waiters: 1,
		}
		r.loading = load
		r.mu.Unlock()
		go r.runLoad(load, loadCtx)
	}

	var reqDone <-chan struct{}
	if reqCtx != nil {
		reqDone = reqCtx.Done()
	}
	select {
	case <-load.done:
		if load.name != "" {
			return load.name
		}
		return r.machineID
	case <-reqDone:
		var cancelLoad context.CancelFunc
		r.mu.Lock()
		load.waiters--
		if load.waiters == 0 {
			load.aborted = true
			cancelLoad = load.cancel
			if r.loading == load {
				r.loading = nil
			}
		}
		r.mu.Unlock()
		if cancelLoad != nil {
			cancelLoad()
		}
		return r.Cached()
	}
}

func (r *machineNameResolver) runLoad(load *nameLoad, loadCtx context.Context) {
	defer load.cancel()
	defer func() {
		if rec := recover(); rec != nil {
			r.mu.Lock()
			if r.loading == load {
				r.loading = nil
			}
			r.mu.Unlock()
			close(load.done)
		}
	}()

	var machine wire.MachinesStatusResult
	var resolved string
	if r.hub.Call(loadCtx, "machines.status", wire.MachinesStatusParams{MachineID: r.machineID}, &machine) == nil &&
		machine.MachineID == r.machineID {
		resolved = hubconn.SanitizeDisplayName(machine.Name)
	}

	r.mu.Lock()
	if !load.aborted && resolved != "" {
		if r.cached == "" {
			r.cached = resolved
		}
		load.name = r.cached
	}
	if r.loading == load {
		r.loading = nil
	}
	r.mu.Unlock()
	close(load.done)
}

var connectorContribution = func() wire.ConnectorItem {
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		panic(err)
	}
	if len(m.Contributes.Connectors) != 1 {
		panic("imessage manifest must declare one connector")
	}
	return m.Contributes.Connectors[0]
}()

// hubProgram returns the ext.Program the no-argument binary serves. The Conn is created in Init because the hub
// handle and initialize payload arrive there; the SDK answers no namespace call before initialize finishes.
func hubProgram() ext.Program {
	var conn *hubconn.Conn
	var watchOnce sync.Once
	var watchStarted atomic.Bool
	var runOnce sync.Once
	var startWatch func()
	var startRun func()
	ensureWatch := func() bool {
		started := false
		watchOnce.Do(func() {
			started = true
			watchStarted.Store(true)
			startWatch()
		})
		return started
	}
	return ext.Program{
		ID:       about.ID,
		Version:  about.Version,
		Manifest: manifest,
		Init: func(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
			machineID, ok := decodeSelectedMachine(in.InitializeParams.Config)
			if in.Info().ID != about.ID || !in.On("connectors", about.ID) || !ok {
				return nil, &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "Messages requires one selected Mac"}
			}
			if len(in.Secrets) != 0 || in.Granted.Secrets != nil || len(in.Granted.Network) != 0 || in.Granted.HubAPI {
				return nil, &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "Messages accepts no secrets or network access"}
			}

			zone := time.UTC
			if tz := strings.TrimSpace(in.Hub.Timezone); tz != "" {
				if loc, err := time.LoadLocation(tz); err == nil {
					zone = loc
				}
			}

			// A display name is text only. Resolve runs outside the status mutex with a bounded per-call
			// timeout, singleflight coalescing, and caller-cancellation support; Cached is non-blocking memory.
			resolver := &machineNameResolver{
				machineID: machineID,
				allowed:   slices.Contains(in.Granted.Hub, "machines.read"),
				initCtx:   ctx,
				hub:       hub,
			}

			conn = hubconn.New(hubconn.Config{
				Machine:     machineID,
				Zone:        zone,
				Now:         time.Now,
				Nodes:       hubconn.HubNodeCaller(hub),
				Name:        resolver.Cached,
				ResolveName: resolver.Resolve,
				Changed: func(scope string) error {
					return hub.ConnectorChanged(about.ID, scope)
				},
				OnBecomeOK: func() {
					if !ensureWatch() {
						conn.WakeWatch()
					}
				},
			})
			startWatch = func() { go conn.Watch(ctx) }
			startRun = func() { go conn.Run(ctx) }
			return map[string]any{"connectors": []wire.ConnectorItem{connectorContribution}}, nil
		},
		Namespaces: map[string]ext.Handler{
			"connector": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				if err := validateManagerTarget(method, params); err != nil {
					return nil, err
				}

				switch method {
				case "status":
					conn.Check(ctx)
					runOnce.Do(startRun)
					result, err := conn.Handle(ctx, method, params)
					if err == nil && conn.Status(ctx).State == hubconn.StateOK {
						ensureWatch()
					}
					return result, err
				case "machines.online":
					var p wire.ConnectorMachineParams
					if err := strictjson.DecodeObject(params, &p, strictjson.Options{
						AllowUnknown:    true,
						AllowedTopLevel: []string{"contribution", "machine"},
					}); err != nil {
						return nil, &ext.Error{Code: "invalid_params", Message: "machines.online: " + err.Error()}
					}
					if p.Machine == conn.Machine() {
						wasRunning := watchStarted.Load()
						conn.Check(ctx)
						runOnce.Do(startRun)
						if conn.Status(ctx).State == hubconn.StateOK {
							if !ensureWatch() && wasRunning {
								conn.WakeWatch()
							}
							// The host caches status and archive state. Ask it to refresh even when the newest
							// conversation did not move.
							conn.NotifyChanged(wire.ConnectorScopeChats)
						}
					}
					return ext.Empty{}, nil
				default:
					return conn.Handle(ctx, method, params)
				}
			},
		},
	}
}

// validateManagerTarget binds every RPC to this one contribution. The catalog source is a lookup key, and only
// machines.online may name a machine; no call can redirect an archive read to another source or Mac.
// Strict single-object decoding with Unicode simple case-fold duplicate detection prevents duplicate or
// case-folded keys from shadowing contribution, source, or machine while keeping additive fields allowed.
func validateManagerTarget(method string, params json.RawMessage) error {
	var target struct {
		Contribution string `json:"contribution"`
		Source       string `json:"source"`
		Machine      string `json:"machine"`
	}
	if err := strictjson.DecodeObject(params, &target, strictjson.Options{
		AllowUnknown:    true,
		AllowedTopLevel: []string{"contribution", "source", "machine"},
	}); err != nil {
		return ext.Unsupported("invalid parameters")
	}
	if target.Contribution != about.ID {
		return ext.NoContribution(target.Contribution)
	}
	if (target.Source != "" && method != "catalog.call") ||
		(target.Machine != "" && method != "machines.online") {
		return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "unexpected source or machine"}
	}
	return nil
}
