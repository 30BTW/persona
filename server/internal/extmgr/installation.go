package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

type Installation struct {
	host     *Manager
	provider *extension.Extension
	epoch    uint64
}

type installationHTTP struct{}

func (manager *Manager) BuiltinInstallation(ctx context.Context, id string) (Installation, error) {
	if !manager.ready(ctx) || manager.extensions == nil {
		return Installation{}, storage.ErrUnavailable
	}
	provider, epoch := manager.extensions.reg.SnapshotExactWithSettingsEpoch(id)
	if epoch%2 != 0 || provider == nil || !provider.Record.TrustedBuiltin() || provider.Problem != "" {
		return Installation{}, extension.ErrIdentity
	}
	return Installation{host: manager, provider: provider, epoch: epoch}, nil
}

func (slot Installation) Enabled() bool { return slot.provider.Record.Enabled }

func (slot Installation) SetEnabled(ctx context.Context, enabled bool, actor string) error {
	return slot.host.extensions.reg.SetBuiltinEnabled(ctx, slot.provider.Record, enabled, actor)
}

func (slot Installation) Archive(ctx context.Context, key string, reference func([]byte) (string, int, error)) ([]byte, error) {
	row := slot.provider.Record
	backend, ok := slot.host.store.(interface {
		DormantBuiltinStorage(context.Context, extension.Record) (json.RawMessage, error)
	})
	if !ok || row.Enabled || !row.Granted.Storage.Allows(key) || slot.host.extensions.reg.SettingsMoved(row.ID, slot.epoch) {
		return nil, storage.ErrDenied
	}
	raw, err := backend.DormantBuiltinStorage(ctx, row)
	if err != nil || raw == nil {
		return nil, err
	}
	state, err := loadBusinessStorage(raw)
	if err != nil {
		return nil, err
	}
	return state.ReadArchive(row.Granted.Storage, key, reference)
}

func (slot Installation) Dispatch(out http.ResponseWriter, req *http.Request, path string) error {
	row, host := slot.provider.Record, slot.host
	programs := host.extensions
	unlock := programs.lockRuntime(row.ID)
	defer unlock()
	runtime := programs.runtimeAt(row.ID)
	if !row.Enabled || runtime == nil || runtime.proc == nil || runtime.proxy == nil ||
		!runtime.recallNotBefore.Equal(row.InstalledAt) || !runtime.recordUpdatedAt.Equal(row.UpdatedAt) ||
		programs.reg.SettingsMoved(row.ID, slot.epoch) {
		return storage.ErrStale
	}
	forward, err := host.installationRequest(req, path)
	if err != nil {
		return err
	}
	return host.dispatchHTTP(runtime, out, forward)
}

func (manager *Manager) installationRequest(req *http.Request, path string) (*http.Request, error) {
	caller, trusted := req.Context().Value(principalKey{}).(principal)
	if !trusted {
		if roles := req.Header.Values(assistantwire.RoleHeader); len(roles) > 1 || len(roles) == 1 && strings.TrimSpace(roles[0]) == "" {
			return nil, extension.ErrIdentity
		}
		caller = principalFrom(req)
		caller.ID = req.Header.Get(assistantwire.DeviceIDHeader)
	}
	if caller.Extension != "" {
		caller.Role = roleExtension
	}
	ctx := context.WithValue(withPrincipal(req.Context(), caller), installationHTTP{}, true)
	forward := req.Clone(ctx)
	forward.URL = &url.URL{Path: path}
	forward.RequestURI = path
	lang := manager.requestLang(forward)
	forward.Header = make(http.Header)
	forward.Header.Set("Content-Type", "application/json")
	forward.Header.Set("Accept-Language", string(lang))
	if condition := req.Header.Get("If-Match"); condition != "" {
		forward.Header.Set("If-Match", condition)
	}
	forward.Trailer = nil
	return forward, nil
}

func (slot Installation) CallJSON(ctx context.Context, method, path string, data json.RawMessage, condition string, result any) (string, error) {
	req, err := http.NewRequestWithContext(ctx, method, path, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("If-Match", condition)
	answer := &bufferedAnswer{header: make(http.Header)}
	if err := slot.Dispatch(answer, req, path); err != nil {
		return "", err
	}
	if answer.status == http.StatusConflict {
		return "", extension.ErrSettingsMoved
	}
	if answer.status != http.StatusOK || answer.over {
		return "", fmt.Errorf("extension request failed: %d", answer.status)
	}
	return answer.header.Get("ETag"), json.Unmarshal(answer.body.Bytes(), result)
}
