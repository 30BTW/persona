package mcp

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
)

func menuSlotInput() map[string]any {
	return object(map[string]any{
		"date": str("YYYY-MM-DD within the next 14 days including today."),
		"slot": map[string]any{"type": "string", "enum": []string{"breakfast", "lunch", "dinner", "snack"}, "description": "Choose the owner's requested meal time."},
	}, "date", "slot")
}

func menuInput() map[string]any {
	menu := object(map[string]any{
		"slots":          map[string]any{"type": "array", "minItems": 1, "maxItems": rules.MaxMenuSlots, "items": menuSlotInput(), "description": "Distinct dates and meal times. Keep occupied meals."},
		"recipe_ids":     map[string]any{"type": "array", "minItems": 1, "maxItems": rules.MaxMenuRecipes, "items": str("One saved recipe ID."), "description": "Optional shortlist. Use only recipes in this list."},
		"max_minutes":    map[string]any{"type": "integer", "minimum": 1, "maximum": rules.MaxMenuMinutes, "description": "Optional cooking time limit per recipe. Excludes unknown durations."},
		"max_per_recipe": map[string]any{"type": "integer", "minimum": 1, "maximum": rules.MaxMenuSlots, "description": "Maximum uses of each recipe among new meals. Default 1."},
	}, "slots")
	menu["description"] = "Requested meal times and optional recipe limits. Use the exact same menu for the preview and the confirmed schedule."
	return menu
}

func menuField(key string, raw json.RawMessage) bool {
	switch key {
	case "menu":
		return mealFields(raw, menuInput())
	case "slots":
		var slots []json.RawMessage
		if json.Unmarshal(raw, &slots) != nil || len(slots) == 0 || len(slots) > rules.MaxMenuSlots {
			return false
		}
		for _, slot := range slots {
			if !mealFields(slot, menuSlotInput()) {
				return false
			}
		}
		return true
	case "recipe_ids":
		var ids []string
		if json.Unmarshal(raw, &ids) != nil || len(ids) == 0 || len(ids) > rules.MaxMenuRecipes {
			return false
		}
		for _, id := range ids {
			if id == "" || len(id) > 128 || strings.TrimSpace(id) != id {
				return false
			}
		}
		return true
	case "max_minutes", "max_per_recipe":
		var n int
		upper := rules.MaxMenuMinutes
		if key == "max_per_recipe" {
			upper = rules.MaxMenuSlots
		}
		return json.Unmarshal(raw, &n) == nil && n >= 1 && n <= upper
	}
	return false
}
