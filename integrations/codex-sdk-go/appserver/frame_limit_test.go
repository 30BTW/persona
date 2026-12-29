package appserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// frameLimitTestFrame is a valid JSON-RPC response line well above the small
// limits used below.
func frameLimitTestFrame() []byte {
	return []byte(`{"jsonrpc":"2.0","id":1,"result":"` + strings.Repeat("a", 400) + `"}` + "\n")
}

// TestWithMaxFrameBytesPropagatesToTransport proves the option reaches the
// stdio transport's line reader instead of being stored on the client only.
func TestWithMaxFrameBytesPropagatesToTransport(t *testing.T) {
	tr := NewStdioTransport(bytes.NewReader(nil), io.Discard)
	c := NewClient(tr, WithMaxFrameBytes(128))

	st, ok := tr.(*stdioTransport)
	if !ok {
		t.Fatalf("transport = %T, want *stdioTransport", tr)
	}
	if st.maxLine != 128 {
		t.Fatalf("transport maxLine = %d, want 128 (option did not propagate)", st.maxLine)
	}
	if c.maxFrame != 128 {
		t.Fatalf("client maxFrame = %d, want 128", c.maxFrame)
	}
}

// TestWithMaxFrameBytesIgnoresNonPositive keeps the built-in default when the
// option is unset or invalid.
func TestWithMaxFrameBytesIgnoresNonPositive(t *testing.T) {
	for _, n := range []int{0, -1} {
		tr := NewStdioTransport(bytes.NewReader(nil), io.Discard)
		NewClient(tr, WithMaxFrameBytes(n))
		st := tr.(*stdioTransport)
		if st.maxLine != defaultMaxFrameBytes {
			t.Fatalf("WithMaxFrameBytes(%d) set maxLine = %d, want default %d", n, st.maxLine, defaultMaxFrameBytes)
		}
	}

	tr := NewStdioTransport(bytes.NewReader(nil), io.Discard)
	NewClient(tr)
	if tr.(*stdioTransport).maxLine != defaultMaxFrameBytes {
		t.Fatal("default client did not keep the transport default")
	}
}

// TestMaxFrameBytesShrinkAndGrowEnforced feeds one real frame under a tight
// limit (must be rejected) and a loose limit (must be accepted), proving the
// configured value is what the reader enforces in both directions.
func TestMaxFrameBytesShrinkAndGrowEnforced(t *testing.T) {
	frame := frameLimitTestFrame()

	t.Run("small limit rejects oversized real frame", func(t *testing.T) {
		tr := NewStdioTransport(bytes.NewReader(frame), io.Discard)
		NewClient(tr, WithMaxFrameBytes(64))
		_, err := tr.ReadFrame()
		if err == nil {
			t.Fatal("ReadFrame accepted a frame larger than the configured 64 bytes")
		}
		if !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("err = %v, want frame-exceeds error", err)
		}
	})

	t.Run("large limit accepts same frame", func(t *testing.T) {
		tr := NewStdioTransport(bytes.NewReader(frame), io.Discard)
		NewClient(tr, WithMaxFrameBytes(4096))
		line, err := tr.ReadFrame()
		if err != nil {
			t.Fatalf("ReadFrame with 4096-byte limit: %v", err)
		}
		if !bytes.Contains(line, []byte(strings.Repeat("a", 400))) {
			t.Fatalf("frame payload truncated: %d bytes", len(line))
		}
	})
}

// TestClientRunStopsOnOversizedFrame exercises the full read loop: a real
// oversized frame written to the transport makes Run return the limit error.
func TestClientRunStopsOnOversizedFrame(t *testing.T) {
	r, w := io.Pipe()
	tr := NewStdioTransport(r, io.Discard)
	c := NewClient(tr, WithMaxFrameBytes(64))

	runErr := make(chan error, 1)
	go func() { runErr <- c.Run() }()

	frame := []byte(`{"jsonrpc":"2.0","id":1,"result":"` + strings.Repeat("x", 300) + `"}` + "\n")
	if _, err := w.Write(frame); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-runErr:
		if err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("Run err = %v, want frame-exceeds error", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop when the frame exceeded WithMaxFrameBytes")
	}

	_ = w.Close()
	_ = c.Close()
}

// TestCallOversizedFramePreservesHealthyClient proves an oversized outbound
// Call returns the frame-limit error without closing the stdio client,
// failing concurrent in-flight calls, or breaking subsequent RPCs.
func TestCallOversizedFramePreservesHealthyClient(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer inR.Close()
	defer inW.Close()
	defer outR.Close()
	defer outW.Close()

	c := NewClient(NewStdioTransport(outR, inW), WithMaxFrameBytes(256))
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = c.Run()
	}()
	defer func() {
		_ = outW.Close()
		_ = c.Close()
		<-runDone
	}()

	serverTr := NewStdioTransport(inR, outW)
	firstReceived := make(chan struct{})
	releaseFirst := make(chan struct{})
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		for i := 0; i < 2; i++ {
			line, rErr := serverTr.ReadFrame()
			if rErr != nil {
				return
			}
			var req Request
			if err := json.Unmarshal(line, &req); err != nil {
				return
			}
			if i == 0 {
				close(firstReceived)
				<-releaseFirst
			}
			b, _ := json.Marshal(Response{JSONRPC: JSONRPCVersion, ID: req.ID, Result: json.RawMessage(`{}`)})
			if wErr := serverTr.WriteFrame(b); wErr != nil {
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Start a concurrent normal call and wait until the server has received it.
	firstErr := make(chan error, 1)
	go func() {
		firstErr <- c.Call(ctx, MethodThreadNameSet, ThreadNameSetParams{ThreadID: "th1", Name: "first"}, nil)
	}()
	select {
	case <-firstReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive concurrent sibling call")
	}

	// Send an oversized call; it must fail with the frame-limit error without closing c.
	oversizedErr := c.Call(ctx, MethodTurnStart, map[string]string{"prompt": strings.Repeat("a", 400)}, nil)
	if oversizedErr == nil {
		close(releaseFirst)
		t.Fatal("oversized Call succeeded, want frame-limit error")
	}
	if errors.Is(oversizedErr, ErrClosed) {
		close(releaseFirst)
		t.Fatalf("oversized Call returned ErrClosed (%v), want frame-limit error", oversizedErr)
	}
	if !strings.Contains(oversizedErr.Error(), "exceeds") {
		close(releaseFirst)
		t.Fatalf("oversized Call err = %v, want frame-exceeds error", oversizedErr)
	}
	select {
	case <-c.Done():
		close(releaseFirst)
		t.Fatal("client closed after oversized outbound Call")
	default:
	}

	// The concurrent sibling call and a subsequent call must both still succeed.
	close(releaseFirst)
	select {
	case err := <-firstErr:
		if err != nil {
			t.Fatalf("concurrent sibling call failed after oversized Call: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("concurrent sibling call did not complete")
	}

	if err := c.Call(ctx, MethodThreadNameSet, ThreadNameSetParams{ThreadID: "th1", Name: "second"}, nil); err != nil {
		t.Fatalf("subsequent call after oversized Call failed: %v", err)
	}
	<-serverDone
}

// TestApprovalOversizedResultSendsRPCError proves an approval/user-input reply
// exceeding the frame limit falls back to a JSON-RPC error response instead of
// being silently dropped and hanging the server request.
func TestApprovalOversizedResultSendsRPCError(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer inR.Close()
	defer inW.Close()
	defer outR.Close()
	defer outW.Close()

	c := NewClient(
		NewStdioTransport(outR, inW),
		WithMaxFrameBytes(256),
		WithApprovalHandler(func(ctx context.Context, req *ServerRequest, p *ApprovalRequest) (any, error) {
			return NewUserInputAnswer(map[string][]string{"q1": {strings.Repeat("x", 400)}}), nil
		}),
	)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = c.Run()
	}()
	defer func() {
		_ = outW.Close()
		_ = c.Close()
		<-runDone
	}()

	serverTr := NewStdioTransport(inR, outW)
	reqBytes, err := json.Marshal(map[string]any{
		"jsonrpc": JSONRPCVersion,
		"id":      "req-oversized",
		"method":  RequestUserInput,
		"params":  map[string]any{"threadId": "th1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := serverTr.WriteFrame(reqBytes); err != nil {
		t.Fatal(err)
	}

	replyCh := make(chan []byte, 1)
	readErrCh := make(chan error, 1)
	go func() {
		line, rErr := serverTr.ReadFrame()
		if rErr != nil {
			readErrCh <- rErr
			return
		}
		replyCh <- line
	}()

	select {
	case line := <-replyCh:
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.ID.String() != "s:req-oversized" {
			t.Fatalf("resp id = %s, want s:req-oversized", resp.ID.String())
		}
		if resp.Error == nil || resp.Error.Code != CodeInternalError {
			t.Fatalf("resp error = %+v, want CodeInternalError", resp.Error)
		}
		if !strings.Contains(resp.Error.Message, "exceeds") {
			t.Fatalf("resp error message = %q, want frame-exceeds detail", resp.Error.Message)
		}
	case rErr := <-readErrCh:
		t.Fatalf("server ReadFrame error: %v", rErr)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected JSON-RPC error response for oversized approval result")
	}
}

func TestExactMaxFrameBytesRoundTripLFAndCRLF(t *testing.T) {
	prefix := `{"jsonrpc":"2.0","id":1,"result":"`
	suffix := `"}`
	payload := []byte(prefix + strings.Repeat("z", 128-len(prefix)-len(suffix)) + suffix)
	if len(payload) != 128 {
		t.Fatalf("payload len = %d, want 128", len(payload))
	}

	t.Run("WriteFrame and ReadFrame agree at exact limit", func(t *testing.T) {
		var wire bytes.Buffer
		wTr := NewStdioTransport(bytes.NewReader(nil), &wire)
		NewClient(wTr, WithMaxFrameBytes(128))
		if err := wTr.WriteFrame(payload); err != nil {
			t.Fatalf("WriteFrame at exact limit: %v", err)
		}
		rTr := NewStdioTransport(&wire, io.Discard)
		NewClient(rTr, WithMaxFrameBytes(128))
		got, err := rTr.ReadFrame()
		if err != nil {
			t.Fatalf("ReadFrame rejected exact-limit frame written by WriteFrame: %v", err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("got = %q, want %q", got, payload)
		}
	})

	t.Run("CRLF at exact limit including split across bufio buffer boundary", func(t *testing.T) {
		var wire bytes.Buffer
		wire.Write(payload)
		wire.WriteString("\r\n")
		// Small bufio buffer (16 bytes) forces ReadSlice('\n') across multiple refills
		// including splitting between '\r' and '\n'.
		r := bufio.NewReaderSize(&wire, 16)
		got, err := readLineLimited(r, len(payload))
		if err != nil {
			t.Fatalf("readLineLimited(exact CRLF): %v", err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("got len=%d, want %d", len(got), len(payload))
		}

		// One byte over limit with CRLF must still fail.
		var over bytes.Buffer
		over.Write(payload)
		over.WriteByte('x')
		over.WriteString("\r\n")
		if _, err := readLineLimited(bufio.NewReaderSize(&over, 16), len(payload)); err == nil {
			t.Fatal("readLineLimited accepted limit+1 payload with CRLF")
		}
	})

	t.Run("WriteFrame rejects embedded CR or LF", func(t *testing.T) {
		var wire bytes.Buffer
		tr := NewStdioTransport(bytes.NewReader(nil), &wire)
		for _, bad := range [][]byte{
			[]byte("{\"a\":1}\n{\"b\":2}"),
			[]byte("{\"a\":1}\r{\"b\":2}"),
		} {
			if err := tr.WriteFrame(bad); err == nil {
				t.Fatalf("WriteFrame(%q) succeeded, want newline error", bad)
			}
		}
		if wire.Len() != 0 {
			t.Fatalf("WriteFrame wrote %d bytes for invalid frame", wire.Len())
		}
	})
}

func TestApprovalOversizedErrorFallsBackToBoundedRPCError(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer inR.Close()
	defer inW.Close()
	defer outR.Close()
	defer outW.Close()

	// Include multi-byte UTF-8 runes in the error message so truncation must stay valid UTF-8.
	hugeErr := errors.New("denied: " + strings.Repeat("界", 200))
	c := NewClient(
		NewStdioTransport(outR, inW),
		WithMaxFrameBytes(160),
		WithApprovalHandler(func(ctx context.Context, req *ServerRequest, p *ApprovalRequest) (any, error) {
			return nil, hugeErr
		}),
	)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = c.Run()
	}()
	defer func() {
		_ = outW.Close()
		_ = c.Close()
		<-runDone
	}()

	serverTr := NewStdioTransport(inR, outW)
	reqBytes, err := json.Marshal(map[string]any{
		"jsonrpc": JSONRPCVersion,
		"id":      "req-huge-err",
		"method":  RequestCommandApproval,
		"params":  map[string]any{"threadId": "th1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := serverTr.WriteFrame(reqBytes); err != nil {
		t.Fatal(err)
	}

	replyCh := make(chan []byte, 1)
	readErrCh := make(chan error, 1)
	go func() {
		line, rErr := serverTr.ReadFrame()
		if rErr != nil {
			readErrCh <- rErr
			return
		}
		replyCh <- line
	}()

	select {
	case line := <-replyCh:
		if len(line) > 160 {
			t.Fatalf("error frame length = %d, want <= 160", len(line))
		}
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.ID.String() != "s:req-huge-err" {
			t.Fatalf("resp id = %s, want s:req-huge-err", resp.ID.String())
		}
		if resp.Error == nil || resp.Error.Code != CodeInternalError {
			t.Fatalf("resp error = %+v, want CodeInternalError", resp.Error)
		}
		if !utf8.ValidString(resp.Error.Message) {
			t.Fatalf("truncated error message is not valid UTF-8: %q", resp.Error.Message)
		}
		if !strings.HasPrefix(resp.Error.Message, "denied: ") {
			t.Fatalf("resp error message = %q, want preserved prefix", resp.Error.Message)
		}
	case rErr := <-readErrCh:
		t.Fatalf("server ReadFrame error: %v", rErr)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected bounded JSON-RPC error response for oversized approval error")
	}
}

func TestMaxIntFrameLimitMultiChunk(t *testing.T) {
	// A frame larger than bufio.Reader's 64 KiB buffer forces bufio.ErrBufferFull
	// and must not overflow limit+1 when configured with math.MaxInt.
	body := strings.Repeat("m", 80*1024)
	frame := []byte(`{"jsonrpc":"2.0","id":1,"result":"` + body + `"}` + "\n")
	tr := NewStdioTransport(bytes.NewReader(frame), io.Discard)
	NewClient(tr, WithMaxFrameBytes(math.MaxInt))
	got, err := tr.ReadFrame()
	if err != nil {
		t.Fatalf("ReadFrame with math.MaxInt limit failed: %v", err)
	}
	if !bytes.Contains(got, []byte(body)) {
		t.Fatalf("decoded frame len = %d, missing full payload", len(got))
	}
}

func TestUnsendableApprovalErrorClosesClientAndSignalsPeerEOF(t *testing.T) {
	// 55-byte execCommandApproval request fits a 60-byte limit, while the smallest
	// possible JSON-RPC error response for id 1 is 61 bytes.
	reqLine := []byte(`{"jsonrpc":"2.0","id":1,"method":"execCommandApproval"}`)
	if len(reqLine) > 60 {
		t.Fatalf("fixture reqLine len = %d, want <= 60", len(reqLine))
	}
	minErrLine, err := encodeFrame(Response{JSONRPC: JSONRPCVersion, ID: NumberID(1), Error: &RPCError{Code: CodeInternalError, Message: ""}})
	if err != nil {
		t.Fatal(err)
	}
	if len(minErrLine) <= 60 {
		t.Fatalf("fixture minErrLine len = %d, want > 60", len(minErrLine))
	}

	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = inR.Close()
		_ = inW.Close()
		t.Fatal(err)
	}
	defer inR.Close()
	defer inW.Close()
	defer outR.Close()
	defer outW.Close()

	c := NewClient(
		NewStdioTransport(outR, inW),
		WithMaxFrameBytes(60),
		WithApprovalHandler(func(ctx context.Context, req *ServerRequest, p *ApprovalRequest) (any, error) {
			return nil, nil
		}),
	)
	runErrCh := make(chan error, 1)
	go func() { runErrCh <- c.Run() }()
	defer func() {
		_ = outW.Close()
		_ = c.Close()
	}()

	serverTr := NewStdioTransport(inR, outW)
	if err := serverTr.WriteFrame(reqLine); err != nil {
		t.Fatalf("server WriteFrame: %v", err)
	}

	// Server blocks waiting for the client's reply; when no error envelope fits,
	// the client must close its outbound pipe so the peer observes EOF instead
	// of waiting forever.
	peerReadErr := make(chan error, 1)
	go func() {
		_, rErr := serverTr.ReadFrame()
		peerReadErr <- rErr
	}()

	select {
	case <-c.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("client stayed open after unsendable approval error")
	}

	select {
	case rErr := <-peerReadErr:
		if !errors.Is(rErr, io.EOF) {
			t.Fatalf("peer ReadFrame err = %v, want io.EOF", rErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stdio peer did not observe EOF after unsendable approval error")
	}

	// Peer closes its stdout on stdin EOF, letting Client.Run exit cleanly.
	_ = outW.Close()
	select {
	case runErr := <-runErrCh:
		if !errors.Is(runErr, io.EOF) {
			t.Fatalf("Run err = %v, want io.EOF", runErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Client.Run did not exit after peer closed stdout")
	}
}

func TestReadLineLimitedRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		useMaxInt := rapid.Bool().Draw(t, "useMaxInt")
		limit := rapid.IntRange(1, 64).Draw(t, "limit")
		if useMaxInt {
			limit = math.MaxInt
		}
		bufSize := rapid.IntRange(16, 48).Draw(t, "bufSize")
		var payLen int
		if useMaxInt {
			payLen = rapid.IntRange(0, 128).Draw(t, "payLenMaxInt")
		} else {
			delta := rapid.IntRange(-2, 2).Draw(t, "delta")
			payLen = max(0, limit+delta)
		}

		payload := make([]byte, payLen)
		for i := range payload {
			if rapid.IntRange(0, 15).Draw(t, "crChance") == 0 {
				payload[i] = '\r'
			} else {
				payload[i] = byte('a' + rapid.IntRange(0, 25).Draw(t, "ch"))
			}
		}

		mode := rapid.IntRange(0, 2).Draw(t, "mode") // 0: LF, 1: CRLF, 2: EOF
		var wire []byte
		wire = append(wire, payload...)
		switch mode {
		case 0:
			if len(payload) > 0 && payload[len(payload)-1] == '\r' {
				payload[len(payload)-1] = 'x'
				wire[len(wire)-1] = 'x'
			}
			wire = append(wire, '\n')
		case 1:
			wire = append(wire, '\r', '\n')
		}

		got, err := readLineLimited(bufio.NewReaderSize(bytes.NewReader(wire), bufSize), limit)
		if payLen > limit {
			if err == nil {
				t.Fatalf("accepted oversized payload (limit=%d buf=%d payLen=%d mode=%d)", limit, bufSize, payLen, mode)
			}
			return
		}
		if mode == 2 && payLen == 0 {
			if !errors.Is(err, io.EOF) {
				t.Fatalf("empty EOF err = %v, want io.EOF", err)
			}
			return
		}
		if err != nil {
			t.Fatalf("unexpected err %v (limit=%d buf=%d payLen=%d mode=%d)", err, limit, bufSize, payLen, mode)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("got %q, want %q", got, payload)
		}
	})
}

func TestSendErrorBoundedRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var id ID
		if rapid.Bool().Draw(t, "numericID") {
			id = NumberID(rapid.Int64Range(0, 9999).Draw(t, "numID"))
		} else {
			id = StringID(rapid.StringMatching(`[a-z0-9_-]{1,12}`).Draw(t, "strID"))
		}
		baseLine, err := encodeFrame(Response{JSONRPC: JSONRPCVersion, ID: id, Error: &RPCError{Code: CodeInternalError, Message: ""}})
		if err != nil {
			t.Fatal(err)
		}
		// Sample limits both below and above the minimum envelope length.
		limit := max(1, len(baseLine)+rapid.IntRange(-5, 80).Draw(t, "limitDelta"))

		parts := rapid.SliceOfN(rapid.SampledFrom([]string{
			"a", "界", "🚀", `"`, `\`, `<`, `>`, `&`, "\n", "\xff", "error: ",
		}), 0, 40).Draw(t, "msgParts")
		msg := strings.Join(parts, "")

		tr := newScriptedTransport()
		c := NewClient(tr, WithMaxFrameBytes(limit))
		defer c.Close()

		sendErr := c.sendErrorBounded(id, CodeInternalError, msg)
		if len(baseLine) > limit {
			if sendErr == nil {
				t.Fatalf("expected error when min envelope (%d) > limit (%d)", len(baseLine), limit)
			}
			select {
			case <-c.Done():
			default:
				t.Fatalf("client must close when min envelope (%d) > limit (%d)", len(baseLine), limit)
			}
			return
		}
		if sendErr != nil {
			t.Fatalf("sendErrorBounded(limit=%d, base=%d) failed: %v", limit, len(baseLine), sendErr)
		}
		line := <-tr.in
		if len(line) > limit {
			t.Fatalf("frame len = %d > limit %d", len(line), limit)
		}
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatalf("invalid JSON error frame: %v", err)
		}
		if resp.Error == nil || resp.Error.Code != CodeInternalError || !utf8.ValidString(resp.Error.Message) {
			t.Fatalf("invalid error payload: %+v", resp.Error)
		}
	})
}

func TestSendErrorBoundedWithJSONEscapingAndInteriorInvalidUTF8(t *testing.T) {
	tr := newScriptedTransport()
	c := NewClient(tr, WithMaxFrameBytes(140))

	// Message contains interior invalid UTF-8 and heavy JSON-escaping characters (<>&"\).
	msg := "bad\xff" + strings.Repeat(`<>&"\`, 40)
	if err := c.sendErrorBounded(StringID("id1"), CodeInternalError, msg); err != nil {
		t.Fatalf("sendErrorBounded: %v", err)
	}
	line := <-tr.in
	if len(line) > 140 {
		t.Fatalf("frame len = %d, want <= 140", len(line))
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		t.Fatalf("unmarshal bounded error: %v", err)
	}
	if resp.Error == nil || !utf8.ValidString(resp.Error.Message) {
		t.Fatalf("invalid bounded error response: %+v", resp.Error)
	}
	if !strings.HasPrefix(resp.Error.Message, "bad\uFFFD") || !strings.HasSuffix(resp.Error.Message, "...") {
		t.Fatalf("message = %q, want prefix bad\\uFFFD and suffix ...", resp.Error.Message)
	}
}
