package writeboundary

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestCheckToolRejectsDuplicateJSONKeySmuggling(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)
	insideJSON, _ := json.Marshal(f.assistant + "/notes.md")
	outsideJSON, _ := json.Marshal(f.repo + "/evil.go")
	insidePatchJSON, _ := json.Marshal("*** Begin Patch\n*** Update File: " + f.assistant + "/notes.md\n*** End Patch")
	outsidePatchJSON, _ := json.Marshal("*** Begin Patch\n*** Update File: " + f.repo + "/evil.go\n*** End Patch")

	cases := []struct {
		name string
		tool string
		raw  string
	}{
		{
			name: "duplicate_file_path_outside_first",
			tool: "Write",
			raw:  fmt.Sprintf(`{"file_path":%s,"file_path":%s}`, outsideJSON, insideJSON),
		},
		{
			name: "case_variant_duplicate_file_path",
			tool: "Write",
			raw:  fmt.Sprintf(`{"file_path":%s,"FILE_PATH":%s}`, insideJSON, outsideJSON),
		},
		{
			name: "nested_duplicate_path_in_files",
			tool: "MultiEdit",
			raw:  fmt.Sprintf(`{"files":[{"path":%s,"path":%s}]}`, outsideJSON, insideJSON),
		},
		{
			name: "duplicate_patch_field_outside_first",
			tool: "apply_patch",
			raw:  fmt.Sprintf(`{"patch":%s,"patch":%s}`, outsidePatchJSON, insidePatchJSON),
		},
		{
			name: "trailing_json_object_after_valid_write",
			tool: "Write",
			raw:  fmt.Sprintf(`{"file_path":%s}{"file_path":%s}`, insideJSON, outsideJSON),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := b.CheckTool(tc.tool, f.repo, json.RawMessage(tc.raw)); got.Action() != Deny {
				t.Fatalf("CheckTool(%s, %s) = %+v, want Deny", tc.tool, tc.raw, got)
			}
		})
	}
}

func TestCheckToolRejectsCaseVariantPathCollectionAndPatchKeys(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)
	inside := f.assistant + "/notes.md"
	outside := f.repo + "/evil.go"
	outsidePatch := "*** Begin Patch\n*** Update File: " + outside + "\n*** End Patch"

	cases := []struct {
		name  string
		tool  string
		input map[string]any
	}{
		{
			name:  "uppercase_PATH_alongside_inside_file_path",
			tool:  "Write",
			input: map[string]any{"file_path": inside, "PATH": outside},
		},
		{
			name:  "uppercase_FILES_collection_with_outside_PATH",
			tool:  "MultiEdit",
			input: map[string]any{"file_path": inside, "FILES": []map[string]string{{"PATH": outside}}},
		},
		{
			name:  "uppercase_EDITS_collection_with_outside_TARGET_FILE",
			tool:  "MultiEdit",
			input: map[string]any{"file_path": inside, "EDITS": []map[string]string{{"TARGET_FILE": outside}}},
		},
		{
			name:  "capitalized_Patch_field_on_apply_patch",
			tool:  "apply_patch",
			input: map[string]any{"changes": []map[string]string{{"path": inside}}, "Patch": outsidePatch},
		},
		{
			name:  "uppercase_INPUT_field_on_apply_patch",
			tool:  "apply_patch",
			input: map[string]any{"changes": []map[string]string{{"path": inside}}, "INPUT": outsidePatch},
		},
		{
			name:  "uppercase_DIFF_field_on_apply_patch",
			tool:  "apply_patch",
			input: map[string]any{"changes": []map[string]string{{"path": inside}}, "DIFF": outsidePatch},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.input)
			if err != nil {
				t.Fatal(err)
			}
			if got := b.CheckTool(tc.tool, f.repo, raw); got.Action() != Deny {
				t.Fatalf("CheckTool(%s, %s) = %+v, want Deny", tc.tool, raw, got)
			}
		})
	}
}

func TestCheckToolRejectsBareCRHeaderSmugglingInApplyPatch(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	cases := []struct {
		name  string
		patch string
	}{
		{
			name:  "bare_cr_hiding_update_outside_root",
			patch: "*** Begin Patch\n*** Add File: " + f.assistant + "/ok.md\r*** Update File: " + f.repo + "/evil.go\n*** End Patch",
		},
		{
			name:  "bare_cr_hiding_move_outside_root",
			patch: "*** Begin Patch\n*** Update File: " + f.assistant + "/notes.md\r*** Move to: " + f.repo + "/escaped.md\n*** End Patch",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]string{"patch": tc.patch})
			if err != nil {
				t.Fatal(err)
			}
			if got := b.CheckTool("apply_patch", f.repo, raw); got.Action() != Deny {
				t.Fatalf("CheckTool(apply_patch, %s) = %+v, want Deny", raw, got)
			}
		})
	}
}

func TestRapidCheckToolRejectsDuplicateAndCaseSmuggledInputs(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "80")
	f := setup(t)
	enforce := f.boundary(ModeEnforce)
	confirm := f.boundary(ModeConfirm)
	inside := f.assistant + "/notes.md"
	outside := f.repo + "/evil.go"
	insideJSON, _ := json.Marshal(inside)
	outsideJSON, _ := json.Marshal(outside)

	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.SampledFrom([]string{ModeEnforce, ModeConfirm}).Draw(rt, "mode")
		b := enforce
		want := Deny
		if mode == ModeConfirm {
			b = confirm
			want = Confirm
		}
		vector := rapid.SampledFrom([]string{"dup_key", "case_key", "case_patch", "bare_cr_patch"}).Draw(rt, "vector")

		var tool string
		var raw []byte
		switch vector {
		case "dup_key":
			tool = rapid.SampledFrom([]string{"Write", "Edit", "MultiEdit"}).Draw(rt, "tool")
			key := rapid.SampledFrom([]string{"file_path", "path", "target_file", "notebook_path"}).Draw(rt, "key")
			raw = []byte(fmt.Sprintf(`{%q:%s,%q:%s}`, key, outsideJSON, key, insideJSON))
		case "case_key":
			tool = rapid.SampledFrom([]string{"Write", "Edit", "edit_file"}).Draw(rt, "tool")
			key := rapid.SampledFrom([]string{"FILE_PATH", "PATH", "TARGET_FILE", "Absolute_Path", "Notebook_Path"}).Draw(rt, "key")
			raw, _ = json.Marshal(map[string]string{"file_path": inside, key: outside})
		case "case_patch":
			tool = "apply_patch"
			key := rapid.SampledFrom([]string{"Patch", "PATCH", "Input", "INPUT", "Diff", "DIFF"}).Draw(rt, "key")
			op := rapid.SampledFrom([]string{"Update File", "Add File", "Delete File"}).Draw(rt, "op")
			patch := fmt.Sprintf("*** Begin Patch\n*** %s: %s\n*** End Patch", op, outside)
			raw, _ = json.Marshal(map[string]any{
				"changes": []map[string]string{{"path": inside}},
				key:       patch,
			})
		case "bare_cr_patch":
			tool = "apply_patch"
			op := rapid.SampledFrom([]string{"Update File", "Add File", "Delete File", "Move to"}).Draw(rt, "op")
			patch := strings.Join([]string{
				"*** Begin Patch",
				fmt.Sprintf("*** Add File: %s/ok.md\r*** %s: %s", f.assistant, op, outside),
				"*** End Patch",
			}, "\n")
			raw, _ = json.Marshal(map[string]string{"patch": patch})
		}

		if got := b.CheckTool(tool, f.repo, raw); got.Action() != want {
			rt.Fatalf("CheckTool(%s, %s, %s) = %+v, want action %v", mode, tool, raw, got, want)
		}
	})
}
