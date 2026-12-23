package toolfold

import "testing"

func TestFoldCallableCoreIncludesReportToSupervisor(t *testing.T) {
	if !FoldCallableCore("report_to_supervisor") {
		t.Fatal("FoldCallableCore(report_to_supervisor) = false, want true")
	}
	for _, name := range []string{"kb_search", "todo_decisions", "todo_bind_thread"} {
		if FoldCallableCore(name) {
			t.Errorf("FoldCallableCore(%q) = true, want false", name)
		}
	}
}
