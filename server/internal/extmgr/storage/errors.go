package storage

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/extension"
)

// Classify gives the public code, message key and owner HTTP status without
// exposing private storage errors to an extension or owner response.
func Classify(err error) (code, key string, status int) {
	switch {
	case errors.Is(err, extension.ErrClaimedStorage):
		return "storage_claimed", "claimed", http.StatusConflict
	case errors.Is(err, extension.ErrStorageOccupied):
		return "restore_occupied", "restore_occupied", http.StatusConflict
	case errors.Is(err, extension.ErrStorageChoiceChanged):
		return "restore_changed", "restore_changed", http.StatusConflict
	case errors.Is(err, ErrDenied):
		return extension.CodePermissionDenied, "denied", http.StatusForbidden
	case errors.Is(err, ErrInvalid):
		return "invalid_params", "invalid", http.StatusBadRequest
	case errors.Is(err, ErrQuota):
		return "storage_quota", "quota", http.StatusInsufficientStorage
	case errors.Is(err, ErrConflict):
		return "storage_conflict", "conflict", http.StatusConflict
	case errors.Is(err, ErrNotFound):
		return "not_found", "not_found", http.StatusBadRequest
	case errors.Is(err, ErrStale):
		return "storage_retired", "retired", http.StatusConflict
	case errors.Is(err, ErrExpired):
		return "storage_expired", "expired", http.StatusBadRequest
	case errors.Is(err, ErrCorrupt):
		return "storage_corrupt", "corrupt", http.StatusBadRequest
	case errors.Is(err, ErrBusy):
		return "storage_busy", "busy", http.StatusTooManyRequests
	case errors.Is(err, ErrUnknown), errors.As(err, new(*extension.CommitUnknownError)):
		return "storage_unknown", "unknown", http.StatusServiceUnavailable
	case errors.Is(err, context.Canceled):
		return "storage_canceled", "canceled", http.StatusBadRequest
	case errors.Is(err, context.DeadlineExceeded):
		return "storage_timeout", "timeout", http.StatusBadRequest
	}
	return "storage_unavailable", "unavailable", http.StatusServiceUnavailable
}
