package panebind

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestProbeTranscriptFileBOMNilSymlinkAndBoundedRead(t *testing.T) {
	if kind, sender := ProbeTranscriptFile(nil, TranscriptPath); kind != TranscriptMissing || sender != "" {
		t.Fatalf("ProbeTranscriptFile(nil) = (%v, %q), want (TranscriptMissing, \"\")", kind, sender)
	}

	const (
		parentID = "11111111-2222-4333-8444-555555555555"
		bomID    = "aaaaaaaa-2222-4333-8444-555555555551"
		symID    = "aaaaaaaa-2222-4333-8444-555555555552"
		bigID    = "aaaaaaaa-2222-4333-8444-555555555553"
	)
	dir := t.TempDir()

	// BOM on line 1 followed by a normal line 2: must classify from line 1 (subagent), not skip line 1!
	bomBody := "\xef\xbb\xbf" +
		fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","content":"[Message] sender=%s"}`, parentID) + "\n" +
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"later"}` + "\n"
	writeTestTranscript(t, dir, bomID, TranscriptPath, bomBody)
	root, err := openTestBrain(dir, bomID)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if kind, sender := ProbeTranscriptFile(root, TranscriptPath); kind != TranscriptSubagent || sender != parentID {
		t.Fatalf("ProbeTranscriptFile(BOM) = (%v, %q), want (TranscriptSubagent, %q)", kind, sender, parentID)
	}

	// Symlink inside brain root must not be followed.
	target := writeTestTranscript(t, dir, symID, "other.jsonl", `{"type":"USER_INPUT","source":"USER_EXPLICIT"}`+"\n")
	symPath := filepath.Join(dir, "brain", symID, filepath.FromSlash(TranscriptPath))
	if err := os.MkdirAll(filepath.Dir(symPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, symPath); err == nil {
		symRoot, err := openTestBrain(dir, symID)
		if err != nil {
			t.Fatal(err)
		}
		defer symRoot.Close()
		if kind, _ := ProbeTranscriptFile(symRoot, TranscriptPath); kind != TranscriptMissing {
			t.Fatalf("ProbeTranscriptFile(symlink) = %v, want TranscriptMissing", kind)
		}
	}

	// Oversized line 1 without newline exceeding probe cap must return TranscriptUnreadable.
	oversized := bytes.Repeat([]byte("a"), (4<<20)+1024)
	writeTestTranscript(t, dir, bigID, TranscriptPath, string(oversized))
	bigRoot, err := openTestBrain(dir, bigID)
	if err != nil {
		t.Fatal(err)
	}
	defer bigRoot.Close()
	if kind, _ := ProbeTranscriptFile(bigRoot, TranscriptPath); kind != TranscriptUnreadable {
		t.Fatalf("ProbeTranscriptFile(oversized) = %v, want TranscriptUnreadable", kind)
	}
}

func TestIsSubagentOfClearedCaseFoldUUIDs(t *testing.T) {
	const (
		parentUpper = "11111111-AAAA-4333-8444-555555555555"
		parentLower = "11111111-aaaa-4333-8444-555555555555"
		subID       = "bbbbbbbb-2222-4333-8444-555555555555"
	)
	dir := t.TempDir()
	writeTestTranscript(t, dir, subID, TranscriptPath,
		fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","content":"[Message] sender=%s"}`+"\n", parentUpper))

	env := NewEnv(func(string) string { return dir }, nil, openTestBrain)
	cleared := map[string]bool{parentUpper: true}
	if !env.IsSubagentOfCleared(parentLower, cleared) {
		t.Fatal("IsSubagentOfCleared(lowercase direct match) = false, want true")
	}
	if !env.IsSubagentOfCleared(subID, cleared) {
		t.Fatal("IsSubagentOfCleared(subagent of uppercase cleared parent) = false, want true")
	}
}

func TestReconcileReportsMixedCaseUUIDAgreement(t *testing.T) {
	const (
		parentUpper = "11111111-AAAA-4333-8444-555555555555"
		parentLower = "11111111-aaaa-4333-8444-555555555555"
		subID       = "cccccccc-2222-4333-8444-555555555555"
	)
	if single, ok := NewRawReports(parentUpper, parentLower).Single(); !ok || !strings.EqualFold(single, parentLower) {
		t.Fatalf("RawReports.Single(mixed case) = (%q, %v), want agreement", single, ok)
	}

	dir := t.TempDir()
	writeTestTranscript(t, dir, parentLower, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"root"}`+"\n")
	writeTestTranscript(t, dir, subID, TranscriptPath,
		fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","content":"[Message] sender=%s"}`+"\n", parentUpper))

	env := NewEnv(
		func(string) string { return dir },
		nil,
		func(d, id string) (*os.Root, error) {
			// Simulate case-sensitive filesystem where brain directory uses lowercase UUID.
			if id == parentUpper {
				return nil, os.ErrNotExist
			}
			return openTestBrain(d, id)
		},
	)
	// herdr reports subagent (resolves to verified parentLower), hook reports parentUpper (unverified):
	// both agree on the same parent UUID and must not unbind the pane!
	next, result, _ := env.ReconcileReports(NewRawReports(subID, parentUpper), Binding{}, nil)
	if !strings.EqualFold(result, parentLower) || !next.Verified() {
		t.Fatalf("ReconcileReports(sub, parentUpper) = (binding=%+v, result=%q), want verified %q", next, result, parentLower)
	}
}

func TestRapidPanebindBOMAndCaseInvariance(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		id := rapid.SampledFrom([]string{
			"11111111-aaaa-4333-8444-555555555555",
			"abcdef01-2345-4678-89ab-cdef01234567",
		}).Draw(rt, "id")
		a := id
		b := id
		if rapid.Bool().Draw(rt, "upperA") {
			a = strings.ToUpper(a)
		}
		if rapid.Bool().Draw(rt, "upperB") {
			b = strings.ToUpper(b)
		}
		single, ok := NewRawReports(a, b).Single()
		if !ok || !strings.EqualFold(single, id) {
			rt.Fatalf("RawReports(%q, %q).Single() = (%q, %v), want agreement with %q", a, b, single, ok, id)
		}
		if !hasFoldKey(map[string]bool{a: true}, b) {
			rt.Fatalf("hasFoldKey({%q: true}, %q) = false, want true", a, b)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		const id = "dddddddd-2222-4333-8444-555555555555"
		const parent = "11111111-2222-4333-8444-555555555555"
		body := rapid.SampledFrom([]string{
			fmt.Sprintf(`{"type":"SYSTEM_MESSAGE","content":"sender=%s"}`+"\n", parent),
			`{"type":"CORTEX_STEP_TYPE_SYSTEM_MESSAGE","content":"hi"}` + "\n",
			`{"type":"USER_INPUT","source":"SUBAGENT","content":"hi"}` + "\n",
			`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"hi"}` + "\n",
		}).Draw(rt, "body")
		writeTestTranscript(t, dir, id, TranscriptPath, body)
		writeTestTranscript(t, dir, id, "bom.jsonl", "\xef\xbb\xbf"+body)
		root, err := openTestBrain(dir, id)
		if err != nil {
			rt.Fatal(err)
		}
		defer root.Close()
		k1, s1 := ProbeTranscriptFile(root, TranscriptPath)
		k2, s2 := ProbeTranscriptFile(root, "bom.jsonl")
		if k1 != k2 || s1 != s2 {
			rt.Fatalf("BOM changed probe result: plain=(%v,%q) bom=(%v,%q)", k1, s1, k2, s2)
		}
	})
}
