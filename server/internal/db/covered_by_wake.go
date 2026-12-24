package db

import "time"

// CoveredByWakeMarker is the durable idempotency record for one covered-by source/target terminal generation.
type CoveredByWakeMarker struct {
	Key    string    `json:"key"`
	At     time.Time `json:"at"`
	Target string    `json:"target,omitempty"`
}

// CoveredByDoneSignal is the persisted covered-by wake payload; an empty HealthReason is the terminal look-back.
type CoveredByDoneSignal struct {
	TargetID     string `json:"target_id"`
	Outcome      string `json:"outcome"`
	HealthReason string `json:"health_reason,omitempty"`
	HealthHours  int    `json:"health_hours,omitempty"`
}
