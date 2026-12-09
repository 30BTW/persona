package sessionauth

import "testing"

func TestStartsAsideNamesTheSourceWhileItRuns(t *testing.T) {
	var b Starts
	release := b.BeginAside("mac", "main")
	if parent, known := b.Aside("mac", false); !known || parent != "main" {
		t.Fatalf("parent %q known %v", parent, known)
	}
	if _, known := b.Aside("mac", true); known {
		t.Fatal("a recorded id borrowed the in-flight start")
	}
	if _, known := b.Aside("other", false); known {
		t.Fatal("another machine borrowed the start")
	}
	release()
	release() // idempotent
	if _, known := b.Aside("mac", false); known {
		t.Fatal("the source outlived its start")
	}
}

func TestStartsAsideRefusesDisagreeingStarts(t *testing.T) {
	var b Starts
	one, two := b.BeginAside("mac", "main"), b.BeginAside("mac", "other")
	if _, known := b.Aside("mac", false); known {
		t.Fatal("concurrent sides of different sources resolved one")
	}
	two()
	if parent, known := b.Aside("mac", false); !known || parent != "main" {
		t.Fatalf("parent %q known %v", parent, known)
	}
	one()
}
