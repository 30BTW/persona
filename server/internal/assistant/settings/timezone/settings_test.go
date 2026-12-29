package timezone

import "testing"

func TestADeviceSyncLeavesAPickedZone(t *testing.T) {
	var s Settings
	s.Apply(Named("UTC"))
	s.Apply(Named("Asia/Tokyo"))
	if s.Name() != "Asia/Tokyo" {
		t.Fatalf("a sync before any pick left %q", s.Name())
	}
	s.Pick("Asia/Shanghai")
	s.Apply(Named("UTC"))
	s.Apply(Settings{})
	if s.Name() != "Asia/Shanghai" {
		t.Fatalf("a sync replaced the picked zone with %q", s.Name())
	}
	follow := Named("UTC")
	follow.v.TimezonePicked = new(false)
	s.Apply(follow)
	s.Apply(Named("Asia/Tokyo"))
	if s.Name() != "Asia/Tokyo" {
		t.Fatalf("following the devices again left %q", s.Name())
	}
	if s.Pick(""); s != (Settings{}) {
		t.Fatalf("clearing the zone left %+v", s)
	}
	if Named("No/Such").Check() == nil || Named("UTC").Check() != nil || (Settings{}).Check() != nil {
		t.Fatal("Check does not tell a known zone from an unknown one")
	}
}
