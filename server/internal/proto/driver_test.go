package proto

import (
	"encoding/json"
	"testing"
)

// oldLauncherWire is a representative Launcher payload from a node built
// before the driver descriptor field existed. It must decode with Driver nil
// and keep every legacy field.
const oldLauncherWire = `{
  "name": "claude",
  "base_url": "",
  "model": "",
  "agent": "claude",
  "prompt_optional": false,
  "run_here": true,
  "permission_modes": ["default","acceptEdits","plan","auto","bypassPermissions"],
  "assistant": true,
  "auto_accept": false,
  "display_name": "Claude Code",
  "model_run": true,
  "inbox_policy": true,
  "guest_isolation": false
}`

func TestLauncherWithoutDriverDecodesAsNil(t *testing.T) {
	var l Launcher
	if err := json.Unmarshal([]byte(oldLauncherWire), &l); err != nil {
		t.Fatalf("old launcher wire failed to decode: %v", err)
	}
	if l.Driver != nil {
		t.Fatalf("old launcher produced a driver descriptor: %+v", l.Driver)
	}
	if l.Name != "claude" || l.Agent != "claude" || !l.RunHere || !l.Assistant || !l.ModelRun || !l.InboxPolicy {
		t.Fatalf("legacy fields not preserved: %+v", l)
	}
	if got := l.PermissionModes.List(); len(got) != len(PermissionModes) {
		t.Fatalf("permission modes = %v, want all %d", got, len(PermissionModes))
	}

	// Re-marshalling an old launcher must not invent a driver block.
	raw, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	var again map[string]json.RawMessage
	if err := json.Unmarshal(raw, &again); err != nil {
		t.Fatal(err)
	}
	if _, present := again["driver"]; present {
		t.Fatalf("marshalled old launcher gained a driver key: %s", raw)
	}
}

// A descriptor block from a newer node carrying fields this build does not
// know, and a family this build does not know, must decode without error and
// keep the known fields. Clients render it as a generic driver.
const futureDriverWire = `{
  "version": 2,
  "family": "future-driver",
  "protocol": "runtime-sock",
  "display_name": "Future Agent",
  "aliases": ["future", "future-cli"],
  "icon": {"kind": "builtin", "key": "future"},
  "permission_modes": ["default", "plan"],
  "effort_levels": ["low", "high"],
  "uses": {"interactive_session": true, "model_invocation": true},
  "takeover": {"supported": true, "kind": "driver"},
  "unknown_future_capability": {"quantum": true},
  "extension_only_field": 42
}`

func TestDriverDescriptorWireToleratesUnknownFieldsAndFamily(t *testing.T) {
	var d DriverDescriptorWire
	if err := json.Unmarshal([]byte(futureDriverWire), &d); err != nil {
		t.Fatalf("future descriptor failed to decode: %v", err)
	}
	if d.Family != "future-driver" || d.DisplayName != "Future Agent" {
		t.Fatalf("known identity fields lost: %+v", d)
	}
	if len(d.Aliases) != 2 || d.Aliases[1] != "future-cli" {
		t.Fatalf("aliases lost: %+v", d.Aliases)
	}
	if d.Icon.Kind != DriverIconKindBuiltin || d.Icon.Key != "future" {
		t.Fatalf("icon lost: %+v", d.Icon)
	}
	if !d.Uses.InteractiveSession || !d.Uses.ModelInvocation {
		t.Fatalf("uses lost: %+v", d.Uses)
	}
	if d.Takeover.Kind != DriverTakeoverDriver || !d.Takeover.Supported {
		t.Fatalf("takeover lost: %+v", d.Takeover)
	}
}

// A new node's Launcher with a driver block round-trips and is omitted when nil.
func TestLauncherDriverBlockRoundTripAndOmitempty(t *testing.T) {
	l := Launcher{
		Name:   "traex",
		Agent:  "traex",
		Driver: &DriverDescriptorWire{Family: "traex", DisplayName: "TRAE CLI", AllowAutoEffort: false},
	}
	raw, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Launcher
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Driver == nil || decoded.Driver.Family != "traex" || decoded.Driver.DisplayName != "TRAE CLI" {
		t.Fatalf("driver block did not round-trip: %+v", decoded.Driver)
	}

	// All capability flags are omitempty: a zero descriptor serializes to {}.
	zero, err := json.Marshal(DriverDescriptorWire{})
	if err != nil {
		t.Fatal(err)
	}
	if string(zero) != "{}" {
		t.Fatalf("zero descriptor marshalled as %s, want {}", zero)
	}
}
