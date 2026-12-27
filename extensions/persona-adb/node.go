package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbnode"
	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
	"github.com/nwverse/persona/sdk/go/ext"
)

// nodeProgram is the LAN-machine side of the extension. The hub starts the
// same binary with args ["node"] via the manifest's node.command; this program
// execs the local adb binary and answers connector.call over the node
// protocol. It opens no listening port and keeps no device state beyond the
// adb server's own.
func nodeProgram() ext.Program {
	var (
		mu     sync.RWMutex
		runner *adbnode.Runner
	)
	getRunner := func() *adbnode.Runner {
		mu.RLock()
		r := runner
		mu.RUnlock()
		if r != nil {
			return r
		}
		mu.Lock()
		defer mu.Unlock()
		if runner == nil {
			runner = adbnode.New("")
		}
		return runner
	}
	return ext.Program{
		ID:      about.ID,
		Version: about.Version,
		Init: func(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
			var cfg struct {
				ADBPath string `json:"adb_path"`
			}
			if in != nil {
				if err := in.Config(&cfg); err != nil {
					return nil, err
				}
			}
			adbPath := strings.TrimSpace(cfg.ADBPath)
			if adbwire.ContainsControlOrNUL(adbPath) {
				return nil, errors.New("adb_path must not contain control characters")
			}
			mu.Lock()
			runner = adbnode.New(adbPath)
			mu.Unlock()
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			"connector": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				return adbnode.Serve(ctx, getRunner(), method, params)
			},
		},
	}
}
