package tooltelemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/toolfold"
)

var ErrPinsChanged = errors.New("capability pinning changed before approval")

// Pinning reads the same overrides used by the capabilities route and discovery.
func (c *Component) Pinning(ctx context.Context) (assistantwire.CapabilityPinning, error) {
	p, err := c.readPins(ctx)
	return p.wire(), err
}

// PinEdit captures the settings state an owner is asked to approve.
type PinEdit struct {
	before, after pins
	changes       []assistantwire.CapabilityPin
	reset         bool
}

// PreparePinEdit validates an update without writing it, using the same eager-tool gates as the HTTP route.
func (c *Component) PreparePinEdit(ctx context.Context, raw json.RawMessage, sensitivity func() func(string) toolfold.Sensitivity,
	catalog func() Catalog) (PinEdit, error) {
	var update assistantwire.CapabilityPinUpdate
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if !json.Valid(raw) || decoder.Decode(&update) != nil {
		return PinEdit{}, i18n.Err("assistant-capabilities.invalid_update")
	}
	changes, err := pinChanges(update)
	if err != nil {
		return PinEdit{}, err
	}
	if _, err := validateEagerTools(changes, sensitivity, catalog); err != nil {
		return PinEdit{}, err
	}
	before, err := c.readPins(ctx)
	if err != nil {
		return PinEdit{}, err
	}
	after := maps.Clone(before)
	if update.ResetAll {
		clear(after)
	}
	after.apply(changes)
	return PinEdit{before: before, after: after, changes: changes, reset: update.ResetAll}, nil
}

// Preview returns the full approved values and the exact inverse patch. The inverse leaves other pins alone.
func (e PinEdit) Preview() (before, after string, restore assistantwire.CapabilityPinUpdate) {
	undo := make(pins)
	for key, mode := range e.before {
		if e.after[key] != mode {
			undo[key] = mode
		}
	}
	for key := range e.after {
		if _, existed := e.before[key]; !existed {
			undo[key] = assistantwire.CapabilityPinDefault
		}
	}
	b, _ := json.MarshalIndent(e.before.wire(), "", "  ")
	a, _ := json.MarshalIndent(e.after.wire(), "", "  ")
	return string(b), string(a), assistantwire.CapabilityPinUpdate{Updates: undo.wire().Overrides}
}

func (e PinEdit) Reset() bool { return e.reset }

// CommitPinEdit checks the approved before-image inside the same write lock used by the HTTP route.
func (c *Component) CommitPinEdit(ctx context.Context, edit PinEdit, sensitivity func() func(string) toolfold.Sensitivity,
	catalog func() Catalog) (assistantwire.CapabilityPinning, error) {
	if _, err := validateEagerTools(edit.changes, sensitivity, catalog); err != nil {
		return assistantwire.CapabilityPinning{}, err
	}
	store := c.database()
	if store == nil {
		return assistantwire.CapabilityPinning{}, errDatabaseUnavailable
	}
	after := edit.after.wire()
	_, err := store.UpdateSetting(ctx, pinningKey, func(raw json.RawMessage) (json.RawMessage, error) {
		current, err := decodePins(raw)
		if err != nil {
			return nil, err
		}
		if !maps.Equal(current, edit.before) {
			return nil, ErrPinsChanged
		}
		return json.Marshal(after)
	})
	return after, err
}

func (c *Component) usageReport(ctx context.Context, reply assistantwire.CapabilityUsage, scene toolfold.Scene,
	catalog func() Catalog, sensitivity func() func(string) toolfold.Sensitivity, now time.Time) (assistantwire.CapabilityUsage, error) {
	p, err := c.readPins(ctx)
	if err != nil {
		return reply, err
	}
	rows, err := c.usageRows(ctx, reply)
	if err != nil {
		return reply, err
	}
	return summarizeUsage(reply, scene, rows, catalog(), p, sensitivity(), now), nil
}

// WeeklyUsageForSettings uses the dashboard's budget and recommendations, omitting unused, unremarkable rows.
func (c *Component) WeeklyUsageForSettings(ctx context.Context, catalog func() Catalog, sensitivity func() func(string) toolfold.Sensitivity) (string, error) {
	now := time.Now()
	window, scene, _ := usageWindow("7d", "all", now)
	report, err := c.usageReport(ctx, window, scene, catalog, sensitivity, now)
	if err != nil {
		return "", err
	}
	report.Items = slices.DeleteFunc(report.Items, func(item assistantwire.CapabilityUsageEntry) bool {
		return item.CallsTotal == 0 && item.Recommendation == assistantwire.CapabilityRecommendNone && item.PinOverride == assistantwire.CapabilityPinDefault
	})
	raw, err := json.Marshal(report)
	return string(raw), err
}
