//persona:layer library
package cachemonitor

import (
	"context"
	"embed"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed manifest.json
var Manifest []byte

//go:embed locales
var resources embed.FS

type monitorConfig struct {
	machine wire.UsageMachineID
	granted bool
}

type snapshotKey struct {
	hub     *ext.Hub
	machine wire.UsageMachineID
}

type snapshotFlight struct {
	done     chan struct{}
	cancel   context.CancelFunc
	waiters  int
	snapshot wire.MachineUsageSnapshot
	err      error
}

type monitor struct {
	config  atomic.Pointer[monitorConfig]
	mu      sync.Mutex
	flights map[snapshotKey]*snapshotFlight
	fetch   func(context.Context, *ext.Hub, wire.UsageMachineID) (wire.MachineUsageSnapshot, error)
}

func Program() ext.Program {
	return (&monitor{}).program()
}

func (service *monitor) program() ext.Program {
	return ext.Program{ID: "cache-monitor", Version: "1.0.0", Manifest: Manifest,
		Init: func(_ context.Context, init *ext.Init, _ *ext.Hub) (map[string]any, error) {
			if init == nil {
				return nil, errors.New("cache-monitor: nil init params")
			}
			var config struct {
				Machine wire.UsageMachineID `json:"usage_machine"`
			}
			if err := init.Config(&config); err != nil {
				return nil, err
			}
			machine := config.Machine
			if strings.TrimSpace(string(machine)) == "" {
				machine = ""
			}
			service.config.Store(&monitorConfig{
				machine: machine,
				granted: slices.Contains(init.Granted.Hub, "machines.usage.read"),
			})
			return nil, nil
		},
		UI: map[string]ext.Page{
			PageID:     {Render: service.render, Action: service.action},
			OverviewID: {Render: service.render},
		},
	}
}

func Run(ctx context.Context, _ string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	err := ext.Serve(ctx, os.Stdin, os.Stdout, Program())
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (service *monitor) currentConfig() monitorConfig {
	if cfg := service.config.Load(); cfg != nil {
		return *cfg
	}
	return monitorConfig{}
}

func (service *monitor) fetchSnapshot(ctx context.Context, hub *ext.Hub, machine wire.UsageMachineID) (wire.MachineUsageSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return wire.MachineUsageSnapshot{}, err
	}
	key := snapshotKey{hub: hub, machine: machine}
	service.mu.Lock()
	if service.flights == nil {
		service.flights = make(map[snapshotKey]*snapshotFlight)
	}
	flight := service.flights[key]
	if flight == nil {
		fetcher := service.fetch
		flightCtx, cancel := context.WithCancel(context.Background())
		flight = &snapshotFlight{
			done:   make(chan struct{}),
			cancel: cancel,
		}
		service.flights[key] = flight
		go func() {
			var (
				snapshot wire.MachineUsageSnapshot
				err      error
				finished bool
			)
			defer func() {
				recovered := recover()
				cancel()
				service.mu.Lock()
				if recovered == nil && finished {
					flight.snapshot = snapshot
					flight.err = err
				} else {
					flight.err = errors.New("cache-monitor: usage snapshot fetch aborted")
				}
				if service.flights[key] == flight {
					delete(service.flights, key)
				}
				service.mu.Unlock()
				close(flight.done)
			}()
			if fetcher != nil {
				snapshot, err = fetcher(flightCtx, hub, machine)
			} else {
				snapshot, err = hub.MachineUsageSnapshot(flightCtx, wire.MachineUsageParams{MachineID: machine})
			}
			finished = true
		}()
	}
	flight.waiters++
	service.mu.Unlock()

	select {
	case <-flight.done:
		service.mu.Lock()
		flight.waiters--
		service.mu.Unlock()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return wire.MachineUsageSnapshot{}, ctxErr
		}
		return flight.snapshot, flight.err
	case <-ctx.Done():
		service.mu.Lock()
		flight.waiters--
		last := flight.waiters == 0
		if last && service.flights[key] == flight {
			delete(service.flights, key)
		}
		service.mu.Unlock()
		if last {
			flight.cancel()
		}
		return wire.MachineUsageSnapshot{}, ctx.Err()
	}
}

func isPermissionDenied(err error) bool {
	var rpcErr *ext.Error
	if errors.As(err, &rpcErr) && rpcErr.Code == wire.ErrorCodePermissionDenied {
		return true
	}
	var coded ext.Coded
	if errors.As(err, &coded) {
		code, _ := coded.WireError()
		return code == wire.ErrorCodePermissionDenied
	}
	return false
}

func (service *monitor) render(ctx context.Context, request *ext.UIRequest) (*wire.View, error) {
	if request == nil {
		return nil, errors.New("cache-monitor: nil UI request")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg := service.currentConfig()
	if !cfg.granted {
		return view(request.UIParams, nil, "review_access"), nil
	}
	if cfg.machine == "" {
		return view(request.UIParams, nil, "choose_machine"), nil
	}
	if request.Hub == nil {
		return view(request.UIParams, nil, "unavailable"), nil
	}
	snapshot, err := service.fetchSnapshot(ctx, request.Hub, cfg.machine)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ext.ErrClosed) {
			return nil, err
		}
		if isPermissionDenied(err) {
			return view(request.UIParams, nil, "review_access"), nil
		}
		return view(request.UIParams, nil, "unavailable"), nil
	}
	return view(request.UIParams, &snapshot, ""), nil
}

func (service *monitor) action(ctx context.Context, request *ext.UIRequest) (*wire.ActionResult, error) {
	result, err := service.render(ctx, request)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: result}, nil
}
