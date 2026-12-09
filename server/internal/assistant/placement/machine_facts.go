package placement

import (
	"math"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// MachineFact makes unknown distinct from a measured zero, with a reason the model can relay.
type MachineFact struct {
	Value  any    `json:"value"`
	Reason string `json:"reason,omitempty"`
}

// KnownFact wraps a measured machine fact value.
func KnownFact(v any) MachineFact { return MachineFact{Value: v} }

// UnknownFact marks an unavailable machine fact with a machine-readable reason.
func UnknownFact(reason string) MachineFact { return MachineFact{Reason: reason} }

// NetworkRateFact exposes an existing node rate only when it is a measured, non-negative finite number.
// A missing rate covers a first sample, an older node, or a failed read; an invalid rate is kept distinct.
func NetworkRateFact(value *float64) (MachineFact, *float64) {
	if value == nil {
		return UnknownFact("network_rate_not_reported"), nil
	}
	if *value < 0 || math.IsNaN(*value) || math.IsInf(*value, 0) {
		return UnknownFact("network_rate_missing_or_ambiguous"), nil
	}
	v := *value
	return KnownFact(v), &v
}

// MachineFacts is the per-machine resource snapshot returned by machines_list.
type MachineFacts struct {
	ID                   string       `json:"id"`
	Name                 string       `json:"name"`
	State                string       `json:"state"`
	StateReason          MachineFact  `json:"state_reason"`
	OS                   MachineFact  `json:"os"`
	Cores                MachineFact  `json:"cores"`
	CPUBusyPercent       MachineFact  `json:"cpu_busy_percent"`
	Load                 MachineFact  `json:"load_1m"`
	MemoryAvailableBytes MachineFact  `json:"memory_available_bytes"`
	Swap                 MachineFact  `json:"swap_bytes"`
	DiskFreeBytes        MachineFact  `json:"disk_free_bytes"`
	RxBytesPerSec        MachineFact  `json:"rx_bytes_per_sec"`
	TxBytesPerSec        MachineFact  `json:"tx_bytes_per_sec"`
	BatteryPercent       *MachineFact `json:"battery_percent,omitempty"`
	BatteryCharging      *MachineFact `json:"battery_charging,omitempty"`
	TempC                *MachineFact `json:"temp_c,omitempty"`
	SampleAgeSeconds     MachineFact  `json:"sample_age_seconds"`
	WorkingAgents        MachineFact  `json:"working_agents"`
	FailingLaunchers     MachineFact  `json:"failing_launchers"`
	NodeOutdated         MachineFact  `json:"node_outdated"`
	// SecretFill: whether browser_run / computer_run may fill secrets there (secretFillFact), and if not, why.
	SecretFill MachineFact `json:"secret_fill"`
}

// ConnectionReason follows the same categories as the machine page; unknown errors are not guessed.
func ConnectionReason(err string) string {
	t := strings.ToLower(err)
	for _, group := range []struct {
		name  string
		terms []string
	}{
		{"authentication", []string{"permission denied", "publickey", "authentication", "unauthorized", "unauthorised", "invalid token", "invalid_token", "forbidden", "host key verification", "access denied", "401", "403"}},
		{"version", []string{"version mismatch", "protocol version", "unknown method", "incompatible"}},
		{"timeout", []string{"timed out", "timeout", "deadline exceeded", "no pong"}},
		{"unreachable", []string{"refused", "no route", "unreachable", "could not resolve", "no such host", "network is", "connection reset", "connection closed", "connection lost", "broken pipe", "eof", "node exited", "waiting for", "lookup ", "dial "}},
	} {
		for _, term := range group.terms {
			if strings.Contains(t, term) {
				return group.name
			}
		}
	}
	return "unknown"
}

// PlatformOS returns the normalized lowercase OS name reported for machine m.
func PlatformOS(m *proto.Machine) string {
	if m == nil {
		return ""
	}
	if m.System != nil && strings.TrimSpace(m.System.OS) != "" {
		return strings.ToLower(strings.TrimSpace(m.System.OS))
	}
	return strings.ToLower(strings.TrimSpace(m.OS))
}

// PlatformArch returns the normalized lowercase architecture reported for machine m.
func PlatformArch(m *proto.Machine) string {
	if m == nil {
		return ""
	}
	if m.System != nil && strings.TrimSpace(m.System.Arch) != "" {
		return strings.ToLower(strings.TrimSpace(m.System.Arch))
	}
	return strings.ToLower(strings.TrimSpace(m.Arch))
}

// ResolveWorkingCount picks the active working-agent count for headroom scoring while respecting
// extension privacy-space isolation.
func ResolveWorkingCount(summaryWorking *int, fleetWorking int, hasFleetWorking bool, claudeProcs *int, excludeSpaces bool) *int {
	var workingPtr *int
	switch {
	case excludeSpaces && summaryWorking != nil:
		w := *summaryWorking
		workingPtr = &w
	case !excludeSpaces:
		if hasFleetWorking {
			w := fleetWorking
			workingPtr = &w
		} else if summaryWorking != nil {
			w := *summaryWorking
			workingPtr = &w
		}
	}
	if workingPtr == nil && claudeProcs != nil {
		w := max(*claudeProcs, 0)
		workingPtr = &w
	}
	return workingPtr
}
