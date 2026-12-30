package claude

import "testing"

func TestTaskOutputName(t *testing.T) {
	for in, want := range map[string]string{
		"/private/tmp/claude-501/-Users-me-w/0b1c/tasks/bzf4gh6z4.output": "bzf4gh6z4.output",
		"/tmp/claude-1000/-home-me-w/s/tasks/b1.output":                   "b1.output",
		"/home/me/w/build.log":          "",
		"/home/me/w/tasks/notes.txt":    "",
		"/home/me/w/b1.output":          "",
		"/dev/null":                     "",
		"/home/me/w/tasks/.output":      "",
		"/home/me/w/subtasks/b1.output": "",
	} {
		if got := TaskOutputName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
