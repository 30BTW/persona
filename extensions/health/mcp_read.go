package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

var errReadArgs = &ext.Error{Code: "invalid_params", Message: "Check the Health tool arguments against its input schema."}

// Model arguments are opaque on the wire. Reject explicit nulls and blanks
// before they can turn a detail lookup or a filter into a broader list.
func readArgs(raw wire.MCPToolArguments, dst any) error {
	if len(raw) == 0 {
		return nil
	}
	if strictJSONDecode(raw, dst, strictJSONOptions{MaxBytes: 16 << 10, ExactKeys: true, DisallowUnknownFields: true}) != nil {
		return errReadArgs
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return errReadArgs
	}
	for k, v := range fields {
		if v == nil {
			return errReadArgs
		}
		if value, ok := v.(string); ok {
			if strings.TrimSpace(value) != value || value == "" || strings.IndexFunc(value, unicode.IsControl) >= 0 {
				return errReadArgs
			}
			switch k {
			case "query":
				if utf8.RuneCountInString(value) > 160 {
					return errReadArgs
				}
			case "muscle":
				if utf8.RuneCountInString(value) > 64 {
					return errReadArgs
				}
			case "cursor":
				if len(value) > 2048 {
					return errReadArgs
				}
			default:
				if len(value) > 128 {
					return errReadArgs
				}
			}
		}
	}
	return nil
}

func (svc *service) callHealthRead(ctx context.Context, p wire.MCPToolCallParams) (any, error) {
	value, err := svc.healthRead(ctx, p)
	if err == nil {
		data, marshalErr := json.Marshal(value)
		if marshalErr == nil {
			return wire.MCPToolCallResult{Text: string(data)}, nil
		}
	}
	if errors.Is(err, errReadArgs) {
		return nil, errReadArgs
	}
	if errors.Is(err, strength.ErrHistoryPending) {
		return nil, &ext.Error{Code: "unavailable", Message: "Health history is still loading. Repeat the same read to continue."}
	}
	return nil, &ext.Error{Code: "unavailable", Message: "Health data is unavailable."}
}

func (svc *service) healthRead(ctx context.Context, p wire.MCPToolCallParams) (any, error) {
	switch p.Contribution {
	case "health_context", "health_intake_settings":
		if err := readArgs(p.Args, &struct{}{}); err != nil {
			return nil, err
		}
		return svc.readSettings(ctx, p.Contribution == "health_context")
	}
	st := svc.currentStrength()
	if st == nil {
		return nil, strength.ErrUnavailable
	}
	switch p.Contribution {
	case "health_catalog_search":
		var a struct {
			Query           string `json:"query"`
			Muscle          string `json:"muscle"`
			IncludeArchived bool   `json:"include_archived"`
		}
		if err := readArgs(p.Args, &a); err != nil {
			return nil, err
		}
		return st.SearchExercises(ctx, a.Query, a.Muscle, a.IncludeArchived)
	case "health_plans":
		var a struct {
			ID strength.PlanID `json:"plan_id"`
		}
		if err := readArgs(p.Args, &a); err != nil {
			return nil, err
		}
		return st.ReadPlans(strength.BoundedHistory(ctx), a.ID)
	case "health_summary":
		return svc.readSummary(ctx, st, p.Args)
	case "health_workouts":
		return svc.readWorkouts(ctx, st, p.Args)
	}
	return nil, errReadArgs
}

func (svc *service) readSettings(ctx context.Context, withContext bool) (any, error) {
	in := svc.currentIntake()
	if in == nil {
		return nil, intake.ErrUnavailable
	}
	state, err := in.Items(ctx)
	if err != nil {
		return nil, err
	}
	settings, err := in.Settings(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"water_enabled":   slices.Contains(state.Items, intake.ItemWater),
		"protein_enabled": slices.Contains(state.Items, intake.ItemProtein),
		"water":           settings.Water,
		"protein":         settings.Protein,
		"time_zone":       svc.currentLocation().String(),
	}
	if !withContext {
		return out, nil
	}
	out["strength_enabled"] = slices.Contains(state.Items, intake.ItemStrength)
	out["enabled_items"] = itemsToStrings(state.Items)
	out["phone"] = svc.phoneContext(ctx)
	guidance, _ := healthItemGuidance(state.Items)
	out["guidance"] = strings.Join(guidance, " ")
	tools := map[string]string{}
	for _, tool := range about.Contributes.McpTools {
		if tool.Access == wire.MCPToolAccessRead && svc.offers(ext.MCPToolsNamespace, string(tool.ID)) {
			tools[string(tool.ID)] = tool.Description
		}
	}
	out["read_tools"] = tools
	return out, nil
}

type phoneStatus struct {
	Availability         devices.Availability `json:"availability"`
	Name                 string               `json:"name,omitempty"`
	SelectedID           string               `json:"selected_id,omitempty"`
	Online               *bool                `json:"online,omitempty"`
	Permission           devices.Permission   `json:"permission,omitempty"`
	SnapshotAt           time.Time            `json:"snapshot_at,omitzero"`
	OfflineSummaryAt     time.Time            `json:"offline_summary_at,omitzero"`
	OfflineSummaryStatus string               `json:"offline_summary_status,omitempty"`
}

func (svc *service) phoneContext(ctx context.Context) phoneStatus {
	unknown := phoneStatus{Availability: devices.AvailabilityUnknown}
	d := svc.currentDevices()
	if d == nil {
		return unknown
	}
	overview, err := d.SelectedOverview(ctx)
	result := phoneStatus{SelectedID: overview.SelectedID, Availability: overview.Availability}
	if err != nil {
		result.Availability = devices.AvailabilityUnknown
	}
	if overview.SelectedID == "" {
		return result
	}
	for _, device := range overview.Devices {
		if device.ID == overview.SelectedID {
			result.Name = device.Name
			result.Online = &device.Online
			result.Permission = device.Permission
			result.SnapshotAt = device.SnapshotAt
			break
		}
	}
	cache := svc.currentOfflineCache()
	result.OfflineSummaryStatus = "unavailable"
	if cache != nil {
		summary, err := cache.activitySummary(ctx, overview.SelectedID, svc.clock.Now())
		if err == nil {
			result.OfflineSummaryStatus = "none"
			if !summary.AsOf.IsZero() {
				result.OfflineSummaryAt = summary.AsOf
				result.OfflineSummaryStatus = "available"
			}
		}
	}
	if d.SelectedDevice() != overview.SelectedID {
		return unknown
	}
	return result
}
