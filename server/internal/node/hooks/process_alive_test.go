package hooks

import "testing"

func TestProcessAlive(t *testing.T) {
	marks := map[int]string{
		1: "linux:100",
		2: "windows:200",
	}
	alive := map[int]bool{1: true, 3: true}
	currentMark := func(pid int) string { return marks[pid] }
	isAlive := func(pid int) bool { return alive[pid] }

	if ProcessAlive(0, "", currentMark, isAlive) {
		t.Fatal("pid 0 is never alive")
	}
	if !ProcessAlive(3, "", currentMark, isAlive) {
		t.Fatal("an unknown start falls back to pid liveness")
	}
	if ProcessAlive(4, "", currentMark, isAlive) {
		t.Fatal("a dead pid is not alive")
	}
	if !ProcessAlive(1, "linux:100", currentMark, isAlive) {
		t.Fatal("the process with its own start is alive")
	}
	if ProcessAlive(1, "linux:101", currentMark, isAlive) {
		t.Fatal("a reused pid with a different start is not the same process")
	}
	if ProcessAlive(3, "linux:1", currentMark, isAlive) {
		t.Fatal("a process that does not exist fails the start check")
	}
	// A non-platform start while the mark is unreadable still falls back to liveness.
	if !ProcessAlive(3, "raw-start", func(int) string { return "" }, isAlive) {
		t.Fatal("an unreadable mark and an unrecognized start use liveness")
	}
	// A platform-shaped start requires a readable matching mark.
	if ProcessAlive(1, "darwin:100", func(int) string { return "" }, isAlive) {
		t.Fatal("a platform start without a readable mark cannot prove the process")
	}
}
