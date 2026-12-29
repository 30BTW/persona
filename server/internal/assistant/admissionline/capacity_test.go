package admissionline

import "testing"

func TestCapacityRefusalClassification(t *testing.T) {
	capacity := []string{
		"assistant-tasks.admission_load",
		"assistant-tasks.admission_memory",
		"assistant-tasks.admission_memory_reserve",
		"assistant-tasks.admission_host_memory",
		"assistant-tasks.admission_swap",
		"assistant-tasks.admission_swap_memory",
		FreeDiskKey,
		"assistant-tasks.admission_disk_full",
		"assistant-tasks.admission_slots",
		"assistant-tasks.admission_procs",
		"assistant-tasks.admission_out_of_processes",
		"assistant-tasks.admission_direction_full",
		"assistant-tasks.admission_launcher_group_full",
		ResourceLockBusyKey,
	}
	for _, key := range capacity {
		if !CapacityRefusal(key) {
			t.Errorf("%s must be a capacity wait", key)
		}
	}
	unknown := []string{
		"assistant-tasks.admission_stale",
		"assistant-tasks.admission_no_metrics",
		"assistant-tasks.admission_no_cores",
		"assistant-tasks.admission_memory_ambiguous",
		"assistant-tasks.admission_memory_total",
		FreeDiskUnknownKey,
		"assistant-tasks.admission_runtime_pool_full",
		"assistant-tasks.admission_out_of_files",
		"",
	}
	for _, key := range unknown {
		if CapacityRefusal(key) {
			t.Errorf("%s must keep the ordinary wait bound", key)
		}
	}
}

func TestPlacementCapacityOnly(t *testing.T) {
	hits := map[string][]string{
		"busy":  {"assistant-tasks.admission_load"},
		"mac":   {"launcher_missing"},
		"idle":  {"assistant-tasks.admission_stale"},
		"empty": nil,
		"mixed": {"assistant-tasks.admission_memory", "launcher_unhealthy"},
	}
	if !PlacementCapacityOnly(hits, "") {
		t.Fatal("a capacity-blocked candidate makes the wait uncapped")
	}
	// Remove the capacity candidate: hard/unknown-only records keep the bound.
	noCapacity := map[string][]string{"mac": hits["mac"], "idle": hits["idle"]}
	if PlacementCapacityOnly(noCapacity, "") {
		t.Fatal("hard or unknown-state hits keep the 30m bound")
	}
	if PlacementCapacityOnly(map[string][]string{"mixed": hits["mixed"]}, "") {
		t.Fatal("a candidate with a non-capacity hit is not capacity-only")
	}
	if PlacementCapacityOnly(map[string][]string{"empty": nil}, "") {
		t.Fatal("an empty-hit candidate is not a capacity block")
	}
	if !PlacementCapacityOnly(nil, "assistant-tasks.admission_slots") {
		t.Fatal("a typed capacity assignment refusal classifies as capacity-only")
	}
	if PlacementCapacityOnly(nil, "assistant-tasks.admission_stale") {
		t.Fatal("an unknown-state assignment refusal keeps the bound")
	}
}
