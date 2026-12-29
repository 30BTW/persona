package retired

import (
	"encoding/json"
	"testing"
)

func TestSavedValuesOutliveTheirSwitches(t *testing.T) {
	const saved = `{"tasks_kernel":false,"settings_v2":true,"integrations_v2":false}`
	var s Settings
	if err := json.Unmarshal([]byte(saved), &s); err != nil {
		t.Fatal(err)
	}
	if got, err := json.Marshal(s); err != nil || string(got) != saved {
		t.Fatalf("written back as %s (%v)", got, err)
	}
	if s.Hide(); s.v.TasksKernel != (preference{saved: true}) || s.v.SettingsV2 != (preference{}) || s.v.IntegrationsV2 != nil {
		t.Fatalf("a view keeps %+v", s.v)
	}
	if err := json.Unmarshal([]byte(`{"tasks_kernel":null}`), &s); err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(s); string(got) != `{}` {
		t.Fatalf("a never-set switch was written: %s", got)
	}
}
