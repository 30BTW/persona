package transcript

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPossibleRepeat(t *testing.T) {
	long := strings.Repeat("x", 40000)
	handoff := prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Summary: strings.Repeat("z", 1000)}) + "\n"
	open := handoff[:strings.Index(handoff, "\n")]
	note := "log" + ClipNote(50000) + "\n"
	quote := func(body string) string {
		return `<persona-context kind="file" title="log" url="">` + body + "</persona-context>\n"
	}
	for _, tc := range []struct {
		name, clip, full string
		want             bool
	}{
		{"unclosed at the tag", open + ClipNote(50000), long, true},
		{"unclosed in the first line", open + "\nThis is a new" + ClipNote(50000), long, true},
		{"unclosed after a complete handoff", handoff + open + "\nThis is" + ClipNote(50000), long, true},
		{"unclosed after a shortened handoff", open + "\nThis is" + ClipNote(900) + "\n</persona-context>\n" + open + ClipNote(50000), long, true},
		{"shortened, same words", open + "\nThis is" + ClipNote(900) + "\n</persona-context>\nhello", "hello " + long, true},
		{"shortened, other words", open + "\nThis is" + ClipNote(900) + "\n</persona-context>\nhello", long, false},
		{"shortened, pasted note in other words", open + "\nThis is" + ClipNote(900) + "\n</persona-context>\n" + note + "B", note + "A" + long, false},
		{"shortened quote, same words", quote("abc"+ClipNote(900)+"\n") + "hello", quote("abcdef") + "hello", true},
		{"complete quotes differ", quote("abc") + "hello" + ClipNote(50000), quote("abd") + "hello" + long, false},
		{"unclosed user block differs", `<persona-context kind="file" title="b" url="">x` + ClipNote(50000), quote(long), false},
		{"user markup, same start", "<div>" + long[:9000] + ClipNote(50000), "<div>" + long, true},
		{"user markup differs", "<div>" + long[:9000] + ClipNote(50000), "<p>" + long, false},
		{"user markup against plain text", "<div>" + long[:9000] + ClipNote(50000), long, false},
		{"pasted note, same start", note + "A" + ClipNote(50000), note + "A" + long, true},
		{"pasted note differs", note + "B" + ClipNote(50000), note + "A" + long, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clip := proto.Item{Role: "user", Kind: proto.KindText, Text: tc.clip, FullSize: 50000}
			if got := possibleRepeat(clip, tc.full); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
