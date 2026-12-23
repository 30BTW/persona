package devicewire_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestDevicePrefCatalogMatchesSchemaKeysAndValues(t *testing.T) {
	opts := devicewire.DevicePrefOptions()
	if len(opts) != len(devicewire.DevicePrefKeys) {
		t.Fatalf("catalog has %d options, schema has %d keys", len(opts), len(devicewire.DevicePrefKeys))
	}
	seen := make(map[devicewire.DevicePrefKey]bool, len(opts))
	for _, opt := range opts {
		if !opt.Key.Valid() {
			t.Errorf("catalog key %q is not valid in schema", opt.Key)
		}
		if seen[opt.Key] {
			t.Errorf("duplicate catalog key %q", opt.Key)
		}
		seen[opt.Key] = true
		if opt.Gesture {
			if len(opt.Values) != 0 {
				t.Errorf("gesture key %q should not declare writable values: %v", opt.Key, opt.Values)
			}
			continue
		}
		if len(opt.Values) == 0 {
			t.Errorf("non-gesture key %q declares no allowed values", opt.Key)
		}
		for _, v := range opt.Values {
			if !v.Valid() {
				t.Errorf("key %q allows invalid wire value %q", opt.Key, v)
			}
		}
	}
	for _, key := range devicewire.DevicePrefKeys {
		if !seen[key] {
			t.Errorf("schema key %q missing from catalog", key)
		}
	}
	confirm, ok := devicewire.LookupDevicePrefOption(devicewire.DevicePrefKeyDeviceConfirmOutwardActions)
	if !ok || !confirm.Protected {
		t.Fatalf("confirm_outward_actions must remain protected: %+v", confirm)
	}
	filtered := devicewire.FilterDevicePrefOptions("staged_new_agent")
	if len(filtered) != 1 || filtered[0].Key != devicewire.DevicePrefKeyDeviceLabsStagedNewAgent {
		t.Fatalf("filter staged_new_agent = %+v", filtered)
	}
	if !slices.Contains(filtered[0].Values, devicewire.DevicePrefValueOn) || !slices.Contains(filtered[0].Values, devicewire.DevicePrefValueOff) {
		t.Fatalf("staged_new_agent values = %v", filtered[0].Values)
	}
}
