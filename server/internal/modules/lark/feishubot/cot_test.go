package feishubot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// AC3: the native AG-UI payload gives Feishu an icon and useful row subject, then output it can expand.
func TestCotToolEventsExposeIconSubjectAndOutput(t *testing.T) {
	events := CotToolCall("tu1", "p1", "Bash", "运行 · ls", "bash")
	if len(events) != 2 || events[0].Type != "TOOL_CALL_START" || events[1].Type != "TOOL_CALL_END" {
		t.Fatalf("tool-call events = %v", events)
	}
	var start map[string]any
	if err := json.Unmarshal([]byte(events[0].Content), &start); err != nil {
		t.Fatal(err)
	}
	if start["toolCallId"] != "tu1" || start["parentMessageId"] != "p1" || start["toolCallName"] != "Bash" || start["title"] != "运行 · ls" || start["icon"] != "bash" {
		t.Fatalf("TOOL_CALL_START content = %v", start)
	}

	result := CotToolResult("tu1", "a.txt\n", true)
	if result.Type != "TOOL_CALL_RESULT" {
		t.Fatalf("result event = %v", result)
	}
	var body struct {
		ToolCallID string `json:"toolCallId"`
		Content    string `json:"content"`
	}
	if err := json.Unmarshal([]byte(result.Content), &body); err != nil {
		t.Fatal(err)
	}
	var output struct {
		Type     string `json:"type"`
		Code     string `json:"code"`
		Language string `json:"language"`
	}
	if err := json.Unmarshal([]byte(body.Content), &output); err != nil {
		t.Fatal(err)
	}
	if body.ToolCallID != "tu1" || output.Type != "code" || output.Code != "a.txt\n" || output.Language != "plaintext" {
		t.Fatalf("TOOL_CALL_RESULT = %+v, output = %+v", body, output)
	}
}

func TestCotCompleteTreatsAlreadyTerminalAsSuccess(t *testing.T) {
	var msg string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "tenant_access_token") {
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"t-1","expire":7200}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":230001,"msg":"` + msg + `"}`))
	}))
	defer srv.Close()

	c := New("app", "sec", srv.URL).WithHTTP(srv.Client())
	msg = "COT already in terminal state"
	if err := c.CotComplete(context.Background(), "cot1", "om_1", "done"); err != nil {
		t.Fatalf("CotComplete on already-terminal state returned error: %v", err)
	}
	msg = "invalid request param"
	if err := c.CotComplete(context.Background(), "cot1", "om_1", "done"); err == nil {
		t.Fatal("CotComplete masked unrelated API error")
	}
}
