package office

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxSpeakerBytes      = 2 << 20
	maxSpeakerCharacters = 8000
	maxScriptCharacters  = 128000
	maxSpeakerParagraphs = 200
	maxScriptParagraphs  = 4096
)

var (
	errSpeakerInput  = errors.New("use a valid notes template with at least one nonempty speaker note")
	errSpeakerSource = errors.New("the source changed, refresh the notes template and review the slide numbers")
	errSpeakerLimit  = errors.New("the speaker notes exceed the size or paragraph limit")
	errSpeakerCheck  = errors.New("could not verify the generated speaker notes, the previous output is unchanged")
)

type speakerEntry struct {
	Slide int    `json:"slide"`
	Text  string `json:"text"`
}

type speakerScript struct {
	Version  int            `json:"version"`
	Revision string         `json:"source_revision"`
	Slides   []speakerEntry `json:"slides"`
}

// Reuse the actual Markdown splitter. Headings only start slides in the
// absence of explicit separators, and empty sections do not create slides.
func presentationSlides(src []byte, dir string) ([]slide, error) {
	blocks, err := parse(src, dir)
	if err != nil {
		return nil, err
	}
	slides := split(blocks)
	if len(slides) == 0 {
		return nil, errEmpty
	}
	return slides, nil
}

// Bind the numbered script to the Markdown bytes and each image actually
// used by the deck. Output names, timestamps and the script stay outside
// this revision so authors can reuse a reviewed template for another copy.
func speakerRevision(src []byte, slides []slide) string {
	h := sha256.New()
	fmt.Fprintf(h, "speaker-notes/v1/%d/%d/", len(slides), len(src))
	h.Write(src)
	for i, s := range slides {
		if s.img != nil {
			fmt.Fprintf(h, "/%d/%d/", i+1, len(s.img.data))
			h.Write(s.img.data)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func speakerTemplateCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") || args[0] == "" {
		fmt.Fprintln(stderr, "usage: office notes-template file.md")
		return 2
	}
	src, err := readRegularFile(args[0], maxInputBytes)
	if err != nil || !utf8.Valid(src) || bytes.IndexByte(src, 0) >= 0 {
		fmt.Fprintln(stderr, "provide a regular UTF-8 Markdown file")
		return 1
	}
	slides, err := presentationSlides(src, filepath.Dir(args[0]))
	if err != nil || len(slides) > maxCheckSlides {
		fmt.Fprintln(stderr, "check the Markdown source, local pictures and slide count")
		return 1
	}
	script := speakerScript{Version: 1, Revision: speakerRevision(src, slides), Slides: make([]speakerEntry, len(slides))}
	for i := range script.Slides {
		script.Slides[i].Slide = i + 1
	}
	return printJSON(stdout, stderr, script)
}

// A script is plain text. Do not pass it through Markdown, the hyperlink
// renderer or the image resolver. Reject characters the XML writer would
// otherwise discard and refuse unpaired JSON surrogates.
func speakerText(s string) (string, error) {
	text := strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	if utf8.RuneCountInString(text) > maxSpeakerCharacters || strings.Count(text, "\n") >= maxSpeakerParagraphs {
		return "", errSpeakerLimit
	}
	for _, r := range text {
		if (r < 0x20 && r != '\n' && r != '\t') || r == utf8.RuneError || r == 0xfffe || r == 0xffff {
			return "", errSpeakerInput
		}
	}
	return text, nil
}

func speakerInteger(d *json.Decoder) (int, error) {
	value, err := d.Token()
	n, ok := value.(json.Number)
	if err != nil || !ok {
		return 0, errSpeakerInput
	}
	i, err := strconv.Atoi(string(n))
	if err != nil {
		return 0, errSpeakerInput
	}
	return i, nil
}

func speakerDelimiter(d *json.Decoder, want json.Delim) bool {
	token, err := d.Token()
	return err == nil && token == want
}

func speakerString(d *json.Decoder) (string, bool) {
	token, err := d.Token()
	text, ok := token.(string)
	return text, err == nil && ok
}

func readSpeakerEntry(d *json.Decoder) (speakerEntry, error) {
	var entry speakerEntry
	if !speakerDelimiter(d, '{') {
		return entry, errSpeakerInput
	}
	hasText := false
	for d.More() {
		key, ok := speakerString(d)
		if !ok {
			return entry, errSpeakerInput
		}
		switch key {
		case "slide":
			if entry.Slide != 0 {
				return entry, errSpeakerInput
			}
			n, err := speakerInteger(d)
			if err != nil || n <= 0 {
				return entry, errSpeakerInput
			}
			entry.Slide = n
		case "text":
			text, ok := speakerString(d)
			if hasText || !ok {
				return entry, errSpeakerInput
			}
			value, err := speakerText(text)
			if err != nil {
				return entry, err
			}
			hasText, entry.Text = true, value
		default:
			return entry, errSpeakerInput
		}
	}
	if !speakerDelimiter(d, '}') || !hasText || entry.Slide == 0 {
		return entry, errSpeakerInput
	}
	return entry, nil
}

// Parse the original field sequence. Duplicate or case-folded keys must
// never select a different page from the one the author reviewed.
func parseSpeakerScript(raw []byte, revision string, count int) (map[int]string, error) {
	if len(raw) > maxSpeakerBytes {
		return nil, errSpeakerLimit
	}
	if !utf8.Valid(raw) || count < 1 || count > maxCheckSlides {
		return nil, errSpeakerInput
	}
	d := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))))
	d.UseNumber()
	if !speakerDelimiter(d, '{') {
		return nil, errSpeakerInput
	}
	fields := map[string]bool{}
	rows := map[int]bool{}
	notes := map[int]string{}
	characters, paragraphs := 0, 0
	for d.More() {
		name, ok := speakerString(d)
		if !ok || fields[name] {
			return nil, errSpeakerInput
		}
		fields[name] = true
		switch name {
		case "version":
			if v, err := speakerInteger(d); err != nil || v != 1 {
				return nil, errSpeakerInput
			}
		case "source_revision":
			value, ok := speakerString(d)
			if !ok || value != revision {
				return nil, errSpeakerSource
			}
		case "slides":
			if !speakerDelimiter(d, '[') {
				return nil, errSpeakerInput
			}
			for d.More() {
				if len(rows) >= count {
					return nil, errSpeakerInput
				}
				row, err := readSpeakerEntry(d)
				if err != nil {
					return nil, err
				}
				if row.Slide > count || rows[row.Slide] {
					return nil, errSpeakerInput
				}
				rows[row.Slide] = true
				characters += utf8.RuneCountInString(row.Text)
				paragraphs += strings.Count(row.Text, "\n") + 1
				if characters > maxScriptCharacters || paragraphs > maxScriptParagraphs {
					return nil, errSpeakerLimit
				}
				if strings.TrimSpace(row.Text) != "" {
					notes[row.Slide] = row.Text
				}
			}
			if !speakerDelimiter(d, ']') {
				return nil, errSpeakerInput
			}
		default:
			return nil, errSpeakerInput
		}
	}
	if !speakerDelimiter(d, '}') || len(fields) != 3 || len(notes) == 0 {
		return nil, errSpeakerInput
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errSpeakerInput
	}
	return notes, nil
}

func speakerDeck(src []byte, dir, title, file, target string) ([]byte, int, error) {
	if info, err := os.Stat(target); err == nil {
		if input, err := os.Stat(file); err == nil && os.SameFile(info, input) {
			return nil, 0, errors.New("choose an output separate from the speaker notes file")
		}
	}
	raw, err := readRegularFile(file, maxSpeakerBytes)
	if err != nil {
		return nil, 0, errSpeakerInput
	}
	slides, err := presentationSlides(src, dir)
	if err != nil {
		return nil, 0, err
	}
	notes, err := parseSpeakerScript(raw, speakerRevision(src, slides), len(slides))
	if err != nil {
		return nil, 0, err
	}
	data, err := packPresentation(slides, title, notes)
	if err != nil {
		return nil, 0, err
	}
	if err := verifySpeakerDeck(data, len(slides), notes); err != nil {
		return nil, 0, errSpeakerCheck
	}
	return data, len(notes), nil
}
