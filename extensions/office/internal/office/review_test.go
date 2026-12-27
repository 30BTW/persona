package office

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const wordTestNS = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"

func wordPart(root, content string) string {
	return `<w:` + root + ` xmlns:w="` + wordTestNS + `">` + content + `</w:` + root + `>`
}

func wordParts(body string) map[string]string {
	return map[string]string{"word/document.xml": wordPart("document", "<w:body>"+body+"</w:body>")}
}

func reviewDoc(t *testing.T, parts map[string]string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "private-report.docx")
	if err := os.WriteFile(file, makeZip(t, parts), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func reviewRun(t *testing.T, want int, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Main(append([]string{"review"}, args...), &stdout, &stderr)
	if code != want {
		t.Fatalf("exit %d want %d: %s", code, want, stderr.String())
	}
	if want != 0 {
		if stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatal("failure returned partial notice or missing diagnostic")
		}
		return stderr.String()
	}
	if stderr.Len() > 0 || !json.Valid(stdout.Bytes()) {
		t.Fatal(stdout.String(), stderr.String())
	}
	return stdout.String()
}

func TestWordReviewFindsRetainedChangesWithoutExposingText(t *testing.T) {
	parts := wordParts(`<w:p><w:r><w:t>private visible content</w:t></w:r></w:p>
    <w:p>
    <w:ins w:author="private author" w:id="3"><w:r><w:t>new wording</w:t></w:r></w:ins>
    <w:del w:author="private editor" w:id="4"><w:r><w:delText>earlier wording</w:delText></w:r></w:del>
    <w:r><w:rPr><w:vanish/></w:rPr><w:t>hidden sentence</w:t></w:r>
    <w:r><w:rPr><w:vanish w:val="off"/></w:rPr><w:t>not hidden</w:t></w:r>
    </w:p>`)
	parts["word/settings.xml"] = wordPart("settings", `<w:trackRevisions w:val="false"/>`)
	file := reviewDoc(t, parts)
	before, _ := os.ReadFile(file)
	text := reviewRun(t, 0, file)
	for _, private := range []string{"private", "new wording", "earlier wording", "hidden sentence", "not hidden", file} {
		if strings.Contains(text, private) {
			t.Fatal("content in default output", private)
		}
	}
	var result struct {
		Tracking bool
		Findings []struct {
			Kind, Part string
			Paragraph  int
		}
		Totals struct {
			Insertions, Deletions int
			Hidden                int `json:"hidden_runs"`
		}
	}
	if err := json.Unmarshal([]byte(text), &result); err != nil || result.Tracking || result.Totals.Insertions != 1 || result.Totals.Deletions != 1 || result.Totals.Hidden != 1 || len(result.Findings) != 3 {
		t.Fatal(err, text)
	}
	for i, kind := range []string{"insertion", "deletion", "hidden_run"} {
		row := result.Findings[i]
		if row.Kind != kind || row.Part != "document" || row.Paragraph != 2 {
			t.Fatal(row)
		}
	}
	withText := reviewRun(t, 0, file, "--excerpts")
	if !strings.Contains(withText, "earlier wording") || !strings.Contains(withText, "hidden sentence") ||
		!strings.Contains(withText, "new wording") || strings.Contains(withText, "private") || strings.Contains(withText, "not hidden") {
		t.Fatal(withText)
	}
	if after, err := os.ReadFile(file); err != nil || !bytes.Equal(before, after) {
		t.Fatal("review changed the source")
	}
}
