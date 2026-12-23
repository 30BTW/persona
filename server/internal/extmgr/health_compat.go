package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	healthCompatHeader = "X-Persona-Health-Compat"
	healthCompatPrefix = "/__health_compat/v1"
)

type healthCompatInternalKey struct{}

// ServeModuleCompat forwards one already-authorized, enumerated old Health route to the exact claimed plugin. The
// caller (healthhost) has rebuilt query and header values; no arbitrary path, method or client identity is accepted.
// The request body is streamed so the archive's exact 4/24 MiB limits are not replaced by a small RPC message cap.
func (h *Manager) ServeModuleCompat(w http.ResponseWriter, r *http.Request, suffix string) error {
	if suffix == "/assistant/health/intake/import" {
		return h.serveHealthWaterImport(w, r)
	}
	return h.dispatchHealthCompat(w, r, suffix)
}

func (h *Manager) dispatchHealthCompat(w http.ResponseWriter, r *http.Request, suffix string) error {
	slot, err := h.BuiltinInstallation(r.Context(), "health")
	if err != nil {
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return err
	}
	return h.forwardHealthCompatSlot(w, r, suffix, slot)
}

func (h *Manager) forwardHealthCompatSlot(w http.ResponseWriter, r *http.Request, suffix string, slot Installation) error {
	ctx := withPrincipal(r.Context(), principal{Role: roleFull})
	ctx = context.WithValue(ctx, healthCompatInternalKey{}, true)
	out := r.Clone(ctx)
	path := healthCompatPrefix + suffix
	out.URL.Path = path
	out.URL.RawPath = ""
	out.RequestURI = path
	out.Header.Del(healthCompatHeader)
	if r.Method == http.MethodGet && suffix == "/assistant/health/intake" {
		water, err := h.WaterExtension(r.Context(), false)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return err
		}
		if water != nil {
			out.Header.Set("X-Health-Water-Installed", "1")
			if water.Enabled {
				out.Header.Set("X-Health-Water-Enabled", "1")
			}
		}
	}

	status := &healthCompatStatusWriter{ResponseWriter: w}
	err := slot.dispatch(status, out, path)
	if err != nil && !status.wrote {
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
	}
	return err
}

// serveHealthWaterImport keeps the legacy owner-triggered sequence: read the actual Water installation and storage
// key, stop and join its process through the normal switch, reread final state, then let the claimed intake service
// commit entries and its import receipt. No path is accepted from the client.
func (h *Manager) serveHealthWaterImport(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	before, err := h.WaterExtension(ctx, true)
	if err != nil {
		writeErrCode(w, http.StatusServiceUnavailable, "water_import_failed", err)
		return err
	}
	if before == nil {
		writeErrCode(w, http.StatusNotFound, "water_import_failed", fmt.Errorf("water extension is not installed"))
		return nil
	}
	validRawJSON := func(raw json.RawMessage) bool {
		trimmed := bytes.TrimSpace(raw)
		return len(trimmed) == 0 || json.Valid(trimmed)
	}
	if !validRawJSON(before.State) || !validRawJSON(before.Config) {
		err := fmt.Errorf("water extension state or configuration is invalid")
		writeErrCode(w, http.StatusBadRequest, "water_import_failed", err)
		return nil
	}

	path := "/assistant/health/intake/import"
	post := func(v *assistantwire.WaterExtension, validateOnly bool, target http.ResponseWriter) error {
		body, err := json.Marshal(struct {
			State        json.RawMessage `json:"state"`
			Config       json.RawMessage `json:"config"`
			Version      string          `json:"version"`
			Enabled      bool            `json:"enabled"`
			ValidateOnly bool            `json:"validate_only,omitempty"`
		}{State: v.State, Config: v.Config, Version: v.Version, Enabled: before.Enabled, ValidateOnly: validateOnly})
		if err != nil {
			return err
		}
		out := r.Clone(ctx)
		out.Body = io.NopCloser(bytes.NewReader(body))
		out.ContentLength = int64(len(body))
		out.Header.Set("Content-Type", "application/json")
		out.Header.Set("X-Health-Water-Storage-Key", v.StorageKey)
		return h.dispatchHealthCompat(target, out, path)
	}
	copyResponse := func(source *httptest.ResponseRecorder) {
		for key, values := range source.Header() {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(source.Code)
		_, _ = w.Write(source.Body.Bytes())
	}

	// Validate the complete snapshot through the same importer before the first disabling write. A malformed or
	// unsupported source must leave Water running, just as the legacy prevalidation did.
	validation := httptest.NewRecorder()
	if err := post(before, true, validation); err != nil {
		if validation.Body.Len() == 0 {
			writeErrCode(w, http.StatusServiceUnavailable, "water_import_failed", err)
		} else {
			copyResponse(validation)
		}
		return err
	}
	if validation.Code != http.StatusOK {
		copyResponse(validation)
		return nil
	}

	if before.Enabled && !h.DisableWaterExtension(w, r, before.StorageKey) {
		return nil // the switch wrote the conflict/error response
	}
	after, err := h.WaterExtension(ctx, true)
	if err != nil {
		writeErrCode(w, http.StatusServiceUnavailable, "water_import_failed", err)
		return err
	}
	if after == nil || after.StorageKey != before.StorageKey || after.Version != before.Version ||
		!bytes.Equal(after.Config, before.Config) || after.Enabled {
		err := fmt.Errorf("water extension changed during import; retry from Health")
		writeErrCode(w, http.StatusConflict, "water_import_failed", err)
		return err
	}
	return post(after, false, w)
}

// CommitClaimedWorkout writes the plugin-side workout receipt after the Manager has durably saved the task. The first
// JSON report is forwarded with its original fields so heart-rate series, splits and newer fields survive even where
// the legacy DTO only needed validation. A non-200 or transport error is retryable and must never be acknowledged.
func (h *Manager) CommitClaimedWorkout(ctx context.Context, report []byte, taskID string) error {
	if taskID == "" {
		return fmt.Errorf("health workout task is missing")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://health.invalid/__health_compat/v1/assistant/health/workouts", bytes.NewReader(report))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Health-Workout-Task", taskID)
	answer := httptest.NewRecorder()
	if err := h.ServeModuleCompat(answer, req, "/assistant/health/workouts"); err != nil {
		return err
	}
	if answer.Code != http.StatusOK {
		return fmt.Errorf("health workout receipt failed: status %d", answer.Code)
	}
	return nil
}

type healthCompatStatusWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *healthCompatStatusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *healthCompatStatusWriter) Write(p []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(p)
}

// Unwrap lets http.ResponseController reach the underlying flusher.
func (w *healthCompatStatusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
