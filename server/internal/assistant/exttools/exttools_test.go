package exttools

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// fakeOffered is the manager predicate for the boundary tests: it offers exactly
// extx_find.
type fakeOffered struct{ offered map[string]bool }

func (f *fakeOffered) ExtensionAssistantTool(name string) bool { return f.offered[name] }

func TestFilterMainSpace(t *testing.T) {
	tools := []proto.Tool{{Name: "extx_find"}, {Name: "connector_mail"}, {Name: "extx_other"}}
	offered := &fakeOffered{offered: map[string]bool{"extx_find": true, "extx_other": true}}

	// The main space (callerSpace == "") keeps every tool.
	main := FilterMainSpace(tools, offered, "")
	if len(main) != 3 {
		t.Fatalf("main-space filter must keep all tools, got %d: %v", len(main), main)
	}

	// A health/domain space drops every offered extension tool but keeps the rest.
	health := FilterMainSpace(tools, offered, "health")
	names := map[string]bool{}
	for _, tl := range health {
		names[tl.Name] = true
	}
	if names["extx_find"] || names["extx_other"] {
		t.Fatalf("non-main space must drop extension tools: %v", names)
	}
	if !names["connector_mail"] {
		t.Fatalf("non-main space must keep non-extension tools: %v", names)
	}

	// A nil owner (no extension seam) leaves the list untouched.
	if got := FilterMainSpace(tools, nil, "health"); len(got) != 3 {
		t.Fatalf("nil owner must leave the list unchanged, got %d", len(got))
	}
}

func TestRefuseCallAndBeforeCall(t *testing.T) {
	offered := &fakeOffered{offered: map[string]bool{"extx_find": true}}

	// An extension tool from a non-main space is refused with the exact sentence.
	res, refuse := RefuseCall(offered, true, "extx_find", "health")
	if !refuse || !res.IsError {
		t.Fatalf("health-space ext call must be refused as an error: refuse=%v res=%+v", refuse, res)
	}
	if got := res.Content[0].Text; got != "extx_find is not offered in this conversation" {
		t.Fatalf("refusal text = %q", got)
	}

	// The same tool in the main space is not refused and is reported as an ext tool.
	if res, refuse := RefuseCall(offered, true, "extx_find", ""); refuse {
		t.Fatalf("main-space ext call must not be refused: %+v", res)
	}
	if !IsExtensionTool(offered, true, "extx_find") {
		t.Fatal("IsExtensionTool must be true for an offered assistant tool")
	}

	// Coding-Agent callers (assistant=false) do not take the assistant space boundary.
	if IsExtensionTool(offered, false, "extx_find") {
		t.Fatal("IsExtensionTool must be false for non-assistant callers")
	}
	if _, refuse := RefuseCall(offered, false, "extx_find", "health"); refuse {
		t.Fatal("agent callers are governed by the manager agents eligibility, not this refusal")
	}

	// An unknown name is neither an ext tool nor refused.
	if IsExtensionTool(offered, true, "other") {
		t.Fatal("an unoffered name must not be an extension tool")
	}
	if _, refuse := RefuseCall(offered, true, "other", "health"); refuse {
		t.Fatal("an unoffered name must not be refused by the extension boundary")
	}

	// BeforeCall bundles the ext flag and the refusal for the call route.
	extTool, res, refuse := BeforeCall(offered, true, "extx_find", "domain")
	if !extTool || !refuse || !res.IsError {
		t.Fatalf("BeforeCall health/domain = ext=%v refuse=%v res=%+v", extTool, refuse, res)
	}
	extTool, _, refuse = BeforeCall(offered, true, "extx_find", "")
	if !extTool || refuse {
		t.Fatalf("BeforeCall main = ext=%v refuse=%v, want ext true refuse false", extTool, refuse)
	}
}

func TestChangesCursorRotates(t *testing.T) {
	c := &Changes{}
	cursor, changed := c.Snapshot()
	if cursor == "" || changed == nil {
		t.Fatal("Snapshot must mint a cursor and watch channel")
	}
	// A second snapshot returns the same cursor/channel until Notify.
	cursor2, changed2 := c.Snapshot()
	if cursor2 != cursor || changed2 != changed {
		t.Fatal("Snapshot must be stable between rotations")
	}
	c.Notify()
	select {
	case <-changed:
	default:
		t.Fatal("Notify must close the previous watch channel")
	}
	next, nextChanged := c.Snapshot()
	if next == cursor {
		t.Fatal("Notify must rotate the cursor")
	}
	if nextChanged == changed {
		t.Fatal("Notify must replace the watch channel")
	}
}
