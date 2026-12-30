package resident_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/resident"
)

func TestStateMatchesRemoteNormalizesTransientAndTimestampFields(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	started := time.Date(2026, 12, 19, 22, 0, 0, 123456789, loc)
	local := []byte(`{"launcher":"claude","cwd":"/a","started_at":"` + started.Format(time.RFC3339Nano) +
		`","is_leader":true,"main_compact_window":7}`)
	remote := []byte(`{"launcher":"claude","cwd":"/a","started_at":"` +
		started.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano) + `"}`)
	if !resident.StateMatchesRemote(local, remote) {
		t.Fatal("transient fields and timezone/microsecond formatting must match")
	}

	changed := []byte(`{"launcher":"claude","cwd":"/a","started_at":"` + started.Format(time.RFC3339Nano) +
		`","is_leader":true,"dispatch_readonly":true}`)
	if resident.StateMatchesRemote(local, changed) {
		t.Fatal("durable permission fields must not be normalized away")
	}
}

func TestStateMatchesRemoteTracksRouterFieldsAsDurable(t *testing.T) {
	local := []byte(`{"launcher":"opencode","cwd":"/a","session_profile":"router","system_prompt":"Route only.","router_preassigned_id":"pre-1"}`)
	remoteMissing := []byte(`{"launcher":"opencode","cwd":"/a"}`)
	if resident.StateMatchesRemote(local, remoteMissing) {
		t.Fatal("StateMatchesRemote ignored missing durable router fields")
	}
	remoteFull := []byte(`{"launcher":"opencode","cwd":"/a","session_profile":"router","system_prompt":"Route only.","router_preassigned_id":"pre-1"}`)
	if !resident.StateMatchesRemote(local, remoteFull) {
		t.Fatal("StateMatchesRemote rejected identical durable router state")
	}
}
