package managerhost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

// recordingModuleID resolves the id the host already declares for the
// recording module; the runtime is registered once for that id without
// repeating the literal in Core code.
func recordingModuleID() string {
	for _, m := range modapi.ExtensionModules() {
		for _, c := range m.Contributions {
			if c == "api/recording" {
				return string(m.ID)
			}
		}
	}
	return ""
}

// recordingRelay adapts the manager's generic transcription extension point to
// the recording runtime. The manager is created after the runtime, so it is
// resolved lazily.
type recordingRelay struct {
	host func() *extmgr.Manager
}

func (r recordingRelay) TranscriptionInstall(ref string) string {
	return r.host().TranscriptionInstall(ref)
}

func (r recordingRelay) TranscriptionInfo(ctx context.Context, ref string) (extwire.TranscriptionInfo, error) {
	return r.host().TranscriptionInfo(ctx, ref)
}

func (r recordingRelay) TranscriptionDial(ctx context.Context, ref string) (*websocket.Conn, func(), error) {
	return r.host().TranscriptionDial(ctx, ref)
}

// recordingInstances adapts the manager's generic running-instance facts.
type recordingInstances struct {
	host func() *extmgr.Manager
}

func (r recordingInstances) InstanceGeneration(id string) uint64 {
	return r.host().InstanceGeneration(id)
}

func (r recordingInstances) InstanceStorageKey(id string) string {
	return r.host().InstanceStorageKey(id)
}

func (r recordingInstances) InstanceScopeGranted(id, scope string) bool {
	return r.host().InstanceScopeGranted(id, scope)
}

// newRecordingRuntime builds the single module-owned runtime registration for
// the extension manager. It contains no per-id branch: the service decides
// whether it serves the extension id the manager calls.
func NewRecordingRuntime(opts extmgr.Options, host func() *extmgr.Manager) extmgr.RuntimeSeams {
	var owner recordinghost.OwnerActions
	if store, ok := opts.Store.(recordinghost.OwnerActions); ok {
		owner = store
	}
	provider := func() recordinghost.HostPorts {
		var raw any
		// Preserve the original rule: RecordingBridge is the only source when
		// configured, including a nil result; RecordingCapture is used only
		// when no bridge provider was configured at all.
		if opts.RecordingBridge != nil {
			raw = opts.RecordingBridge()
		} else if opts.RecordingCapture != nil {
			raw = opts.RecordingCapture()
		}
		if ports, ok := raw.(recordinghost.HostPorts); ok {
			return ports
		}
		return nil
	}
	return recordinghost.New(recordingModuleID(), opts.Dir,
		recordinghost.WithLogf(opts.Logf),
		recordinghost.WithRelay(recordingRelay{host: host}),
		recordinghost.WithInstances(recordingInstances{host: host}),
		recordinghost.WithOwnerActions(owner),
		recordinghost.WithProvider(provider),
		recordinghost.WithCandidateSelected(func() bool {
			if m := host(); m != nil {
				return m.WriterSelectionActive()
			}
			return false
		}),
		recordinghost.WithActivateRun(func(id, runID string) {
			if m := host(); m != nil {
				m.ActivateWriterRun(id, runID)
			}
		}),
		recordinghost.WithAssistantHTTP(recordingAssistantHTTP{ask: opts.Assistant}),
	)
}

var errAssistantHTTPUnavailable = errors.New("assistant http bus unavailable")

// recordingAssistantHTTP replays an Assistant-owned upload over the local bus.
type recordingAssistantHTTP struct {
	ask func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error)
}

func (a recordingAssistantHTTP) CallHTTP(ctx context.Context, method, path string, headers http.Header, body []byte) (int, http.Header, []byte, error) {
	if a.ask == nil {
		return http.StatusServiceUnavailable, nil, nil, errAssistantHTTPUnavailable
	}
	req := assistantwire.HTTPRequest{
		Method: method, Path: path, Header: map[string][]string(headers), Body: body,
	}
	params, err := json.Marshal(req)
	if err != nil {
		return 0, nil, nil, err
	}
	raw, err := a.ask(ctx, assistantwire.MethodHTTP, params)
	if err != nil {
		return http.StatusServiceUnavailable, nil, nil, err
	}
	var out assistantwire.HTTPResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return http.StatusServiceUnavailable, nil, nil, err
	}
	return out.Status, http.Header(out.Header), out.Body, nil
}
