package main

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessage"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const selectedInit = `{"protocol":1,"extension":{"id":"imessage","version":"1.0.1"},"config":{"machines":["mac"]}}`

// connectProgram drives the same JSON-lines handshake and namespace dispatch as the real process, without
// starting a subprocess. Denied initialization never starts the Manager's host-call loop.
func connectProgram(t *testing.T, program ext.Program) func(string, string) (json.RawMessage, *ext.Error) {
	t.Helper()
	client, server := net.Pipe()
	if err := client.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- ext.Serve(t.Context(), server, server, program) }()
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
	enc, dec := json.NewEncoder(client), json.NewDecoder(client)
	return func(method, params string) (json.RawMessage, *ext.Error) {
		t.Helper()
		if err := enc.Encode(protoFrame{ID: "1", Method: method, Params: json.RawMessage(params)}); err != nil {
			t.Fatal(err)
		}
		var reply struct {
			Result json.RawMessage
			Error  *ext.Error
		}
		if err := dec.Decode(&reply); err != nil {
			t.Fatal(err)
		}
		return reply.Result, reply.Error
	}
}

func TestNodeProgramAdmission(t *testing.T) {
	cases := []struct {
		name string
		goos string
		init string
		code string
	}{
		{"not Darwin", "linux", selectedInit, "unsupported"},
		{"another extension", "darwin", strings.Replace(selectedInit, `"id":"imessage"`, `"id":"other"`, 1), wire.ErrorCodePermissionDenied},
		{"no Mac", "darwin", strings.Replace(selectedInit, `"mac"`, "", 1), wire.ErrorCodePermissionDenied},
		{"blank Mac", "darwin", strings.Replace(selectedInit, `"mac"`, `" "`, 1), wire.ErrorCodePermissionDenied},
		{"two Macs", "darwin", strings.Replace(selectedInit, `"mac"`, `"mac","second"`, 1), wire.ErrorCodePermissionDenied},
		{"network", "darwin", `{"granted":{"network":["example.com"]},` + selectedInit[1:], wire.ErrorCodePermissionDenied},
		{"hub api", "darwin", `{"granted":{"hub_api":true},` + selectedInit[1:], wire.ErrorCodePermissionDenied},
		{"hub token", "darwin", `{"hub":{"token":"test-token"},` + selectedInit[1:], wire.ErrorCodePermissionDenied},
		{"secret value", "darwin", `{"secrets":{"key":"test-value"},` + selectedInit[1:], wire.ErrorCodePermissionDenied},
		{"secret grant", "darwin", `{"granted":{"secrets":{}},` + selectedInit[1:], wire.ErrorCodePermissionDenied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var opens atomic.Int32
			program := nodeProgram(tc.goos, func() (*imessage.Reader, error) {
				opens.Add(1)
				return nil, errors.New("reader must not open")
			})
			call := connectProgram(t, program)
			_, err := call("initialize", tc.init)
			if err == nil || err.Code != tc.code {
				t.Fatalf("initialize error = %+v, want code %q", err, tc.code)
			}
			if opens.Load() != 0 {
				t.Fatal("reader opened for an inadmissible node")
			}
		})
	}
}

func TestNodeProgramDarwinInitAndScope(t *testing.T) {
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 is required for the synthetic reader fixture")
	}
	home := filepath.Join(packageDir(t), "testdata", "home")
	var opens atomic.Int32
	r := &imessage.Reader{Home: home, SQLite: sqlite}
	program := nodeProgram("darwin", func() (*imessage.Reader, error) {
		opens.Add(1)
		return r, nil
	})
	call := connectProgram(t, program)
	if _, err := call("initialize", selectedInit); err != nil {
		t.Fatalf("initialize: %+v", err)
	}
	if opens.Load() != 1 {
		t.Fatalf("reader opens = %d, want 1", opens.Load())
	}
	if _, err := call("connector.list", `{}`); err != nil {
		t.Fatalf("connector.list: %+v", err)
	}
	for _, params := range []string{
		`{"id":"other"}`,
		`{"id":"imessage","keep":"unknown"}`,
	} {
		if _, nodeErr := call("connector.chats", params); nodeErr == nil {
			t.Errorf("invalid chats params %s were accepted", params)
		}
	}
	for _, tc := range []struct{ method, params string }{
		{"connector.send", `{"id":"imessage"}`},
		{"files.read", `{"path":"chat.db"}`},
		{"connector.changes", `{"id":"imessage","keep":"all"}`},
		{"connector.search", `{"id":"imessage","query":"example","keep":"all"}`},
	} {
		if raw, nodeErr := call(tc.method, tc.params); nodeErr == nil || len(raw) != 0 {
			t.Errorf("%s %s was allowed: %s %+v", tc.method, tc.params, raw, nodeErr)
		}
	}

	raw, nodeErr := call("connector.chats", `{"id":"imessage","limit":2}`)
	var chats imessage.ChatsPage
	if nodeErr != nil || json.Unmarshal(raw, &chats) != nil || len(chats.Chats) != 2 || !chats.More {
		t.Fatalf("owner chats page: %s %+v", raw, nodeErr)
	}
	raw, nodeErr = call("connector.older", `{"id":"imessage","chat":"imessage-000000000000"}`)
	if nodeErr == nil || nodeErr.Code != "no_chat" || len(raw) != 0 {
		t.Fatalf("unknown chat: %s %+v", raw, nodeErr)
	}
	raw, nodeErr = call("connector.search", `{"id":"imessage","query":"example.com","keep":"contacts","days":36500}`)
	var hits struct{ Hits []imessage.Hit }
	if nodeErr != nil || json.Unmarshal(raw, &hits) != nil || len(hits.Hits) == 0 {
		t.Fatalf("contacts search: %s %+v", raw, nodeErr)
	}
	raw, nodeErr = call("connector.changes", `{"id":"imessage","cursor":"17","keep":"contacts"}`)
	var page imessage.ChangesPage
	if nodeErr != nil || json.Unmarshal(raw, &page) != nil || page.Next != "22" || len(page.Batches) != 1 || len(page.Batches[0].Messages) != 2 {
		t.Fatalf("archive resume 17: %s %+v", raw, nodeErr)
	}

	restarted := connectProgram(t, nodeProgram("darwin", func() (*imessage.Reader, error) { return r, nil }))
	if _, err := restarted("initialize", selectedInit); err != nil {
		t.Fatalf("restart initialize: %+v", err)
	}
	raw, nodeErr = restarted("connector.changes", `{"id":"imessage","cursor":"22","keep":"contacts"}`)
	var replay imessage.ChangesPage
	if nodeErr != nil || json.Unmarshal(raw, &replay) != nil || replay.Next != "22" || replay.More || len(replay.Batches) != 0 {
		t.Fatalf("empty terminal replay at 22: %s %+v", raw, nodeErr)
	}
}

func TestNodeProgramParameterlessAndNullConnectorListOverWire(t *testing.T) {
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 is required for the synthetic reader fixture")
	}
	home := filepath.Join(packageDir(t), "testdata", "home")
	r := &imessage.Reader{Home: home, SQLite: sqlite, Via: "launchd"}

	client, server := net.Pipe()
	if err := client.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- ext.Serve(t.Context(), server, server, nodeProgram("darwin", func() (*imessage.Reader, error) {
			return r, nil
		}))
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
	sendRaw := func(line string) (json.RawMessage, *ext.Error) {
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

	if _, extErr := sendRaw(`{"id":"init","method":"initialize","params":` + selectedInit + `}`); extErr != nil {
		t.Fatalf("initialize: %+v", extErr)
	}

	// Both parameterless JSON-RPC calls (omitted params) and package-handoff null params must answer connector.list.
	for _, line := range []string{
		`{"id":"1","method":"connector.list"}`,
		`{"id":"2","method":"connector.list","params":null}`,
		`{"id":"3","method":"connector.list","params":{}}`,
		`{"id":"4","method":"connector.list","params":{"future_flag":true}}`,
	} {
		res, extErr := sendRaw(line)
		if extErr != nil {
			t.Fatalf("%s failed: %+v", line, extErr)
		}
		var got struct {
			Connectors []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"connectors"`
		}
		if err := json.Unmarshal(res, &got); err != nil {
			t.Fatalf("%s decode result %s: %v", line, res, err)
		}
		if len(got.Connectors) != 1 || got.Connectors[0].ID != about.ID || got.Connectors[0].Status != "ok" {
			t.Fatalf("%s result = %s, want one ok imessage connector", line, res)
		}
	}

	// Non-object non-null and duplicate/folded objects on connector.list remain strictly rejected,
	// and content reads still reject null params.
	for _, line := range []string{
		`{"id":"5","method":"connector.list","params":[1]}`,
		`{"id":"6","method":"connector.list","params":{"a":1,"A":2}}`,
		`{"id":"7","method":"connector.list","params":{"k":1,"\u212a":2}}`,
		`{"id":"8","method":"connector.chats","params":null}`,
	} {
		if res, extErr := sendRaw(line); extErr == nil || extErr.Message != "invalid parameters" {
			t.Fatalf("%s = (%s, %+v), want invalid parameters", line, res, extErr)
		}
	}

	// Unknown method with null handoff params still reports unknown method.
	if res, extErr := sendRaw(`{"id":"9","method":"connector.nope","params":null}`); extErr == nil || extErr.Message != "unknown method connector.nope" {
		t.Fatalf("connector.nope(null) = (%s, %+v), want unknown method connector.nope", res, extErr)
	}
}

func TestManagerProgramAdmission(t *testing.T) {
	cases := []struct {
		name string
		init string
	}{
		{"another extension", strings.Replace(selectedInit, `"id":"imessage"`, `"id":"other"`, 1)},
		{"no Mac", strings.Replace(selectedInit, `"mac"`, "", 1)},
		{"blank Mac", strings.Replace(selectedInit, `"mac"`, `" "`, 1)},
		{"two Macs", strings.Replace(selectedInit, `"mac"`, `"mac","second"`, 1)},
		{"inactive", `{"active":{"connectors":[]},` + selectedInit[1:]},
		{"network", `{"granted":{"network":["example.com"]},` + selectedInit[1:]},
		{"hub api", `{"granted":{"hub_api":true},` + selectedInit[1:]},
		{"secret value", `{"secrets":{"key":"test-value"},` + selectedInit[1:]},
		{"secret grant", `{"granted":{"secrets":{}},` + selectedInit[1:]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			call := connectProgram(t, hubProgram())
			_, err := call("initialize", tc.init)
			if err == nil || err.Code != wire.ErrorCodePermissionDenied {
				t.Fatalf("initialize error = %+v, want permission_denied", err)
			}
		})
	}
}

func TestValidateManagerTarget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method string
		params string
		code   string
	}{
		{"own contribution", "status", `{"contribution":"imessage"}`, ""},
		{"missing contribution", "status", `{}`, wire.ErrorCodeNoContribution},
		{"foreign contribution", "status", `{"contribution":"other"}`, wire.ErrorCodeNoContribution},
		{"archive source", "archive.changes", `{"contribution":"imessage","source":"other"}`, wire.ErrorCodePermissionDenied},
		{"archive machine", "archive.changes", `{"contribution":"imessage","machine":"other"}`, wire.ErrorCodePermissionDenied},
		{"catalog source is a key", "catalog.call", `{"contribution":"imessage","source":"other"}`, ""},
		{"online machine is an event target", "machines.online", `{"contribution":"imessage","machine":"mac"}`, ""},
		{"malformed", "status", `{`, "unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateManagerTarget(tc.method, json.RawMessage(tc.params))
			if tc.code == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			var coded *ext.Error
			if !errors.As(err, &coded) || coded.Code != tc.code {
				t.Fatalf("error = %v, want code %q", err, tc.code)
			}
		})
	}
}

func TestManagerRefusesIdentityRedirectsAndWrites(t *testing.T) {
	call := connectProgram(t, hubProgram())
	if _, err := call("initialize", selectedInit); err != nil {
		t.Fatalf("initialize: %+v", err)
	}
	for _, tc := range []struct{ method, params string }{
		{"archive.changes", `{"contribution":"imessage","source":"other"}`},
		{"archive.changes", `{"contribution":"imessage","machine":"other"}`},
		{"catalog.call", `{"contribution":"imessage","source":"other","tool":"read"}`},
		{"catalog.call", `{"contribution":"imessage","source":"imessage","tool":"send"}`},
		{"tools.call", `{"contribution":"imessage","name":"imessage_send","args":{}}`},
		{"inbox.reply", `{"contribution":"imessage","text":"hello"}`},
		{"actions.do", `{"contribution":"imessage","name":"send"}`},
		{"outbound.send", `{"contribution":"imessage","text":"hello"}`},
		{"status", `{"contribution":"other"}`},
	} {
		if raw, err := call("connector."+tc.method, tc.params); err == nil || len(raw) != 0 {
			t.Errorf("allowed %s %s: %s %+v", tc.method, tc.params, raw, err)
		}
	}
}
