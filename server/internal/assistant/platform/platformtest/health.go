package platformtest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/proto"
)

// ClaimedHealthProvider is a deterministic healthhost.ProviderSource + ExtensionTools test double
// representing a verified, enabled, active claimed official Health extension installation.
type ClaimedHealthProvider struct {
	Status *healthhost.ProviderStatus
}

func (p ClaimedHealthProvider) ModuleProviderStatus(context.Context) (healthhost.ProviderStatus, error) {
	if p.Status != nil {
		return *p.Status, nil
	}
	return healthhost.ProviderStatus{
		Authority: healthhost.AuthorityClaimed,
		Epoch:     1,
		Matched:   true,
		Enabled:   true,
		Active:    true,
		Provider: &healthhost.Provider{
			Extension:              healthhost.ProviderID,
			StorageKey:             "test-health-storage",
			SpaceID:                "test-health-space",
			InstallationGeneration: 1,
		},
	}, nil
}

func (ClaimedHealthProvider) ConnectorTool(string) bool { return false }
func (ClaimedHealthProvider) AgentTools(context.Context, bool) ([]proto.Tool, []proto.Tool) {
	return nil, nil
}
func (ClaimedHealthProvider) CallTool(context.Context, string, string, string, json.RawMessage, bool) (proto.ToolResult, bool) {
	return proto.ToolResult{}, false
}
func (ClaimedHealthProvider) ToolAccess(string) (bool, bool) { return false, false }
func (ClaimedHealthProvider) AssistantSummary(context.Context, string, string) (string, bool) {
	return "", false
}
func (ClaimedHealthProvider) AssistantLark(context.Context) (proto.AssistantLark, error) {
	return proto.AssistantLark{}, nil
}
func (ClaimedHealthProvider) AnswerComputerElicit(context.Context, string, json.RawMessage) (map[string]any, error) {
	return nil, nil
}
func (ClaimedHealthProvider) RecordNodeSent(context.Context, string, json.RawMessage) (any, error) {
	return nil, nil
}
func (ClaimedHealthProvider) MailAttachment(context.Context, proto.MailAttachmentRequest) (proto.MailAttachment, error) {
	return proto.MailAttachment{}, nil
}

// ClaimedHealthCompatExt extends ClaimedHealthProvider with an in-memory healthhost.CompatTransport
// handling workout receipt deduplication, and workout report lookup.
type ClaimedHealthCompatExt struct {
	ClaimedHealthProvider
	mu            sync.Mutex
	workouts      map[string]bool
	WorkoutReport func(id, lang string) (string, string, bool)
}

func NewClaimedHealthCompatExt() *ClaimedHealthCompatExt {
	return &ClaimedHealthCompatExt{workouts: map[string]bool{}}
}

func (e *ClaimedHealthCompatExt) ServeInternalHTTP(w http.ResponseWriter, r *http.Request, _, path string, _ http.Header) error {
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/__health_compat/v1/assistant/health/workouts/"):
		id := strings.ToLower(strings.TrimPrefix(path, "/__health_compat/v1/assistant/health/workouts/"))
		e.mu.Lock()
		found := e.workouts[id]
		e.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if found {
			_, _ = w.Write([]byte(`{"found":true}`))
		} else {
			_, _ = w.Write([]byte(`{"found":false}`))
		}
		return nil
	case r.Method == http.MethodPost && path == "/__health_compat/v1/assistant/health/workouts":
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Report json.RawMessage `json:"report"`
		}
		var rep struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &req)
		_ = json.Unmarshal(req.Report, &rep)
		id := strings.ToLower(rep.ID)
		e.mu.Lock()
		dup := e.workouts[id]
		e.workouts[id] = true
		e.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if dup {
			_, _ = w.Write([]byte(`{"duplicate":true}`))
		} else {
			_, _ = w.Write([]byte(`{"duplicate":false}`))
		}
		return nil
	case r.Method == http.MethodPost && path == "/__health_compat/v1/workouts/report":
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			WorkoutID string `json:"workout_id"`
			Locale    string `json:"locale"`
		}
		_ = json.Unmarshal(raw, &req)
		w.Header().Set("Content-Type", "application/json")
		if e.WorkoutReport != nil {
			if prompt, startDay, ok := e.WorkoutReport(req.WorkoutID, req.Locale); ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"found": true, "prompt": prompt, "start_day": startDay})
				return nil
			}
		}
		_, _ = w.Write([]byte(`{"found":false}`))
		return nil
	case r.Method == http.MethodPost && (path == "/__health_compat/v1/tools/intake" || path == "/__health_compat/v1/tools/strength"):
		var req struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Action) == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"invalid_params","error":"missing tool action"}`))
			return nil
		}
		fallthrough
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
		return nil
	}
}

var _ healthhost.CompatTransport = (*ClaimedHealthCompatExt)(nil)

// SendReceipts is the manager's send ledger (db/sent.go) in memory: one receipt per id, its target fixed by the claim.
type SendReceipts struct {
	mu   sync.Mutex
	rows map[string]db.SendReceipt
	// LoseSettles makes that many settles fail, as a process that stops before recording how a send ended.
	LoseSettles int
}

func (r *SendReceipts) ClaimSend(_ context.Context, id, machine, session string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if kept, ok := r.rows[id]; ok {
		return kept.State, nil
	}
	if r.rows == nil {
		r.rows = map[string]db.SendReceipt{}
	}
	r.rows[id] = db.SendReceipt{MachineID: machine, SessionID: session, State: db.SendStateSending, ClaimedAt: time.Now()}
	return "", nil
}

func (r *SendReceipts) SettleSend(_ context.Context, id, state string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.LoseSettles > 0 {
		r.LoseSettles--
		return errors.New("synthetic settle failure")
	}
	if state == "" {
		delete(r.rows, id)
	} else if kept, ok := r.rows[id]; ok {
		kept.State = state
		r.rows[id] = kept
	}
	return nil
}

func (r *SendReceipts) ReadSendReceipt(_ context.Context, id string) (db.SendReceipt, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	kept, ok := r.rows[id]
	return kept, ok, nil
}
