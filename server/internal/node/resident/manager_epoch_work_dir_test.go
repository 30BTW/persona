package resident

import "testing"

func TestWorkDirManagerEpochReadOnlyAllowlist(t *testing.T) {
	if !IsReadOnlyManagerEpochMethod("machine.work_dir.get") {
		t.Fatal("machine.work_dir.get must be allowlisted as read-only under stale manager epoch")
	}
	if IsReadOnlyManagerEpochMethod("machine.work_dir.set") {
		t.Fatal("machine.work_dir.set must NOT be allowlisted as read-only under stale manager epoch")
	}
}
