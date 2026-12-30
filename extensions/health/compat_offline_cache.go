package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	compatOfflineCachePath = compatPrefix + "/assistant/health/offline-cache"
	offlineCacheTTLHours   = 48
	offlineCacheTTL        = offlineCacheTTLHours * time.Hour
	offlineCacheDeviceID   = "X-Persona-Device-Id"
	offlineCacheDeviceName = "X-Persona-Device-Name"
	offlineCacheClient     = "X-Persona-Client"
)

var offlineCacheDeviceIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func (svc *service) registerCompatOfflineCacheRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+compatOfflineCachePath+"/settings", svc.compatGetOfflineCacheSettings)
	mux.HandleFunc("PUT "+compatOfflineCachePath+"/settings", svc.compatPutOfflineCacheSettings)
	mux.HandleFunc("PUT "+compatOfflineCachePath+"/summary", svc.compatPutOfflineCacheSummary)
	mux.HandleFunc("DELETE "+compatOfflineCachePath, svc.compatDeleteOfflineCache)
}

func compatHeader(r *http.Request, key string) string {
	if values := r.Header.Values(key); len(values) == 1 {
		return strings.TrimSpace(values[0])
	}
	return ""
}

func validOfflineCacheDeviceID(id string) bool {
	return id != "self" && !strings.HasPrefix(id, "extension:") && offlineCacheDeviceIDPattern.MatchString(id)
}

func offlineCachePlatformRejected(client string) bool {
	platform, _, _ := strings.Cut(strings.ToLower(client), "/")
	switch {
	case strings.Contains(platform, "ipad"),
		strings.Contains(platform, "android"),
		strings.Contains(platform, "macos"),
		platform == "mac",
		strings.HasPrefix(platform, "mac-"),
		platform == "web",
		strings.HasPrefix(platform, "web-"),
		strings.Contains(platform, "windows"),
		strings.Contains(platform, "linux"),
		strings.Contains(platform, "watchos"),
		strings.Contains(platform, "visionos"):
		return true
	}
	// Older iPhone clients may omit the platform hint.
	return false
}

func offlineCacheSafeDeviceName(name string) string {
	var clean strings.Builder
	for _, r := range name {
		if isControlRune(r) || isBidiFormat(r) {
			continue
		}
		clean.WriteRune(r)
		if clean.Len() >= 64 {
			break
		}
	}
	return strings.TrimSpace(clean.String())
}

func writeOfflineCacheError(w http.ResponseWriter, status int, code, message string) {
	body := map[string]string{"error": message, "code": code}
	if status == http.StatusForbidden {
		body["delivered"] = "none"
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func offlineCacheUnavailable(w http.ResponseWriter) {
	writeOfflineCacheError(w, http.StatusServiceUnavailable, "offline_cache_unavailable", "Health offline cache is unavailable.")
}

func (svc *service) currentOfflineCache() *offlineCacheStore {
	svc.runtimeMu.RLock()
	defer svc.runtimeMu.RUnlock()
	return svc.offlineCache
}

func (svc *service) compatGetOfflineCacheSettings(w http.ResponseWriter, r *http.Request) {
	store := svc.currentOfflineCache()
	if store == nil {
		offlineCacheUnavailable(w)
		return
	}
	settings, devices, err := store.status(r.Context(), svc.clock.Now())
	if err != nil {
		offlineCacheUnavailable(w)
		return
	}
	compatWriteJSON(w, http.StatusOK, struct {
		offlineCacheSettings
		TTLHours int                      `json:"ttl_hours"`
		Devices  []offlineCacheDeviceMeta `json:"devices"`
	}{settings, offlineCacheTTLHours, devices})
}

func (svc *service) compatPutOfflineCacheSettings(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Enabled  *bool  `json:"enabled"`
		Revision *int64 `json:"revision"`
	}
	if err := compatDecodeJSON(r, w, 4<<10, &payload, true, true); err != nil ||
		payload.Enabled == nil || payload.Revision == nil || *payload.Revision < 0 {
		writeOfflineCacheError(w, http.StatusBadRequest, "invalid_offline_cache_settings", "enabled and non-negative revision are required.")
		return
	}
	store := svc.currentOfflineCache()
	if store == nil {
		offlineCacheUnavailable(w)
		return
	}
	current, purged, err := store.setEnabled(r.Context(), *payload.Enabled, *payload.Revision)
	if errors.Is(err, errOfflineCacheRevision) {
		compatWriteJSON(w, http.StatusConflict, struct {
			Error    string               `json:"error"`
			Code     string               `json:"code"`
			Settings offlineCacheSettings `json:"settings"`
		}{"Health offline cache settings changed concurrently.", "revision_conflict", current})
		return
	}
	if err != nil {
		offlineCacheUnavailable(w)
		return
	}
	compatWriteJSON(w, http.StatusOK, struct {
		offlineCacheSettings
		TTLHours int   `json:"ttl_hours"`
		Purged   int64 `json:"purged"`
	}{current, offlineCacheTTLHours, purged})
}

func (svc *service) compatPutOfflineCacheSummary(w http.ResponseWriter, r *http.Request) {
	deviceID := compatHeader(r, offlineCacheDeviceID)
	if !validOfflineCacheDeviceID(deviceID) {
		writeOfflineCacheError(w, http.StatusForbidden, "paired_device_required", "A paired full-role device credential is required.")
		return
	}
	client := compatHeader(r, offlineCacheClient)
	if offlineCachePlatformRejected(client) {
		writeOfflineCacheError(w, http.StatusForbidden, "unsupported_platform", "Only iPhone clients may upload Health offline summary snapshots.")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, offlineCacheSummaryMaxBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeOfflineCacheError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "Health offline summary snapshot exceeds 256 KB limit.")
			return
		}
		writeOfflineCacheError(w, http.StatusBadRequest, "invalid_offline_cache_summary", "Failed to read request body.")
		return
	}
	summary, err := validateOfflineCacheSummary(body, svc.clock.Now().UTC())
	if err != nil {
		writeOfflineCacheError(w, http.StatusBadRequest, "invalid_offline_cache_summary", err.Error())
		return
	}
	store := svc.currentOfflineCache()
	if store == nil {
		offlineCacheUnavailable(w)
		return
	}
	summary.CredentialID = deviceID
	summary.DeviceName = offlineCacheSafeDeviceName(compatHeader(r, offlineCacheDeviceName))
	summary.ClientHint = client
	unchanged, err := store.putSummary(r.Context(), summary)
	if errors.Is(err, errOfflineCacheDisabled) {
		writeOfflineCacheError(w, http.StatusConflict, "offline_cache_disabled", "Health offline cache is disabled.")
		return
	}
	if err != nil {
		offlineCacheUnavailable(w)
		return
	}
	compatWriteJSON(w, http.StatusOK, struct {
		Unchanged    bool   `json:"unchanged"`
		AsOf         string `json:"as_of"`
		ExpiresAt    string `json:"expires_at"`
		MetricsCount int    `json:"metrics_count"`
		PayloadBytes int    `json:"payload_bytes"`
	}{
		Unchanged: unchanged, AsOf: summary.AsOf.Format(time.RFC3339), ExpiresAt: summary.ExpiresAt.Format(time.RFC3339),
		MetricsCount: len(summary.Metrics), PayloadBytes: summary.PayloadBytes,
	})
}

func (svc *service) compatDeleteOfflineCache(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query["credential_id"]) > 1 {
		writeOfflineCacheError(w, http.StatusBadRequest, "invalid_credential_id", "Invalid credential_id.")
		return
	}
	target := strings.TrimSpace(query.Get("credential_id"))
	switch {
	case target == "self":
		target = compatHeader(r, offlineCacheDeviceID)
		if !validOfflineCacheDeviceID(target) {
			writeOfflineCacheError(w, http.StatusForbidden, "paired_device_required", "credential_id=self requires a paired device credential.")
			return
		}
	case len(target) > 128:
		writeOfflineCacheError(w, http.StatusBadRequest, "invalid_credential_id", "credential_id is too long.")
		return
	case target != "" && !validOfflineCacheDeviceID(target):
		writeOfflineCacheError(w, http.StatusBadRequest, "invalid_credential_id", "Invalid credential_id.")
		return
	}
	store := svc.currentOfflineCache()
	if store == nil {
		offlineCacheUnavailable(w)
		return
	}
	deleted, err := store.deleteSummaries(r.Context(), target)
	if err != nil {
		offlineCacheUnavailable(w)
		return
	}
	compatWriteJSON(w, http.StatusOK, struct {
		Deleted int64 `json:"deleted"`
	}{deleted})
}
