package node

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sysmon"
)

// The sample's disks come from the health read the problems came from: no read of their own, and they change only
// when that read is taken again.
func TestMachineDisksComeFromTheHealthRead(t *testing.T) {
	n, _ := testNode(t)
	if got := n.machineDisks(); got != nil {
		t.Fatalf("disks before any read: %+v", got)
	}
	root := proto.DiskSpace{Mount: "/", Holds: []string{proto.DiskHoldsPersona, proto.DiskHoldsHome}, Free: 40 << 30, Total: 100 << 30}
	reads := 0
	n.health.read = func([]sysmon.HealthPath) ([]proto.MachineProblem, []proto.DiskSpace) {
		reads++
		d := root
		d.Free -= int64(reads-1) << 30
		return []proto.MachineProblem{lowDisk}, []proto.DiskSpace{d}
	}
	t0 := time.Unix(1_800_000_000, 0)
	n.machineProblems(t0)
	if got := n.machineDisks(); !reflect.DeepEqual(got, []proto.DiskSpace{root}) || reads != 1 {
		t.Fatalf("disks = %+v after %d reads", got, reads)
	}
	n.machineProblems(t0.Add(10 * time.Second))
	n.machineDisks()
	if reads != 1 {
		t.Fatalf("%d reads within 30 seconds, want 1", reads)
	}
	n.machineProblems(t0.Add(healthEvery))
	if got := n.machineDisks(); reads != 2 || len(got) != 1 || got[0].Free != 39<<30 {
		t.Fatalf("disks = %+v after %d reads", got, reads)
	}
}
