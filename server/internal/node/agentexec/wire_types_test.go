package agentexec

import (
	"bytes"
	"encoding/json"
	"testing"
)

// TestWireTypesRoundTrip keeps the named raw-JSON types byte-for-byte compatible with the former json.RawMessage
// fields: string and numeric ids, null and missing ids, nested params/result, and control payloads.
func TestWireTypesRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "codex string id and params/result",
			raw:  `{"id":"ask-1","method":"item/commandExecution/requestApproval","params":{"threadId":"t1"},"result":{"decision":"accept"},"error":null}`,
			want: `{"id":"ask-1","method":"item/commandExecution/requestApproval","params":{"threadId":"t1"},"result":{"decision":"accept"},"error":null}`,
		},
		{
			name: "codex numeric id",
			raw:  `{"id":42,"method":"turn/started","params":{},"result":null,"error":null}`,
			want: `{"id":42,"method":"turn/started","params":{},"result":null,"error":null}`,
		},
		{
			name: "codex null id",
			raw:  `{"id":null,"method":"initialize","params":null,"result":null,"error":null}`,
			want: `{"id":null,"method":"initialize","params":null,"result":null,"error":null}`,
		},
		{
			name: "codex missing id encodes as null like the raw field did",
			raw:  `{"method":"turn/completed"}`,
			want: `{"id":null,"method":"turn/completed","params":null,"result":null,"error":null}`,
		},
		{
			name: "control response",
			raw:  `{"request_id":"r1","subtype":"success","error":"","response":{"cancelled":true}}`,
			want: `{"request_id":"r1","subtype":"success","error":"","response":{"cancelled":true}}`,
		},
		{
			name: "control error text",
			raw:  `{"request_id":"r2","subtype":"error","error":"refused","response":null}`,
			want: `{"request_id":"r2","subtype":"error","error":"refused","response":null}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "control response" || tc.name == "control error text" {
				var got ControlResponse
				if err := json.Unmarshal([]byte(tc.raw), &got); err != nil {
					t.Fatal(err)
				}
				out, err := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				if compact(string(out)) != tc.want {
					t.Fatalf("encoded %s, want %s", compact(string(out)), tc.want)
				}
				if got.Error != "" && string(got.Error) != "refused" {
					t.Fatalf("error text = %q", got.Error)
				}
				return
			}
			var got CodexMessage
			if err := json.Unmarshal([]byte(tc.raw), &got); err != nil {
				t.Fatal(err)
			}
			out, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if compact(string(out)) != tc.want {
				t.Fatalf("encoded %s, want %s", compact(string(out)), tc.want)
			}
		})
	}
}

func TestMessageContentInMapKeepsJSON(t *testing.T) {
	objects := []MessageContent{
		MessageContent(`{"type":"text","text":"hi"}`),
		MessageContent(`"plain text"`),
	}
	for _, content := range objects {
		out, err := json.Marshal(map[string]any{"content": content})
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]json.RawMessage
		if err := json.Unmarshal(out, &decoded); err != nil {
			t.Fatal(err)
		}
		if compact(string(decoded["content"])) != compact(string(content)) {
			t.Fatalf("content %s encoded as %s", content, decoded["content"])
		}
	}
}

func TestTurnFailureKindPassesUnknownValues(t *testing.T) {
	kind := TurnFailureKind("some-future-kind")
	if string(kind) != "some-future-kind" {
		t.Fatalf("kind = %q", kind)
	}
	failure := TurnFailure{Text: "boom", Kind: kind}
	if failure.Text != "boom" || failure.Kind != kind {
		t.Fatalf("failure = %+v", failure)
	}
}

func compact(s string) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(s)); err != nil {
		return s
	}
	return buf.String()
}
