package imessage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os/exec"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/server/extensions/imessage/reader"
)

func testReader(t *testing.T) *reader.Reader {
	t.Helper()
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 is required for the synthetic reader fixture")
	}
	return reader.New("reader/testdata/home", sqlite, "launchd", "/Applications/Example.app")
}

func extMessage(t *testing.T, err error) string {
	t.Helper()
	var e *ext.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return ""
}

func TestConnectorListAcceptsOmittedEmptyAndNullParams(t *testing.T) {
	r := testReader(t)
	ctx := context.Background()
	allowed := []json.RawMessage{
		nil,
		json.RawMessage(""),
		json.RawMessage("   \t\n "),
		json.RawMessage("null"),
		json.RawMessage("  null\n"),
		json.RawMessage(`{}`),
		json.RawMessage(`{"future_hint":true}`),
	}
	for _, raw := range allowed {
		t.Run(string(raw), func(t *testing.T) {
			res, err := ServeReader(ctx, r, "connector.list", raw)
			if err != nil {
				t.Fatalf("ServeReader(connector.list, %q) failed: %v", string(raw), err)
			}
			data, err := json.Marshal(res)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Connectors []struct {
					ID     string `json:"id"`
					Status string `json:"status"`
				} `json:"connectors"`
			}
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatalf("decode result %s: %v", data, err)
			}
			if len(got.Connectors) != 1 || got.Connectors[0].ID != reader.ID {
				t.Fatalf("result = %s, want one %s connector", data, reader.ID)
			}
		})
	}
}

func TestConnectorListRejectsNonObjectAndDuplicateKeys(t *testing.T) {
	r := testReader(t)
	rejected := []string{
		`null 1`, `null {}`, `null null`, `NULL`,
		`[1]`, `"imessage"`, `123`, `true`, `{`, `{} {}`,
		`{"a":1,"a":2}`, `{"a":1,"A":2}`,
		`{"k":1,"K":2}`, `{"s":1,"ſ":2}`,
	}
	for _, raw := range rejected {
		t.Run(raw, func(t *testing.T) {
			_, err := ServeReader(context.Background(), r, "connector.list", json.RawMessage(raw))
			if err == nil {
				t.Fatalf("connector.list %s unexpectedly succeeded", raw)
			}
			if got := extMessage(t, err); got != "invalid parameters" {
				t.Fatalf("error = %q, want invalid parameters", got)
			}
		})
	}
}

func TestUnknownMethodReportedBeforeParamDecoding(t *testing.T) {
	r := testReader(t)
	for _, raw := range []json.RawMessage{
		nil,
		json.RawMessage("null"),
		json.RawMessage(`[1]`),
		json.RawMessage(`{`),
		json.RawMessage(`{"a":1,"A":2}`),
	} {
		_, err := ServeReader(context.Background(), r, "connector.nope", raw)
		if err == nil {
			t.Fatalf("connector.nope(%s) unexpectedly succeeded", string(raw))
		}
		if got := extMessage(t, err); got != "unknown method connector.nope" {
			t.Fatalf("connector.nope(%s) error = %q, want unknown method", string(raw), got)
		}
	}
}

func TestContentReadRejectsNullParams(t *testing.T) {
	r := testReader(t)
	for _, method := range []string{"connector.chats", "connector.older", "connector.changes", "connector.search"} {
		_, err := ServeReader(context.Background(), r, method, json.RawMessage("null"))
		if got := extMessage(t, err); got != "invalid parameters" {
			t.Fatalf("%s(null) error = %q, want invalid parameters", method, got)
		}
	}
}

func TestNodeWireConnectorListParameterlessAndNull(t *testing.T) {
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 required")
	}
	r := reader.New("reader/testdata/home", sqlite, "launchd", "/Applications/Example.app")

	client, server := net.Pipe()
	if err := client.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- ext.Serve(t.Context(), server, server, nodeProgram("darwin", func() (*reader.Reader, error) { return r, nil }))
	}()
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.ErrClosedPipe) {
				t.Errorf("extension serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("extension serve did not stop")
		}
	})

	dec := json.NewDecoder(client)
	send := func(line string) (json.RawMessage, *ext.Error) {
		t.Helper()
		if _, err := io.WriteString(client, line+"\n"); err != nil {
			t.Fatalf("write %s: %v", line, err)
		}
		var reply struct {
			Result json.RawMessage `json:"result"`
			Error  *ext.Error      `json:"error"`
		}
		if err := dec.Decode(&reply); err != nil {
			t.Fatalf("decode reply for %s: %v", line, err)
		}
		return reply.Result, reply.Error
	}

	if _, extErr := send(`{"id":"init","method":"initialize","params":` + selected + `}`); extErr != nil {
		t.Fatalf("initialize: %+v", extErr)
	}
	for _, line := range []string{
		`{"id":"1","method":"connector.list"}`,
		`{"id":"2","method":"connector.list","params":null}`,
		`{"id":"3","method":"connector.list","params":{}}`,
		`{"id":"4","method":"connector.list","params":{"future_flag":true}}`,
	} {
		res, extErr := send(line)
		if extErr != nil {
			t.Fatalf("%s failed: %+v", line, extErr)
		}
		var got struct {
			Connectors []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"connectors"`
		}
		if err := json.Unmarshal(res, &got); err != nil || len(got.Connectors) != 1 || got.Connectors[0].ID != reader.ID {
			t.Fatalf("%s result = %s %v", line, res, err)
		}
	}
	for _, tc := range []struct{ line, want string }{
		{`{"id":"5","method":"connector.list","params":[1]}`, "invalid parameters"},
		{`{"id":"6","method":"connector.list","params":{"a":1,"A":2}}`, "invalid parameters"},
		{`{"id":"7","method":"connector.chats","params":null}`, "invalid parameters"},
		{`{"id":"8","method":"connector.nope","params":[1]}`, "unknown method connector.nope"},
		{`{"id":"9","method":"connector.nope","params":null}`, "unknown method connector.nope"},
	} {
		_, extErr := send(tc.line)
		if extErr == nil || extErr.Message != tc.want {
			t.Fatalf("%s = %+v, want %q", tc.line, extErr, tc.want)
		}
	}
}
