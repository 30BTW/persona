package extwire

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

type StorageRequestID string
type InstallPreviewID string

// StorageOffer is private to the owner. Only an installation preview can
// offer a fresh start. Existing installations can only reconnect if unused.
type StorageOffer struct {
	Items          []KeptSpace      `json:"items"`
	EmptyRequestID StorageRequestID `json:"empty_request_id,omitempty"`
	Occupied       bool             `json:"occupied,omitempty"`
}

type KeptSpace struct {
	Source      string           `json:"source"`
	Generation  time.Time        `json:"generation"`
	RetiredAt   time.Time        `json:"retired_at"`
	Bytes       int64            `json:"bytes"`
	Records     int64            `json:"records,omitempty"`
	ManagedKeys bool             `json:"managed_keys,omitempty"`
	RequestID   StorageRequestID `json:"request_id,omitempty"`
}

// StorageConfirmation owns the main preview ID. An older server that skips
// this field has no preview to install, even for a pack or an upgrade.
type StorageConfirmation struct {
	PreviewID InstallPreviewID            `json:"preview_id"`
	Choices   map[string]StorageRequestID `json:"choices"`
}

// StorageRestoreRequest is the exact payload used for restore receipts on both paths.
type StorageRestoreRequest struct {
	Source    string           `json:"source"`
	RequestID StorageRequestID `json:"request_id"`
}

func (in StorageRestoreRequest) Fingerprint() string {
	canonical, _ := json.Marshal(in)
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}
