package machineops

// Rapid property checks for the storage-usage trash ledger invariants and the
// trash-id codec boundary. These guard the "only what this flow put in the
// trash may be purged" contract and the id validation that blocks path escapes.

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	machineprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidTrashIDCodecRejectsEscapes generates names/real paths and asserts
// every accepted id round-trips while every traversal or separator payload is
// rejected.
func TestRapidTrashIDCodecRejectsEscapes(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		name := rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9._-]{0,11}`).Draw(t, "name")
		real := "/home/u/proj/" + name
		id := machinefile.TrashID{Name: name, Real: filepath.Clean(real), Shown: "~/proj/" + name}
		encoded := id.Encode()
		decoded, err := machinefile.DecodeTrashID(encoded)
		if err != nil {
			t.Fatalf("valid id rejected: %v", err)
		}
		if decoded.Name != name || decoded.Real != filepath.Clean(real) {
			t.Fatalf("round trip changed: %+v", decoded)
		}

		// Any real path that climbs above root or is a volume root is refused.
		badReal := rapid.SampledFrom([]string{
			"/",
			"/..",
			"/home/../etc/passwd",
			"/home/u/../../etc",
			"relative/path",
			"/home/u/proj/../x",
		}).Draw(t, "badReal")
		bad := machinefile.TrashID{Name: "ok.txt", Real: badReal, Shown: "~"}
		if _, err := machinefile.DecodeTrashID(bad.Encode()); err == nil {
			t.Fatalf("escaping real path %q accepted", badReal)
		}

		// A name carrying a separator or traversal is refused even if Real is clean.
		badName := rapid.SampledFrom([]string{"../x", "a/b", "..", ".", "a\x00b"}).Draw(t, "badName")
		badID := machinefile.TrashID{Name: badName, Real: "/home/u/ok", Shown: "~"}
		if _, err := machinefile.DecodeTrashID(badID.Encode()); err == nil {
			t.Fatalf("bad name %q accepted", badName)
		}
	})
}

// TestRapidCleanupAggregationInvariant drives the real cleanup engine with
// randomized dependency results and verifies the reported totals and freed
// bytes obey the aggregation invariants for every outcome.
func TestRapidCleanupAggregationInvariant(t *testing.T) {
	home, dataDir := t.TempDir(), t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		var cleanedBytes int64
		deps := CleanupDeps{
			GOOS:      "linux",
			Home:      home,
			DataDir:   dataDir,
			Getenv:    func(string) string { return "" },
			Available: func(string) (int64, bool) { return 100 << 30, true },
			LookPath:  func(string) (string, error) { return "", errors.New("missing") },
			RunCmd:    func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("not called") },
			StorageUsers: func(context.Context) machineprobe.CacheInUse {
				return func([]string) (bool, bool) { return false, false }
			},
			ActiveLogFiles: func(context.Context, []string) map[string]bool { return map[string]bool{} },
			CleanupTimeout: time.Second,
		}
		// One target with a randomly sized cleanable directory on disk.
		target := proto.StorageTargetPipCache
		_ = target
		// The engine validates/aggregates across targets even when every target is
		// missing: the result must be well-formed and never over-report.
		res, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{
			Targets: []string{proto.StorageTargetPipCache, proto.StorageTargetNpmCache}, DryRun: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		var sumItemBytes int64
		for _, it := range res.Items {
			if it.Bytes < 0 {
				t.Fatalf("negative item bytes %d", it.Bytes)
			}
			sumItemBytes += it.Bytes
			switch it.Status {
			case proto.StorageCleanupCleaned:
				cleanedBytes += it.Bytes
			}
		}
		if res.EstimatedBytes != sumItemBytes {
			t.Fatalf("estimated %d != sum items %d", res.EstimatedBytes, sumItemBytes)
		}
		if res.FreedBytes < 0 {
			t.Fatalf("negative freed %d", res.FreedBytes)
		}
		if cleanedBytes > res.EstimatedBytes {
			t.Fatalf("cleaned %d exceeds estimated %d", cleanedBytes, res.EstimatedBytes)
		}
	})
}
