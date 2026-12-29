package modulevalues

import (
	"encoding/json"
	"testing"
)

func TestValueNullIsNeverSet(t *testing.T) {
	var v struct {
		Module Value `json:"module,omitempty"`
	}
	for _, stored := range []string{`{"stalled_minutes":25}`, "false"} {
		raw := `{"module":` + stored + `}`
		if err := json.Unmarshal([]byte(raw), &v); err != nil || string(v.Module) != stored {
			t.Fatalf("value read as %q (%v)", v.Module, err)
		}
		if got, err := json.Marshal(v); err != nil || string(got) != raw {
			t.Fatalf("value written as %s (%v)", got, err)
		}
	}
	if err := json.Unmarshal([]byte(`{"module":null}`), &v); err != nil || v.Module != nil {
		t.Fatalf("null read as %q (%v)", v.Module, err)
	}
	if got, err := json.Marshal(v); err != nil || string(got) != `{}` {
		t.Fatalf("a never-set value was written: %s (%v)", got, err)
	}
}

func TestOfReadsOnlyWhatThisPackageKeeps(t *testing.T) {
	var s Settings
	s.Save(BriefingWaitsKey, json.RawMessage(`{"a":1}`))
	if string(s.Of(BriefingWaitsKey)) != `{"a":1}` || s.Of("module.with-its-own-row") != nil {
		t.Fatalf("read %s and %s", s.Of(BriefingWaitsKey), s.Of("module.with-its-own-row"))
	}
	if err := s.Edit("module.with-its-own-row", func(v *Value) error {
		if v != nil {
			t.Fatal("a place was offered for a value kept elsewhere")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
