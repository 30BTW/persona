package nodeproto

import (
	"slices"
	"testing"
)

func TestWorkDirSettingCapabilityAnnouncedAndOptional(t *testing.T) {
	if WorkDirSetting != "work_dir_v1" {
		t.Fatalf("WorkDirSetting = %q, want work_dir_v1", WorkDirSetting)
	}
	if !slices.Contains(Announced, WorkDirSetting) {
		t.Fatalf("Announced lacks %q", WorkDirSetting)
	}
	if slices.Contains(Required, WorkDirSetting) {
		t.Fatalf("%q must be optional, never in Required", WorkDirSetting)
	}
}
