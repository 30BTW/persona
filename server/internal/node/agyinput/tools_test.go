package agyinput

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/transcript"
)

func tool(name string, raw json.RawMessage, truncated ...bool) (string, json.RawMessage) {
	return ToolInput(name, raw, len(truncated) > 0 && truncated[0])
}

func TestAgyToolArrayArgsAreClipped(t *testing.T) {
	big := `["` + strings.Repeat("x", 1<<20) + `"]`
	_, input := tool("view_file", json.RawMessage(big))
	if len(input) >= len(big) {
		t.Fatalf("array input not clipped: %d bytes", len(input))
	}
	if _, small := tool("view_file", json.RawMessage(`[1,2]`)); string(small) != `[1,2]` {
		t.Fatalf("small array changed: %s", small)
	}
}

func TestAgytool(t *testing.T) {
	const path = "/example/file.go"
	const content = "line1\nline2\nline3\n"
	encode := func(value string) string {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	written := func(path, content string) map[string]string {
		return map[string]string{"TargetFile": path, "CodeContent": content}
	}
	wantWrite := func(path, content string) map[string]string {
		return map[string]string{"file_path": path, "content": content}
	}
	for _, tc := range []struct {
		name, tool, wantTool string
		args, want           map[string]string
		truncated            bool
	}{
		{"encoded write", "write_to_file", "Write", written(encode(path), encode(content)), wantWrite(path, content), false},
		{"plain quoted query", "grep_search", "Grep", map[string]string{"Query": `"exact phrase"`, "SearchPath": "/example"},
			map[string]string{"pattern": `"exact phrase"`, "path": "/example"}, false},
		{"plain JSON file", "write_to_file", "Write", written("/example/file.json", `"hello"`), wantWrite("/example/file.json", `"hello"`), false},
		{"encoded tail cut", "write_to_file", "Write", written(encode(path), "\"line1\\nline2\\nli\n<truncated 41 bytes>"),
			wantWrite(path, "line1\nline2\nli"+transcript.ApproximateClipNote(55)), true},
		{"middle cut", "write_to_file", "Write", written(path, "HEAD-PART\n<truncated 40 bytes>\nTAIL-PART"),
			wantWrite(path, "HEAD-PART"+transcript.ClipNote(58)), true},
		{"encoded middle cut", "write_to_file", "Write", written(encode(path), "\"head\\n\n<truncated 10 bytes>\ntail\""),
			wantWrite(path, "head\n"+transcript.ApproximateClipNote(20)), true},
		{"tail cut after dangling backslash", "write_to_file", "Write", written(encode(path), "\"line1\\n\\\n<truncated 8 bytes>"),
			wantWrite(path, "line1\n"+transcript.ApproximateClipNote(14)), true},
		{"tail cut inside Unicode escape", "write_to_file", "Write", written(encode(path), "\"line1\\n\\u00\n<truncated 8 bytes>"),
			wantWrite(path, "line1\n"+transcript.ApproximateClipNote(14)), true},
		{"tail cut after escaped backslash", "write_to_file", "Write", written(encode(path), "\"line1\\n\\\\\n<truncated 8 bytes>"),
			wantWrite(path, "line1\n\\"+transcript.ApproximateClipNote(15)), true},
		{"encoded read", "read_file", "Read", map[string]string{"Path": encode(path)},
			map[string]string{"file_path": path}, false},
		{"encoded command", "run_command", "Bash", map[string]string{"CommandLine": encode("go test ./..."), "toolSummary": encode("Run tests")},
			map[string]string{"command": "go test ./...", "description": "Run tests", "toolSummary": "Run tests"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			want, err := json.Marshal(tc.want)
			if err != nil {
				t.Fatal(err)
			}
			tool, input := tool(tc.tool, raw, tc.truncated)
			if tool != tc.wantTool || string(input) != string(want) {
				t.Fatalf("tool input = %s %s, want %s %s", tool, input, tc.wantTool, want)
			}
		})
	}
}

func TestAgyToolInputRetainsActivityDetails(t *testing.T) {
	for _, tc := range []struct{ test, tool, raw, name, want string }{
		{"encoded command", "run_command", `{"CommandLine":"\"gh issue list\"","Cwd":"\"/project\"","toolSummary":"\"List open issues\"","WaitMsBeforeAsync":"250","IsDaemon":"false"}`,
			"Bash", `{"IsDaemon":false,"WaitMsBeforeAsync":250,"command":"gh issue list","cwd":"/project","description":"List open issues","toolSummary":"List open issues"}`},
		{"command with legacy cwd description", "run_command", `{"CommandLine":"pwd","Cwd":"/project"}`,
			"Bash", `{"command":"pwd","cwd":"/project","description":"/project"}`},
		{"subagent", "invoke_subagent", `{"Role":"research","Subagents":[{"Prompt":"Find examples"}],"toolSummary":"Gather references"}`,
			"Agent", `{"Role":"research","description":"Gather references","prompt":"[{\"Prompt\":\"Find examples\"}]","toolSummary":"Gather references"}`},
		{"source search", "grep_search", `{"Query":"ready","SearchPath":"/project","MatchPerLine":true,"toolSummary":"Find readiness checks"}`,
			"Grep", `{"MatchPerLine":true,"path":"/project","pattern":"ready","toolSummary":"Find readiness checks"}`},
		{"MCP lookup", "mcp__example__lookup", `{"query":"example","toolSummary":"Find examples"}`,
			"mcp__example__lookup", `{"query":"example","toolSummary":"Find examples"}`},
		{"numeric line bounds", "read_file", `{"Path":"\"/example/file.go\"","StartLine":"1","EndLine":"260"}`,
			"Read", `{"EndLine":260,"StartLine":1,"file_path":"/example/file.go"}`},
		{"default_api run_command", "default_api:run_command", `{"CommandLine":"go test ./..."}`,
			"Bash", `{"command":"go test ./...","description":""}`},
		{"default_api view_file", "default_api:view_file", `{"AbsolutePath":"/repo/a.go"}`,
			"Read", `{"file_path":"/repo/a.go"}`},
		{"multi_replace_file_content", "multi_replace_file_content", `{"TargetFile":"/repo/a.go","ReplacementChunks":[{"TargetContent":"a","ReplacementContent":"b"}]}`,
			"MultiEdit", `{"ReplacementChunks":[{"ReplacementContent":"b","TargetContent":"a"}],"file_path":"/repo/a.go"}`},
		{"default_api multi_replace_file_content", "default_api:multi_replace_file_content", `{"Path":"/repo/b.go"}`,
			"MultiEdit", `{"file_path":"/repo/b.go"}`},
		{"notebook_edit NotebookPath", "notebook_edit", `{"NotebookPath":"/repo/a.ipynb","new_source":"print(1)"}`,
			"NotebookEdit", `{"new_source":"print(1)","notebook_path":"/repo/a.ipynb"}`},
		{"notebook_edit TargetFile", "default_api:notebook_edit", `{"TargetFile":"/repo/b.ipynb"}`,
			"NotebookEdit", `{"notebook_path":"/repo/b.ipynb"}`},
		{"subagent Role fallback", "invoke_subagent", `{"Role":"Survey Worker","Prompt":"Summarize."}`,
			"Agent", `{"Role":"Survey Worker","description":"Survey Worker","prompt":"Summarize."}`},
		{"subagent TypeName fallback", "default_api:invoke_subagent", `{"TypeName":"research","Prompt":"Check."}`,
			"Agent", `{"TypeName":"research","description":"research","prompt":"Check."}`},
		{"unmapped default_api tool stays intact", "default_api:custom_tool", `{"x":1}`,
			"default_api:custom_tool", `{"x":1}`},
	} {
		t.Run(tc.test, func(t *testing.T) {
			name, input := tool(tc.tool, json.RawMessage(tc.raw))
			if name != tc.name || string(input) != tc.want {
				t.Fatalf("tool input = %s %s, want %s %s", name, input, tc.name, tc.want)
			}
		})
	}
}
