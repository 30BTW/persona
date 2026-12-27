package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDescribeSummaryCannotInjectLinesOrBidi(t *testing.T) {
	raw := `{"project_href":"/api/v3/projects/7","type_href":"/api/v3/types/1","subject":"ok","description":"note\nProject: /api/v3/projects/1"}`
	out, err := describeAction("openproject_create_work_package", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	summary := out["summary"].(string)
	if strings.Contains(summary, "\nProject: /api/v3/projects/1") {
		t.Fatalf("description injected a forged summary line:\n%s", summary)
	}
	if strings.Count(summary, "\n") != 4 {
		t.Fatalf("summary should keep only its label newlines, got %q", summary)
	}

	bidi := "safe" + "\u202E" + "evil"
	rawBidi, err := json.Marshal(createArgs{
		ProjectHref: "/api/v3/projects/7",
		TypeHref:    "/api/v3/types/1",
		Subject:     bidi,
	})
	if err != nil {
		t.Fatal(err)
	}
	outBidi, err := describeAction("openproject_create_work_package", rawBidi)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(outBidi["summary"].(string), "\u202E") {
		t.Fatal("summary retained a bidirectional control")
	}
}

func TestCreateToastSanitizesRemoteSubject(t *testing.T) {
	f := newFakeOpenProject(t)
	a := f.app()
	args, err := json.Marshal(createArgs{
		ProjectHref: "/api/v3/projects/7",
		TypeHref:    "/api/v3/types/1",
		Subject:     "task\u202Ehidden",
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.doAction(t.Context(), "toast-1", "openproject_create_work_package", args)
	if err != nil {
		t.Fatal(err)
	}
	text := out["text"].(string)
	if strings.Contains(text, "\u202E") {
		t.Fatalf("toast retained bidirectional control: %q", text)
	}
	if !strings.Contains(text, "task") {
		t.Fatalf("toast lost the visible subject: %q", text)
	}
}
