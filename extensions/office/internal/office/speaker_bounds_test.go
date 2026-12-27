package office

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSpeakerScriptUsesExactUniqueKeysAndRejectsInvalidText(t *testing.T) {
	token := strings.Repeat("a", 64)
	valid := `{"version":1,"source_revision":"` + token + `","slides":[{"slide":1,"text":"private-script"}]}`
	for _, bad := range []string{
		`{}`, `null`, `[]`, valid + "{}",
		strings.Replace(valid, `"version":1`, `"version":1,"version":1`, 1),
		strings.Replace(valid, `"version":1`, `"version":1.0`, 1),
		strings.Replace(valid, `"version":1`, `"version":2`, 1),
		strings.Replace(valid, `"source_revision":`, `"source_revision":null,"source_revision":`, 1),
		strings.Replace(valid, `"slide":1`, `"slide":1,"slide":2`, 1),
		strings.Replace(valid, `"slide":1`, `"Slide":1`, 1),
		strings.Replace(valid, `"slide":1`, `"slide":"1"`, 1),
		strings.Replace(valid, `"text":`, `"text":"","text":`, 1),
		strings.Replace(valid, `"text":`, `"author":"private-script","text":`, 1),
		strings.Replace(valid, `"private-script"`, "null", 1),
		strings.Replace(valid, `"private-script"`, `"\ud800"`, 1),
		strings.Replace(valid, `"private-script"`, `"\u0001"`, 1),
		strings.Replace(valid, `"private-script"`, "[\"private-script\"]", 1),
		strings.Replace(valid, "private-script", "\xff", 1),
	} {
		if got, err := parseSpeakerScript([]byte(bad), token, 2); err == nil || got != nil || strings.Contains(err.Error(), "private-script") {
			t.Fatalf("accepted bad script or leaked private text: %v %v", got, err)
		}
	}
	data := append([]byte{0xef, 0xbb, 0xbf}, []byte(valid)...)
	got, err := parseSpeakerScript(data, token, 2)
	if err != nil || got[1] != "private-script" {
		t.Fatal(got, err)
	}
	if _, err := parseSpeakerScript(data, strings.Repeat("b", 64), 2); !errors.Is(err, errSpeakerSource) {
		t.Fatal(err)
	}
}

func TestSpeakerScriptLimitsIncludeBlankRowsAndWhitespace(t *testing.T) {
	if _, err := speakerText(strings.Repeat("é", maxSpeakerCharacters)); err != nil {
		t.Fatal(err)
	}
	if _, err := speakerText(strings.Repeat("\n", maxSpeakerParagraphs)); !errors.Is(err, errSpeakerLimit) {
		t.Fatal(err)
	}
	script := speakerScript{Version: 1, Revision: strings.Repeat("a", 64)}
	for i := 0; i <= maxScriptCharacters/maxSpeakerCharacters; i++ {
		script.Slides = append(script.Slides, speakerEntry{Slide: i + 1, Text: strings.Repeat("x", maxSpeakerCharacters)})
	}
	raw, err := json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseSpeakerScript(raw, script.Revision, len(script.Slides)); !errors.Is(err, errSpeakerLimit) {
		t.Fatal(err)
	}
	script.Slides = nil
	for i := 0; i <= maxScriptParagraphs/maxSpeakerParagraphs; i++ {
		script.Slides = append(script.Slides, speakerEntry{Slide: i + 1, Text: strings.Repeat("\n", maxSpeakerParagraphs-1)})
	}
	raw, err = json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseSpeakerScript(raw, script.Revision, len(script.Slides)); !errors.Is(err, errSpeakerLimit) {
		t.Fatal(err)
	}
}

func TestSpeakerFileFlagsAndPermissions(t *testing.T) {
	dir := t.TempDir()
	md := filepath.Join(dir, "deck.md")
	scriptFile := filepath.Join(dir, "private-script.json")
	target := filepath.Join(dir, "deck.pptx")
	speakerFile(t, md, []byte("# Talk\n\nOne"))
	script := speakerTemplateFor(t, md)
	script.Slides[0].Text = "private-script\n【plain】 [text](https://example.com/private-script)"
	saveSpeakerFile(t, scriptFile, script)
	for _, args := range [][]string{
		{"notes-template"}, {"notes-template", md, "-o", target},
		{"pptx", md, "--speaker-notes", "private-script.txt"},
		{"pptx", md, "--speaker-notes", scriptFile, "--speaker-notes", scriptFile},
		{"pptx", md, "--speaker-notes="}, {"pptx", md, "--speaker-notes"},
		{"docx", md, "--speaker-notes", scriptFile}, {"check", target, "--speaker-notes", scriptFile},
	} {
		speakerRun(t, 2, args...)
	}
	speakerRun(t, 1, "pptx", md, "--speaker-notes", filepath.Join(dir, "private-script-missing.json"))
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed command left output", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Link(scriptFile, target); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(scriptFile)
		if err != nil {
			t.Fatal(err)
		}
		speakerRun(t, 1, "pptx", md, "--speaker-notes", scriptFile)
		if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, before) {
			t.Fatal("overwrote the speaker input", err)
		}
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
	}
	speakerRun(t, 0, "pptx", md, "--speaker-notes="+scriptFile)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(target)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("private deck permissions", err)
		}
		if err := os.Chmod(target, 0640); err != nil {
			t.Fatal(err)
		}
		speakerRun(t, 0, "pptx", md, "--speaker-notes", scriptFile)
		info, err = os.Stat(target)
		if err != nil || info.Mode().Perm() != 0640 {
			t.Fatal("changed existing permissions", err)
		}
	}
}

func TestChangedIllustrationInvalidatesTheNumberedScript(t *testing.T) {
	dir := t.TempDir()
	md := filepath.Join(dir, "deck.md")
	file := filepath.Join(dir, "notes.json")
	writePNG(t, dir, "image.png", 2, 2)
	speakerFile(t, md, []byte("# Photographs\n\n![Example](image.png)\n"))
	script := speakerTemplateFor(t, md)
	script.Slides[0].Text = "private-script image cue"
	saveSpeakerFile(t, file, script)
	writePNG(t, dir, "image.png", 3, 1)
	updated := speakerTemplateFor(t, md)
	if script.Revision == updated.Revision {
		t.Fatal("an image change did not invalidate the old template")
	}
	speakerRun(t, 1, "pptx", md, "--speaker-notes", file)
	updated.Slides[0].Text = "private-script replacement"
	saveSpeakerFile(t, file, updated)
	speakerRun(t, 0, "pptx", md, "--speaker-notes", file)
}

func TestVerifySpeakerDeckChecksTextBeyondAPreviewAndRejectsBrokenLinks(t *testing.T) {
	notes := map[int]string{1: strings.Repeat("z", maxNotePreview+1) + " final"}
	data, err := packPresentation([]slide{{}}, "test", notes)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifySpeakerDeck(data, 1, notes); err != nil {
		t.Fatal(err)
	}
	longer := map[int]string{1: strings.Repeat("z", maxNotePreview+1) + " other"}
	if err := verifySpeakerDeck(data, 1, longer); !errors.Is(err, errSpeakerCheck) {
		t.Fatal("missed a change beyond the preview")
	}
	for _, member := range []string{
		"ppt/notesMasters/notesMaster1.xml", "ppt/notesSlides/_rels/notesSlide1.xml.rels",
		"ppt/notesSlides/notesSlide1.xml", "ppt/slides/_rels/slide1.xml.rels",
	} {
		altered := parts(t, data)
		delete(altered, member)
		if err := verifySpeakerDeck(makeZip(t, altered), 1, notes); !errors.Is(err, errSpeakerCheck) {
			t.Fatal("missed missing member", member)
		}
	}
}
