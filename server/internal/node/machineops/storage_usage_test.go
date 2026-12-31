package machineops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type stubUsageHost struct {
	home       string
	dataDir    string
	offLimits  func(real string) error
	trashFiles string
	trashInfo  string
}

func (h stubUsageHost) Home() string           { return h.home }
func (h stubUsageHost) DataDir() string        { return h.dataDir }
func (h stubUsageHost) Loggerf(string, ...any) {}
func (h stubUsageHost) OffLimitsResolved(r string) error {
	if h.offLimits != nil {
		return h.offLimits(r)
	}
	return nil
}
func (h stubUsageHost) ToTrash(string, string) (string, error) {
	return "", errors.New("not implemented")
}
func (h stubUsageHost) TrashDirs() (string, string, error)                   { return h.trashFiles, h.trashInfo, nil }
func (h stubUsageHost) RestoreOne(string, string, machinefile.TrashID) error { return nil }
func (h stubUsageHost) VerifyTrashDirs() error                               { return nil }

func usageRPCCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// UsageService validates malformed parameters and confirmation requirements before touching the filesystem.
func TestUsageServiceInputValidationAndGuardrails(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := NewUsageService(stubUsageHost{
		home:       home,
		dataDir:    filepath.Join(home, ".persona"),
		trashFiles: filepath.Join(home, ".trash", "files"),
		trashInfo:  filepath.Join(home, ".trash", "info"),
	})
	ctx := context.Background()

	if _, err := svc.Usage(ctx, proto.StorageUsageParams{Path: "relative"}); usageRPCCode(err) != "bad_request" {
		t.Errorf("Usage(relative) = %v, want bad_request", err)
	}
	if _, err := svc.Trash(ctx, proto.StorageTrashParams{Paths: []string{}}); usageRPCCode(err) != "bad_request" {
		t.Errorf("Trash(empty) = %v, want bad_request", err)
	}
	if _, err := svc.Trash(ctx, proto.StorageTrashParams{Paths: []string{"~/proj/a.txt"}}); usageRPCCode(err) != proto.CodeConfirmationRequired {
		t.Errorf("Trash(no confirm/dry_run) = %v, want %s", err, proto.CodeConfirmationRequired)
	}
	if _, err := svc.Untrash(ctx, proto.StorageUntrashParams{TrashIDs: []proto.StorageTrashID{}}); usageRPCCode(err) != "bad_request" {
		t.Errorf("Untrash(empty) = %v, want bad_request", err)
	}
	if _, err := svc.Untrash(ctx, proto.StorageUntrashParams{TrashIDs: []proto.StorageTrashID{"not-an-id"}}); usageRPCCode(err) != "bad_request" {
		t.Errorf("Untrash(bad id) = %v, want bad_request", err)
	}
	if _, err := svc.Purge(ctx, proto.StoragePurgeParams{TrashIDs: []proto.StorageTrashID{"x"}}); usageRPCCode(err) != proto.CodeConfirmationRequired {
		t.Errorf("Purge(no confirm) = %v, want %s", err, proto.CodeConfirmationRequired)
	}
	if _, err := svc.Check(ctx, proto.StorageCheckParams{Paths: []string{"~/proj"}, Purpose: "delete"}); usageRPCCode(err) != "bad_request" {
		t.Errorf("Check(bad purpose) = %v, want bad_request", err)
	}
	if _, err := svc.Check(ctx, proto.StorageCheckParams{Paths: make([]string, proto.StoragePathsMost+1), Purpose: proto.StoragePurposeTrash}); usageRPCCode(err) != "bad_request" {
		t.Errorf("Check(too many paths) = %v, want bad_request", err)
	}

	if _, err := svc.Usage(ctx, proto.StorageUsageParams{Path: "~/proj", WaitMS: 5000}); err != nil {
		t.Fatalf("Usage(~/proj): %v", err)
	}
	check, err := svc.Check(ctx, proto.StorageCheckParams{
		Paths:   []string{"~/proj/a.txt", "~/.ssh/id_rsa"},
		Purpose: proto.StoragePurposeOffload,
	})
	if err != nil || len(check.Items) != 2 || !check.Items[0].OK || check.Items[1].OK {
		t.Fatalf("Check = %+v %v", check, err)
	}
}

func TestUsageServiceHolderConcurrentOnce(t *testing.T) {
	h := &UsageServiceHolder{}
	host := stubUsageHost{
		home:       t.TempDir(),
		dataDir:    t.TempDir(),
		trashFiles: t.TempDir(),
	}
	start := make(chan struct{})
	got := make(chan any, 32)
	for range 32 {
		go func() { <-start; got <- h.Get(host) }()
	}
	close(start)
	first := <-got
	for range 31 {
		if svc := <-got; svc != first {
			t.Fatal("concurrent first calls built distinct usage services")
		}
	}
}
