package office

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func speakerRun(t *testing.T, exit int, args ...string) string {
	t.Helper()
	var out, diagnostic bytes.Buffer
	code := Main(args, &out, &diagnostic)
	if code != exit {
		t.Fatalf("exit %d, want %d: %s", code, exit, diagnostic.String())
	}
	if exit == 0 {
		if diagnostic.Len() != 0 || !json.Valid(out.Bytes()) {
			t.Fatal(out.String(), diagnostic.String())
		}
		return out.String()
	}
	if out.Len() != 0 || diagnostic.Len() == 0 || strings.Contains(diagnostic.String(), "private-script") {
		t.Fatalf("partial output or unredacted script: %q %q", out.String(), diagnostic.String())
	}
	return diagnostic.String()
}

func speakerFile(t *testing.T, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func speakerTemplateFor(t *testing.T, md string) speakerScript {
	t.Helper()
	raw := speakerRun(t, 0, "notes-template", md)
	var script speakerScript
	if err := json.Unmarshal([]byte(raw), &script); err != nil {
		t.Fatal(err)
	}
	if script.Version != 1 || len(script.Revision) != 64 || len(script.Slides) == 0 || strings.Contains(raw, "private") || strings.Contains(raw, md) {
		t.Fatal("unexpected source disclosure or template", raw)
	}
	for i, row := range script.Slides {
		if row.Slide != i+1 || row.Text != "" {
			t.Fatal(row)
		}
	}
	return script
}

func saveSpeakerFile(t *testing.T, file string, script speakerScript) {
	t.Helper()
	raw, err := json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}
	speakerFile(t, file, raw)
}

func TestSpeakerTemplateUsesTheRealMarkdownSplitter(t *testing.T) {
	for _, tc := range []struct {
		md    string
		count int
	}{
		{"# private title\n\nOne\n\n## Another\n\n### Detail\n\nTwo\n", 2},
		{"# private title\n\n## Still the same slide\n\n---\n\nLast", 2},
		{"# private title\n\n---\n\n---\n\n## Another\n\n---\n", 2},
		{"private opening without heading\n\n## Question\n\n# End\n", 3},
		{"private plain paragraph", 1},
	} {
		dir := t.TempDir()
		md := filepath.Join(dir, "private.md")
		speakerFile(t, md, []byte(tc.md))
		script := speakerTemplateFor(t, md)
		if len(script.Slides) != tc.count {
			t.Fatalf("expected %d slides, got %v for %q", tc.count, script, tc.md)
		}
		if again := speakerTemplateFor(t, md); again.Revision != script.Revision {
			t.Fatal("unstable source revision")
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 {
			t.Fatal("template wrote a file", entries, err)
		}
	}
}

func TestSpeakerNotesRoundTripAndIsolation(t *testing.T) {
	dir := t.TempDir()
	md := filepath.Join(dir, "talk.md")
	notes := filepath.Join(dir, "private-script.json")
	out := filepath.Join(dir, "talk.pptx")
	source := []byte("# Intro\n\nWelcome\n\n---\n\n## Second\n\nSee [guide](https://example.com/guide).\n\n---\n\n## End\n\nThanks\n")
	speakerFile(t, md, source)
	script := speakerTemplateFor(t, md)
	if len(script.Slides) != 3 {
		t.Fatal(script)
	}
	script.Slides = []speakerEntry{
		{Slide: 3, Text: "private-script ending\n\nWrap up 🐾"},
		{Slide: 1, Text: "private-script <open> & \"listen\"\r\nhttps://example.com/private-script"},
	}
	saveSpeakerFile(t, notes, script)
	raw := speakerRun(t, 0, "pptx", "--speaker-notes", notes, md, "-o", out)
	if strings.Contains(raw, "private-script") || !strings.Contains(raw, `"speaker_note_pages": 2`) {
		t.Fatal(raw)
	}
	result := readNotesReport(t, notesRun(t, 0, out))
	if result.TotalSlides != 3 || result.Linked != 2 || result.WithText != 2 || result.Unlinked != 0 ||
		result.Slides[1].Linked || result.Slides[0].Paragraphs != 2 || result.Slides[2].Paragraphs != 2 {
		t.Fatal(result)
	}
	for _, tc := range []struct{ number, want string }{
		{"1", "private-script <open> & \"listen\"\nhttps://example.com/private-script"},
		{"2", ""}, {"3", "private-script ending\nWrap up 🐾"},
	} {
		got := readNotesReport(t, notesRun(t, 0, out, "--slide", tc.number, "--text")).Slides[0]
		if got.Excerpt != tc.want {
			t.Fatalf("slide %s: %q", tc.number, got.Excerpt)
		}
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	members := parts(t, data)
	for name, xml := range members {
		if name != "ppt/notesSlides/notesSlide1.xml" && name != "ppt/notesSlides/notesSlide3.xml" &&
			strings.Contains(xml, "private-script") {
			t.Fatalf("script outside notes in %s", name)
		}
	}
	if members["ppt/notesMasters/notesMaster1.xml"] == "" || members["ppt/notesSlides/notesSlide2.xml"] != "" ||
		!strings.Contains(members["ppt/notesMasters/_rels/notesMaster1.xml.rels"], "../theme/theme1.xml") ||
		!strings.Contains(members["ppt/notesSlides/_rels/notesSlide3.xml.rels"], "../slides/slide3.xml") ||
		!strings.Contains(members["ppt/slides/_rels/slide3.xml.rels"], "../notesSlides/notesSlide3.xml") ||
		strings.Contains(members["ppt/notesSlides/_rels/notesSlide1.xml.rels"], "External") ||
		strings.Count(members["[Content_Types].xml"], noteContentType) != 2 ||
		strings.Count(members["[Content_Types].xml"], "presentationml.notesMaster+xml") != 1 ||
		!strings.Contains(members["docProps/app.xml"], "<Notes>2</Notes>") {
		t.Fatal("missing master, relationship, type or count")
	}
	plain, err := Pptx(source, dir, "talk")
	if err != nil {
		t.Fatal(err)
	}
	for name, xml := range parts(t, plain) {
		if strings.Contains(name, "notesSlide") || strings.Contains(name, "notesMaster") {
			t.Fatal("ordinary deck gained notes parts")
		}
		if strings.HasPrefix(name, "ppt/slides/slide") && members[name] != xml {
			t.Fatalf("visible slide changed: %s", name)
		}
	}
}

func TestSpeakerRevisionAndShapeErrorsKeepPreviousOutput(t *testing.T) {
	dir := t.TempDir()
	md := filepath.Join(dir, "talk.md")
	notes := filepath.Join(dir, "private-script.json")
	out := filepath.Join(dir, "talk.pptx")
	speakerFile(t, md, []byte("# First\n\n## Last"))
	script := speakerTemplateFor(t, md)
	script.Slides[0].Text = "private-script intro"
	saveSpeakerFile(t, notes, script)
	speakerFile(t, out, []byte("previous output"))
	speakerFile(t, md, []byte("# Last\n\n## First"))
	speakerRun(t, 1, "pptx", md, "--speaker-notes", notes)
	speakerFile(t, md, []byte("# First\n\n## Last"))
	for _, rows := range [][]speakerEntry{
		{}, {{Slide: 1, Text: "   "}}, {{Slide: 0, Text: "private-script"}},
		{{Slide: 3, Text: "wrong slide"}}, {{Slide: 2, Text: "one"}, {Slide: 2, Text: "two"}},
		{{Slide: 2, Text: "private-script\x00"}}, {{Slide: 2, Text: strings.Repeat("n", maxSpeakerCharacters+1)}},
	} {
		script.Slides = rows
		saveSpeakerFile(t, notes, script)
		speakerRun(t, 1, "pptx", md, "--speaker-notes", notes)
	}
	if data, err := os.ReadFile(out); err != nil || string(data) != "previous output" {
		t.Fatal("invalid script replaced the old output", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 3 {
		t.Fatal("temporary file left behind", err)
	}
}
