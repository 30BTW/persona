package knowledge

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// kbArchiveMaintenanceEnv controls non-urgent maintenance steps inside kbArchiveLane
// (startup passes, chat compression, project rewrites/finish, recording prune/summaries,
// duplicate project merge, Moments linking, item collection/tagging, Lark minutes, and daily prune).
// Connector ingestion (chat and source archiving), timezone rezone, and live room/hub sweeps always run
// so messages are never dropped.
//
// Supported values (case-insensitive, trimmed):
//   - "", "normal", "on", "true", "1": run maintenance normally (default).
//   - "pause", "paused", "off", "false", "0": pause non-urgent maintenance steps.
//   - Positive Go duration (e.g. "15m", "30m", "1h"): throttle non-urgent maintenance to at most once per interval.
const kbArchiveMaintenanceEnv = "PERSONA_KB_ARCHIVE_MAINTENANCE"

type kbArchiveMaintenancePolicy struct {
	mode     string
	paused   bool
	interval time.Duration
}

func parseKBArchiveMaintenance(raw string) (kbArchiveMaintenancePolicy, error) {
	v := strings.TrimSpace(raw)
	switch strings.ToLower(v) {
	case "", "normal", "on", "true", "1":
		return kbArchiveMaintenancePolicy{mode: "normal"}, nil
	case "pause", "paused", "off", "false", "0":
		return kbArchiveMaintenancePolicy{mode: "pause", paused: true}, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		if err == nil {
			err = fmt.Errorf("duration must be positive")
		}
		return kbArchiveMaintenancePolicy{mode: "normal"}, err
	}
	return kbArchiveMaintenancePolicy{mode: d.String(), interval: d}, nil
}

// kbArchiveMaintenanceAllowed reports whether non-urgent maintenance steps should run in this archive lane round.
// Only the archive lane reads and mutates r.
func (c *Component) kbArchiveMaintenanceAllowed(r *Rounds, now time.Time) bool {
	raw := os.Getenv(kbArchiveMaintenanceEnv)
	policy, err := parseKBArchiveMaintenance(raw)
	if err != nil {
		if raw != r.maintenanceInvalid {
			r.maintenanceInvalid = raw
			c.host.Logf("kb: archive lane: ignoring invalid %s=%q (%v); running maintenance normally", kbArchiveMaintenanceEnv, raw, err)
		}
	} else {
		r.maintenanceInvalid = ""
	}
	if r.maintenanceMode == "" && policy.mode == "normal" {
		r.maintenanceMode = policy.mode
	} else if policy.mode != r.maintenanceMode {
		r.maintenanceMode = policy.mode
		switch {
		case policy.paused:
			c.host.Logf("INFO kb: archive lane: non-urgent maintenance paused (%s=%s); connector ingestion continues", kbArchiveMaintenanceEnv, strings.TrimSpace(raw))
		case policy.interval > 0:
			c.host.Logf("INFO kb: archive lane: non-urgent maintenance throttled to every %s (%s); connector ingestion continues", policy.interval, kbArchiveMaintenanceEnv)
		default:
			c.host.Logf("INFO kb: archive lane: non-urgent maintenance resumed (normal)")
		}
	}
	if policy.paused || c.archiveControl.paused() {
		return false
	}
	if policy.interval > 0 && !r.maintenanceAt.IsZero() && now.Sub(r.maintenanceAt) < policy.interval {
		return false
	}
	r.maintenanceAt = now
	return true
}
