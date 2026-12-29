package extension

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

// TestInitialInstallEnabledDecision covers the host hook that decides a fresh
// alias install's Enabled value at record-write time. The hook is only asked
// for a genuinely new record; its failure aborts the install before commit.
func TestInitialInstallEnabledDecision(t *testing.T) {
	ctx := context.Background()

	t.Run("disabled decision is committed on the new record", func(t *testing.T) {
		store := newMemStore()
		reg := NewRegistry(t.TempDir(), store, rot13{}, 202611100000,
			WithInitialInstallEnabled(func(context.Context, string) (bool, error) { return false, nil }))
		pv, err := reg.Preview(ctx, dependencyPackage(t, "web-publishing", "1.0.0", nil, nil), "")
		if err != nil {
			t.Fatal(err)
		}
		p, err := reg.Install(ctx, pv.ID, pv.Digest, "test")
		if err != nil {
			t.Fatal(err)
		}
		if p.Record.Enabled {
			t.Fatal("fresh record born enabled despite the disabled decision")
		}
		if row := store.rows["web-publishing"]; row.Enabled {
			t.Fatal("committed row enabled")
		}
	})

	t.Run("read failure fails install and writes no record", func(t *testing.T) {
		store := newMemStore()
		want := errors.New("saved switch unavailable")
		reg := NewRegistry(t.TempDir(), store, rot13{}, 202611100000,
			WithInitialInstallEnabled(func(context.Context, string) (bool, error) { return false, want }))
		pv, err := reg.Preview(ctx, dependencyPackage(t, "web-publishing", "1.0.0", nil, nil), "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = reg.Install(ctx, pv.ID, pv.Digest, "test"); !errors.Is(err, want) {
			t.Fatalf("install error = %v, want %v", err, want)
		}
		if len(store.rows) != 0 {
			t.Fatalf("install committed %d rows after the decision failed", len(store.rows))
		}
	})

	t.Run("existing record wins on upgrade and the hook is not asked", func(t *testing.T) {
		store := newMemStore()
		armed := false
		reg := NewRegistry(t.TempDir(), store, rot13{}, 202611100000,
			WithInitialInstallEnabled(func(context.Context, string) (bool, error) {
				if armed {
					t.Fatal("initial-state hook asked for an upgrade of an existing record")
				}
				return true, nil
			}))
		installDependency(t, reg, "example")
		if err := reg.SetEnabled(ctx, "example", false, "test"); err != nil {
			t.Fatal(err)
		}
		armed = true
		pv, err := reg.Preview(ctx, dependencyPackage(t, "example", "2.0.0", nil, nil), "example")
		if err != nil {
			t.Fatal(err)
		}
		upgraded, err := reg.UpgradePlan(ctx, "example", pv.ID, pv.Digest, nil, "test")
		if err != nil {
			t.Fatal(err)
		}
		if upgraded.Record.Enabled {
			t.Fatal("upgrade overwrote the existing disabled choice")
		}
		if row := store.rows["example"]; row.Enabled {
			t.Fatal("committed upgrade row enabled")
		}
	})
}

type switchReader struct {
	row   []byte
	err   error
	key   string
	calls int
}

func (s *switchReader) Setting(_ context.Context, key string, out any) (bool, error) {
	s.calls++
	s.key = key
	if s.err != nil {
		return false, s.err
	}
	if len(s.row) > 0 {
		return true, json.Unmarshal(s.row, out)
	}
	return false, nil
}

func TestInstallEnabled(t *testing.T) {
	alias := func(id string) bool { return id == "web-publishing" }
	expand := func(off []string) []string {
		if slices.Contains(off, "parent") {
			return append(slices.Clone(off), "web-publishing")
		}
		return off
	}
	ctx := context.Background()

	t.Run("non-alias starts on without reading", func(t *testing.T) {
		reader := &switchReader{}
		enabled, err := InstallEnabled(reader, "modules", alias, expand)(ctx, "example")
		if err != nil || !enabled {
			t.Fatalf("enabled=%v err=%v, want on", enabled, err)
		}
		if reader.calls != 0 {
			t.Fatalf("reader called %d times for a non-alias", reader.calls)
		}
	})

	t.Run("nil predicate starts on", func(t *testing.T) {
		enabled, err := InstallEnabled(nil, "modules", nil, expand)(ctx, "web-publishing")
		if err != nil || !enabled {
			t.Fatalf("enabled=%v err=%v, want on", enabled, err)
		}
	})

	t.Run("host without settings starts on", func(t *testing.T) {
		enabled, err := InstallEnabled(nil, "modules", alias, expand)(ctx, "web-publishing")
		if err != nil || !enabled {
			t.Fatalf("enabled=%v err=%v, want on", enabled, err)
		}
	})

	t.Run("saved off stays off", func(t *testing.T) {
		reader := &switchReader{row: []byte(`{"disabled":["web-publishing","other"]}`)}
		enabled, err := InstallEnabled(reader, "modules", alias, expand)(ctx, "web-publishing")
		if err != nil || enabled {
			t.Fatalf("enabled=%v err=%v, want off", enabled, err)
		}
		if reader.key != "modules" || reader.calls != 1 {
			t.Fatalf("reader key=%q calls=%d", reader.key, reader.calls)
		}
	})

	t.Run("closed through its parent starts off", func(t *testing.T) {
		reader := &switchReader{row: []byte(`{"disabled":["parent"]}`)}
		enabled, err := InstallEnabled(reader, "modules", alias, expand)(ctx, "web-publishing")
		if err != nil || enabled {
			t.Fatalf("enabled=%v err=%v, want off", enabled, err)
		}
	})

	t.Run("never closed starts on", func(t *testing.T) {
		reader := &switchReader{row: []byte(`{"disabled":["other"]}`)}
		enabled, err := InstallEnabled(reader, "modules", alias, expand)(ctx, "web-publishing")
		if err != nil || !enabled {
			t.Fatalf("enabled=%v err=%v, want on", enabled, err)
		}
	})

	t.Run("missing row starts on", func(t *testing.T) {
		enabled, err := InstallEnabled(&switchReader{}, "modules", alias, expand)(ctx, "web-publishing")
		if err != nil || !enabled {
			t.Fatalf("enabled=%v err=%v, want on for an unset row", enabled, err)
		}
	})

	t.Run("read failure fails the decision", func(t *testing.T) {
		want := errors.New("settings unavailable")
		reader := &switchReader{err: want}
		enabled, err := InstallEnabled(reader, "modules", alias, expand)(ctx, "web-publishing")
		if enabled || !errors.Is(err, want) {
			t.Fatalf("enabled=%v err=%v, want false and the read error", enabled, err)
		}
	})
}
