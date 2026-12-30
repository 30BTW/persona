package resident_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/resident"
)

func TestNextMetricsEpochMonotonicAcrossConnections(t *testing.T) {
	var nilRes *resident.Resident
	if got := nilRes.NextMetricsEpoch(); got != 1 {
		t.Fatalf("nil Resident.NextMetricsEpoch() = %d, want 1", got)
	}
	r := resident.New("")
	for want := uint64(1); want <= 5; want++ {
		if got := r.NextMetricsEpoch(); got != want {
			t.Fatalf("NextMetricsEpoch() = %d, want %d", got, want)
		}
	}
}

func TestStateDirtyLifecycleVersionFenceAndBoundedCap(t *testing.T) {
	sd := resident.NewStateDirty()
	if got := sd.ConnEpoch(); got != 1 {
		t.Fatalf("initial ConnEpoch() = %d, want 1", got)
	}
	if got := sd.NextConnEpoch(); got != 1 {
		t.Fatalf("first NextConnEpoch() = %d, want 1", got)
	}
	if got := sd.NextConnEpoch(); got != 2 {
		t.Fatalf("second NextConnEpoch() = %d, want 2", got)
	}

	v1 := sd.Record("s1", []byte(`{"launcher":"claude","cwd":"/a"}`))
	v2 := sd.Record("s1", []byte(`{"launcher":"claude","cwd":"/b"}`))
	if v2 <= v1 {
		t.Fatalf("versions not monotonic: v1=%d v2=%d", v1, v2)
	}
	// Clearing an older version must not wipe a newer concurrent dirty write.
	sd.ClearClean("s1", v1)
	if !sd.MatchesVersion("s1", v2) {
		t.Fatalf("older ClearClean wiped newer version %d", v2)
	}
	// Matching version clears cleanly.
	sd.ClearClean("s1", v2)
	if snap := sd.SnapshotDirty(); len(snap) != 0 {
		t.Fatalf("SnapshotDirty after clear = %d, want 0", len(snap))
	}

	// Map stays bounded at 2048 entries, evicting oldest entries first.
	for i := 0; i < 2100; i++ {
		sd.Record(fmt.Sprintf("sess-%04d", i), []byte(`{"launcher":"claude"}`))
	}
	snap := sd.SnapshotDirty()
	if len(snap) != 2048 {
		t.Fatalf("bounded dirty map len = %d, want 2048", len(snap))
	}
	if snap[0].Session() != "sess-0052" || snap[len(snap)-1].Session() != "sess-2099" {
		t.Fatalf("eviction order = [%s .. %s], want [sess-0052 .. sess-2099]", snap[0].Session(), snap[len(snap)-1].Session())
	}
}

func TestStateDirtyReconcileStatesAndClaudeDirs(t *testing.T) {
	type sampleState struct {
		Launcher  string    `json:"launcher"`
		Cwd       string    `json:"cwd"`
		Model     string    `json:"model,omitempty"`
		IsLeader  bool      `json:"is_leader,omitempty"`
		StartedAt time.Time `json:"started_at"`
	}

	sd := resident.NewStateDirty()
	sd.NextConnEpoch()

	loc := time.FixedZone("UTC+8", 8*3600)
	t0 := time.Date(2026, 12, 19, 22, 0, 0, 123456789, loc)
	resident.RecordState(sd, "s1", sampleState{Launcher: "claude", Cwd: "/a", IsLeader: true, StartedAt: t0})
	v2 := resident.RecordState(sd, "s2", sampleState{Launcher: "codex", Cwd: "/b", Model: "gpt-5"})
	v3 := resident.RecordState(sd, "s3", sampleState{Launcher: "claude", Cwd: "/c", Model: "opus"})

	remote := map[string]sampleState{
		"s1": {Launcher: "claude", Cwd: "/a", StartedAt: t0.UTC().Truncate(time.Microsecond)},
		"s3": {Launcher: "claude", Cwd: "/c", Model: "sonnet"},
	}
	encoded := make(map[string][]byte, len(remote))
	for id, state := range remote {
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		encoded[id] = raw
	}
	pending := sd.ReconcileRemote(encoded)
	if got := []string{pending[0].Session, pending[1].Session}; !slices.Equal(got, []string{"s2", "s3"}) {
		t.Fatalf("pending = %v, want [s2 s3]", got)
	}
	if pending[0].Version != v2 || pending[1].Version != v3 {
		t.Fatalf("versions = %d,%d, want %d,%d", pending[0].Version, pending[1].Version, v2, v3)
	}
	if string(pending[0].Payload) == "" || string(pending[1].Payload) == "" {
		t.Fatal("pending payloads are empty")
	}
	if rem := sd.SnapshotDirty(); len(rem) != 2 || rem[0].Session() != "s2" || rem[1].Session() != "s3" {
		t.Fatalf("remaining dirty = %d, want [s2 s3]", len(rem))
	}

	sd.RecordFoundClaudeDirs([]string{"/home/me/.claude-work", "/home/me/.claude-alt", "/home/me/.claude-work"})
	missing := sd.MissingClaudeDirs([]string{"/home/me/.claude-work"})
	if !slices.Equal(missing, []string{"/home/me/.claude-alt"}) {
		t.Fatalf("MissingClaudeDirs = %v, want [/home/me/.claude-alt]", missing)
	}
}

func TestRestartFieldsReconcileAfterLostWrite(t *testing.T) {
	for _, tc := range []struct{ key, saved, local string }{
		{"is_main", "true", "false"},
		{"plan_then", `"default"`, `""`},
		{"task_execution", "true", "false"},
		{"desktop_import_plan", "true", "false"},
		{"retired_at_epoch", "1", "10"},
		{"min_segment_epoch", "2", "20"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			sd := resident.NewStateDirty()
			snapshot := func(value string) []byte {
				return []byte(fmt.Sprintf(`{%q:%s}`, tc.key, value))
			}
			stored, local := snapshot(tc.saved), snapshot(tc.local)
			for _, pair := range []struct{ pending, remote []byte }{{stored, []byte("{}")}, {local, stored}} {
				sd.Record("s", pair.pending)
				for i, remote := range [][]byte{pair.remote, pair.remote, pair.pending} {
					sd.NextConnEpoch()
					resend := sd.ReconcileRemote(map[string][]byte{"s": remote})
					if i < 2 {
						if len(resend) != 1 || string(resend[0].Payload) != string(pair.pending) {
							t.Fatalf("reconnect %d: expected resend of %s against %s", i+1, pair.pending, remote)
						}
					} else if len(resend) != 0 || len(sd.SnapshotDirty()) != 0 {
						t.Fatalf("matching load did not confirm %s", pair.pending)
					}
				}
			}
		})
	}
}

func TestStateDirtyAgedOutRemoteFilterStopsAfterOneResync(t *testing.T) {
	sd := resident.NewStateDirty()
	sd.NextConnEpoch()
	aged := struct {
		Launcher  string    `json:"launcher"`
		Cwd       string    `json:"cwd"`
		StartedAt time.Time `json:"started_at"`
	}{Launcher: "claude", Cwd: "/old", StartedAt: time.Now().UTC().Add(-65 * 24 * time.Hour)}
	resident.RecordState(sd, "s-aged-65d", aged)

	sd.NextConnEpoch()
	first := sd.ReconcileRemote(map[string][]byte{})
	if len(first) != 1 || first[0].Session != "s-aged-65d" {
		t.Fatalf("first reconnect resend = %+v, want [s-aged-65d]", first)
	}
	sd.NextConnEpoch()
	second := sd.ReconcileRemote(map[string][]byte{})
	if len(second) != 0 || len(sd.SnapshotDirty()) != 0 {
		t.Fatalf("aged >60d session kept resyncing: second=%+v dirty=%d", second, len(sd.SnapshotDirty()))
	}
}
