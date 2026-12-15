// Package integrationscompat keeps the settings fields older clients still send and read after Integrations v2 became
// the only Settings view: the compatibility value they read, a write that asks to turn it off or expected another
// value, and the expected revision an older channel editor leaves out. The assistant's root package moved it here
// whole (#31033); its profile and channel routes call it.
//
// It writes the refusals to the request's response, so it is application code.
//
//persona:layer application
package integrationscompat

import (
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Older clients still read this field to choose their Settings view.
//
// Deprecated: Only the profile flag needs this value (assistant.integrations-v2-boolean).
const IntegrationsV2CompatibilityValue = true

// Deprecated: Keep the old flag and write check for older clients
// (assistant.integrations-v2-boolean and assistant.expected-integrations-v2).
func AcceptIntegrationsV2Write(w http.ResponseWriter, requested, expected *bool) bool {
	if requested == nil {
		return true
	}
	if !*requested {
		apierr.WriteCode(w, http.StatusConflict, "integrations_v2_graduated", i18n.Err("assistant-profile.integrations_v2_graduated"))
		return false
	}
	if expected != nil && *expected != IntegrationsV2CompatibilityValue {
		apierr.WriteCode(w, http.StatusConflict, "configuration_conflict", i18n.Err("extension-status.settings_moved"))
		return false
	}
	return true
}

func ChannelExpectedRevision(raw json.RawMessage, snapshot string) (string, error) {
	if raw == nil {
		// Older editors use the snapshot captured before request decoding.
		return snapshot, nil
	}
	var revision string
	err := json.Unmarshal(raw, &revision)
	return revision, err
}
