package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unicode/utf16"
)

// A TextGrid in the long text format, as AliMeeting ships them: two speaker tiers with empty intervals between
// lines, a doubled quote in a text, and a point tier that has no lines.
const sampleGrid = `File type = "ooTextFile"
Object class = "TextGrid"

xmin = 0
xmax = 6
tiers? <exists>
size = 3
item []:
    item [1]:
        class = "IntervalTier"
        name = "SPK1"
        xmin = 0
        xmax = 6
        intervals: size = 3
        intervals [1]:
            xmin = 0
            xmax = 0.5
            text = ""
        intervals [2]:
            xmin = 0.5
            xmax = 2.25
            text = "我们先看第一个问题"
        intervals [3]:
            xmin = 4
            xmax = 5.5
            text = "他说""好的"""
    item [2]:
        class = "IntervalTier"
        name = "SPK2"
        xmin = 0
        xmax = 6
        intervals: size = 2
        intervals [1]:
            xmin = 2.5
            xmax = 3.75
            text = "可以"
        intervals [2]:
            xmin = 3.75
            xmax = 6
            text = " "
    item [3]:
        class = "TextTier"
        name = "events"
        xmin = 0
        xmax = 6
        points: size = 1
        points [1]:
            number = 1
            mark = "door"
`

var sampleLines = []line{
	{Voice: "SPK1", Lang: "zh", Text: "我们先看第一个问题", Start: 0.5, End: 2.25},
	{Voice: "SPK2", Lang: "zh", Text: "可以", Start: 2.5, End: 3.75},
	{Voice: "SPK1", Lang: "zh", Text: `他说"好的"`, Start: 4, End: 5.5},
}

func TestParseTextGrid(t *testing.T) {
	got, err := parseTextGrid([]byte(sampleGrid), "zh")
	if err != nil || !slices.Equal(got, sampleLines) {
		t.Fatalf("lines %+v (%v), want %+v", got, err, sampleLines)
	}
	u := utf16.Encode([]rune(sampleGrid))
	b := []byte{0xFF, 0xFE}
	for _, c := range u {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	if got, err := parseTextGrid(b, "zh"); err != nil || !slices.Equal(got, sampleLines) {
		t.Fatalf("UTF-16: %+v (%v)", got, err)
	}
	if _, err := parseTextGrid([]byte("File type = \"ooTextFile short\"\n\"TextGrid\"\n0\n6\n"), "zh"); err == nil {
		t.Fatal("the short format was read")
	}
}

// wav is a RIFF WAVE file of frames (one int16 per channel each) at rate with bits per sample.
func wav(channels, rate, bits int, frames [][]int16) []byte {
	var data bytes.Buffer
	for _, f := range frames {
		for _, v := range f {
			binary.Write(&data, binary.LittleEndian, v)
		}
	}
	var b bytes.Buffer
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, uint32(4+8+16+8+data.Len()+8+4))
	b.WriteString("WAVE")
	b.WriteString("LIST") // a chunk the reader skips
	binary.Write(&b, binary.LittleEndian, uint32(4))
	b.WriteString("INFO")
	b.WriteString("fmt ")
	binary.Write(&b, binary.LittleEndian, uint32(16))
	binary.Write(&b, binary.LittleEndian, uint16(1))
	binary.Write(&b, binary.LittleEndian, uint16(channels))
	binary.Write(&b, binary.LittleEndian, uint32(rate))
	binary.Write(&b, binary.LittleEndian, uint32(rate*channels*bits/8))
	binary.Write(&b, binary.LittleEndian, uint16(channels*bits/8))
	binary.Write(&b, binary.LittleEndian, uint16(bits))
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, uint32(data.Len()))
	b.Write(data.Bytes())
	return b.Bytes()
}

func samples(pcm []byte) []int16 {
	out := make([]int16, len(pcm)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(pcm[2*i:]))
	}
	return out
}

func TestWavFirstChannel16k(t *testing.T) {
	pcm, err := wavFirstChannel16k(wav(2, 16000, 16, [][]int16{{1, 100}, {2, 200}, {-3, 300}}))
	if err != nil || !slices.Equal(samples(pcm), []int16{1, 2, -3}) {
		t.Fatalf("first channel %v (%v)", samples(pcm), err)
	}
	pcm, err = wavFirstChannel16k(wav(1, 8000, 16, [][]int16{{0}, {100}, {200}, {300}}))
	if err != nil || len(samples(pcm)) != 8 {
		t.Fatalf("8 kHz to 16 kHz: %v (%v)", samples(pcm), err)
	}
	if _, err := wavFirstChannel16k(wav(1, 16000, 24, nil)); err == nil {
		t.Fatal("24-bit audio was read")
	}
	if _, err := wavFirstChannel16k([]byte("not a wav")); err == nil {
		t.Fatal("not a WAV was read")
	}
}

// An import writes what a run reuses: the audio to the minutes asked for, and the lines that end by then.
func TestImportPublic(t *testing.T) {
	dir := t.TempDir()
	frames := make([][]int16, 6*16000)
	for i := range frames {
		frames[i] = []int16{int16(i % 1000), 7}
	}
	wavPath, gridPath := filepath.Join(dir, "m.wav"), filepath.Join(dir, "m.TextGrid")
	if err := os.WriteFile(wavPath, wav(2, 16000, 16, frames), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gridPath, []byte(sampleGrid), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	lines, sec, err := importPublic(wavPath, gridPath, "zh-CN", 4.0/60, out)
	if err != nil || sec != 4 || !slices.Equal(lines, sampleLines[:2]) {
		t.Fatalf("import: %+v %.2f s (%v)", lines, sec, err)
	}
	pcm, err := os.ReadFile(filepath.Join(out, "meeting.pcm"))
	if err != nil || len(pcm) != 4*32000 || samples(pcm)[999] != 999 {
		t.Fatalf("meeting.pcm: %d bytes (%v)", len(pcm), err)
	}
	sb, err := os.ReadFile(filepath.Join(out, "script.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := parseScriptJSON(sb); err != nil || !slices.Equal(got, sampleLines[:2]) {
		t.Fatalf("script.json: %+v (%v)", got, err)
	}
	if lines, _, err := importPublic(wavPath, gridPath, "en-US", 0, out); err != nil || len(lines) != 3 || lines[0].Lang != "en" {
		t.Fatalf("the whole meeting in English: %+v (%v)", lines, err)
	}
}
