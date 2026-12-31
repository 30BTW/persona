package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const extensionID = "guacamole-rdp"

//go:embed persona-extension.json
var manifest []byte

type integrationRuntime struct {
	config  config
	gw      *gateway
	handler http.Handler
	manager string
}

func main() {
	var configFile string
	if len(os.Args) < 2 || os.Args[1] != "manifest" {
		flag.StringVar(&configFile, "config", os.Getenv("PERSONA_GUACAMOLE_CONFIG"), "path to the Guacamole integration configuration")
		flag.Parse()
	}
	ext.Main(program(configFile))
}

func program(configFile string) ext.Program {
	var initMu sync.Mutex
	var running atomic.Pointer[integrationRuntime]
	swapRuntime := func(next *integrationRuntime) {
		if old := running.Swap(next); old != nil && old.gw != nil {
			old.gw.closeIdle()
		}
	}
	return ext.Program{
		ID:       extensionID,
		Version:  "0.1.0",
		Manifest: manifest,
		Init: func(_ context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
			initMu.Lock()
			defer initMu.Unlock()

			path := configFile
			if path == "" {
				dataDir := ext.Env().Data
				if dataDir == "" && init != nil {
					dataDir = init.Info().DataDir
				}
				if dataDir == "" {
					swapRuntime(nil)
					return nil, nil
				}
				path = filepath.Join(dataDir, "config.json")
			}
			cfg, err := loadConfig(path)
			if configFile == "" && errors.Is(err, os.ErrNotExist) {
				swapRuntime(nil)
				return nil, nil
			}
			if err != nil {
				swapRuntime(nil)
				return nil, err
			}
			lookup := func(ctx context.Context, machine string) (bool, error) {
				return machineOnline(ctx, hub, machine)
			}
			manager := os.Getenv("PERSONA_MANAGER")
			if manager == "" {
				manager = "assistant" // The built-in manager has this ID and no PERSONA_MANAGER.
			}
			gw := newGateway(cfg, lookup)
			swapRuntime(&integrationRuntime{config: cfg, gw: gw, handler: gw, manager: manager})
			return nil, nil
		},
		UI: map[string]ext.Page{
			extensionID: {
				Render: func(_ context.Context, request *ext.UIRequest) (*wire.View, error) {
					if runtime := running.Load(); runtime != nil {
						return machineSection(runtime.config, runtime.manager, request)
					}
					return nil, noDesktop()
				},
			},
		},
		HTTP: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if runtime := running.Load(); runtime != nil {
				runtime.handler.ServeHTTP(w, r)
				return
			}
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		}),
	}
}

func machineOnline(ctx context.Context, hub *ext.Hub, machine string) (bool, error) {
	if hub == nil {
		return false, errors.New("hub unavailable")
	}
	status, err := hub.MachinesStatus(ctx, wire.MachinesStatusParams{MachineID: machine})
	if err != nil {
		return false, err
	}
	return status.MachineID == machine && status.Exists && status.Online && !status.Pending, nil
}
