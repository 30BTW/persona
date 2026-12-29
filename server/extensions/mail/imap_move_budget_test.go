package mail

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	"pgregory.net/rapid"
)

type fakeMoveServer struct {
	account *MailAccount
	host    *readerHost
	imap    *IMAP
	moves   *Moves
	dials   atomic.Int32

	mu       sync.Mutex
	peers    []net.Conn
	commands []string
	wg       sync.WaitGroup
}

func newFakeMoveServer(t *testing.T, budget int64, beforeChunk func(int, *imapclient.Client), handle func(conn int32, peer net.Conn, line string, fields []string) string) *fakeMoveServer {
	t.Helper()
	account := &MailAccount{
		ID: "move-budget", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.com", IMAPPort: 143, IMAPSecurity: "none",
	}
	srv := &fakeMoveServer{account: account}
	dial := func(context.Context, string) (net.Conn, error) {
		client, peer := net.Pipe()
		conn := srv.dials.Add(1)
		srv.mu.Lock()
		srv.peers = append(srv.peers, peer)
		srv.mu.Unlock()
		srv.wg.Add(1)
		go func() {
			defer srv.wg.Done()
			defer peer.Close()
			fmt.Fprint(peer, "* OK [CAPABILITY IMAP4rev1 UIDPLUS MOVE] ready\r\n")
			sc := bufio.NewScanner(peer)
			for sc.Scan() {
				line := sc.Text()
				srv.mu.Lock()
				srv.commands = append(srv.commands, line)
				srv.mu.Unlock()
				fields := strings.Fields(line)
				if len(fields) < 2 {
					continue
				}
				status := "OK done"
				switch fields[1] {
				case "CAPABILITY":
					if out := handle(conn, peer, line, fields); out != "" {
						fmt.Fprint(peer, out)
					} else {
						fmt.Fprint(peer, "* CAPABILITY IMAP4rev1 UIDPLUS MOVE\r\n")
					}
				case "LOGIN":
				case "LIST":
					if out := handle(conn, peer, line, fields); out != "" {
						fmt.Fprint(peer, out)
					} else {
						fmt.Fprint(peer, "* LIST (\\HasNoChildren) \"/\" \"INBOX\"\r\n* LIST (\\Archive) \"/\" \"Archive\"\r\n")
					}
				case "SELECT", "EXAMINE":
					fmt.Fprint(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] ok\r\n")
				case "NOOP":
					if out := handle(conn, peer, line, fields); out != "" {
						fmt.Fprint(peer, out)
					}
				case "UID":
					if out := handle(conn, peer, line, fields); out != "" {
						fmt.Fprint(peer, out)
					}
				default:
					status = "BAD unexpected command"
				}
				if _, err := fmt.Fprintf(peer, "%s %s\r\n", fields[0], status); err != nil {
					return
				}
			}
		}()
		return client, nil
	}
	host := newReaderHost(t, account)
	host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
		return DialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil, WithReadBudget(budget))
	}
	srv.host = host
	srv.imap = NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
	srv.moves = srv.imap.Moves(func(key string, _ map[string]any) string { return key }, beforeChunk)
	t.Cleanup(func() {
		closeFixture(t, host.cached.client, func() {
			srv.mu.Lock()
			for _, peer := range srv.peers {
				peer.Close()
			}
			srv.mu.Unlock()
		}, &srv.wg, "fake IMAP server", 5*time.Second)
	})
	return srv
}

func (s *fakeMoveServer) commandLines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

func (s *fakeMoveServer) moveRequest() BatchMoveRequest {
	return s.moveRequestUIDs(1)
}

func (s *fakeMoveServer) moveRequestUIDs(uids ...uint32) BatchMoveRequest {
	return BatchMoveRequest{
		MoveRequest: MoveRequest{Mailbox: "INBOX", UIDValidity: 7, To: string(RoleArchive)},
		UIDs:        uids,
	}
}

func assertNoMoveWrites(t *testing.T, commands []string) {
	t.Helper()
	for _, line := range commands {
		for _, verb := range []string{"UID MOVE", "UID COPY", "UID STORE", "UID EXPUNGE", "EXPUNGE"} {
			if strings.Contains(strings.ToUpper(line), verb) {
				t.Fatalf("budget failure still issued write command %q in %v", verb, commands)
			}
		}
	}
}

func TestResponseBudgetFailureClassificationRapidModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 4).Draw(rt, "kind")
		depth := rapid.IntRange(0, 3).Draw(rt, "depth")
		var base error
		want := false
		switch kind {
		case 0:
			base = &ResponseTooLargeError{}
			want = true
		case 1:
			base = fmt.Errorf("wrapped: %w", ErrResponseTooLarge)
			want = true
		case 2:
			base = errors.New(responseBudgetMarker + ": simulated")
			want = true
		case 3:
			base = errors.New("mail: server unreachable")
		default:
			base = errors.New("mail: tagged NO")
		}
		err := base
		for i := range depth {
			err = fmt.Errorf("layer %d: %w", i, err)
		}
		if got := isResponseBudgetFailure(err); got != want {
			rt.Fatalf("isResponseBudgetFailure(%v) = %v, want %v", err, got, want)
		}
		normalized := normalizeResponseBudgetError(err)
		var tooLarge *ResponseTooLargeError
		if errors.As(normalized, &tooLarge) != want {
			rt.Fatalf("normalizeResponseBudgetError(%v) = %v, want ResponseTooLargeError=%v", err, normalized, want)
		}
		if want && IsConnError(err) {
			rt.Fatalf("IsConnError(%v) = true, budget failures must not be connection retries", err)
		}
	})
}

func TestBatchMoveCapabilityProbeBudgetErrorNotRetriedOrMasked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	hugeCaps := "* CAPABILITY " + strings.Repeat("Z", 2048) + "\r\n"
	srv := newFakeMoveServer(t, 300, nil, func(conn int32, _ net.Conn, line string, fields []string) string {
		if conn == 1 && len(fields) >= 2 && fields[1] == "CAPABILITY" {
			return hugeCaps
		}
		return ""
	})

	_, err := srv.moves.MoveMessages(ctx, srv.account.ID.String(), srv.moveRequest())
	var tooLarge *ResponseTooLargeError
	var unreachable *UnreachableError
	if !errors.As(err, &tooLarge) || !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("MoveMessages err = %v, want ResponseTooLargeError", err)
	}
	if errors.As(err, &unreachable) {
		t.Fatalf("MoveMessages err = %v, must not be UnreachableError", err)
	}
	if srv.dials.Load() != 1 {
		t.Fatalf("dials = %d, want 1 (capability budget error must not retry)", srv.dials.Load())
	}
	if srv.host.cached.client != nil {
		t.Fatal("capability budget-failed connection remained cached")
	}
	assertNoMoveWrites(t, srv.commandLines())
}

func TestBatchMoveReconnectCapabilityProbeBudgetErrorNotMasked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	hugeCaps := "* CAPABILITY " + strings.Repeat("Z", 2048) + "\r\n"
	var closed atomic.Bool
	srv := newFakeMoveServer(t, 300, func(chunk int, c *imapclient.Client) {
		if chunk == 0 && closed.CompareAndSwap(false, true) {
			closeClientBounded(t, c, 2*time.Second)
		}
	}, func(conn int32, _ net.Conn, line string, fields []string) string {
		if conn == 2 && len(fields) >= 2 && fields[1] == "CAPABILITY" {
			return hugeCaps
		}
		if len(fields) >= 3 && fields[1] == "UID" && fields[2] == "FETCH" {
			return "* 1 FETCH (UID 1)\r\n"
		}
		return ""
	})

	_, err := srv.moves.MoveMessages(ctx, srv.account.ID.String(), srv.moveRequest())
	var tooLarge *ResponseTooLargeError
	var unreachable *UnreachableError
	if !errors.As(err, &tooLarge) || !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("MoveMessages err = %v, want ResponseTooLargeError", err)
	}
	if errors.As(err, &unreachable) {
		t.Fatalf("MoveMessages err = %v, must not be UnreachableError", err)
	}
	if srv.dials.Load() != 2 {
		t.Fatalf("dials = %d, want 2 (initial connection plus one reconnect)", srv.dials.Load())
	}
	if srv.host.cached.client != nil {
		t.Fatal("capability budget-failed reconnected connection remained cached")
	}
	assertNoMoveWrites(t, srv.commandLines())
}

func TestBatchMoveSecondChunkReconnectBudgetErrorKeepsCompletedReceipts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	hugeList := fmt.Sprintf("* LIST (\\HasNoChildren) \"/\" %q\r\n", strings.Repeat("z", 8192))
	var closed atomic.Bool
	srv := newFakeMoveServer(t, 4096, func(chunk int, c *imapclient.Client) {
		if chunk == 1 && closed.CompareAndSwap(false, true) {
			closeClientBounded(t, c, 2*time.Second)
		}
	}, func(conn int32, _ net.Conn, line string, fields []string) string {
		if conn == 2 && len(fields) >= 2 && fields[1] == "LIST" {
			return hugeList
		}
		if conn == 1 && len(fields) >= 3 && fields[1] == "UID" && fields[2] == "FETCH" {
			var out strings.Builder
			for uid := 1; uid <= 60; uid++ {
				fmt.Fprintf(&out, "* %d FETCH (UID %d)\r\n", uid, uid)
			}
			return out.String()
		}
		return ""
	})
	uids := make([]uint32, 60)
	for i := range uids {
		uids[i] = uint32(i + 1)
	}
	res, err := srv.moves.MoveMessages(ctx, srv.account.ID.String(), srv.moveRequestUIDs(uids...))
	if err != nil {
		t.Fatalf("MoveMessages: %v", err)
	}
	if res.Moved != 50 || res.Skipped != 10 || len(res.Results) != 60 {
		t.Fatalf("result moved=%d skipped=%d len=%d, want 50/10/60", res.Moved, res.Skipped, len(res.Results))
	}
	for i := 0; i < 50; i++ {
		if res.Results[i].UID != uids[i] || res.Results[i].Status != BatchMoveMoved {
			t.Fatalf("result[%d] = %+v, want moved UID %d", i, res.Results[i], uids[i])
		}
	}
	for i := 50; i < 60; i++ {
		item := res.Results[i]
		if item.UID != uids[i] || item.Status != BatchMoveSkipped || item.Code != "mail_response_too_large" || item.Message != "mail-errors.response_too_large" {
			t.Fatalf("result[%d] = %+v, want skipped UID %d with mail_response_too_large", i, item, uids[i])
		}
	}
	if srv.dials.Load() != 2 {
		t.Fatalf("dials = %d, want 2", srv.dials.Load())
	}
	if srv.host.cached.client != nil {
		t.Fatal("budget-failed reconnected connection remained cached")
	}
}

func TestBatchMoveChunkBudgetErrorKeepsInFlightAndMarksUnsent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	huge := fmt.Sprintf("* 1 FETCH (UID 1 ENVELOPE (\"Mon, 02 Jan 2006 15:04:05 -0700\" %q NIL NIL NIL NIL NIL NIL NIL NIL NIL))\r\n", strings.Repeat("z", 8192))
	srv := newFakeMoveServer(t, 4096, nil, func(conn int32, _ net.Conn, line string, fields []string) string {
		if len(fields) >= 3 && fields[1] == "UID" && fields[2] == "FETCH" {
			var out strings.Builder
			for uid := 1; uid <= 60; uid++ {
				fmt.Fprintf(&out, "* %d FETCH (UID %d)\r\n", uid, uid)
			}
			return out.String()
		}
		if len(fields) >= 3 && fields[1] == "UID" && fields[2] == "MOVE" {
			return huge
		}
		return ""
	})
	uids := make([]uint32, 60)
	for i := range uids {
		uids[i] = uint32(i + 1)
	}
	res, err := srv.moves.MoveMessages(ctx, srv.account.ID.String(), srv.moveRequestUIDs(uids...))
	if err != nil {
		t.Fatalf("MoveMessages: %v", err)
	}
	if res.Unknown != 50 || res.Skipped != 10 || len(res.Results) != 60 {
		t.Fatalf("result unknown=%d skipped=%d len=%d, want 50/10/60", res.Unknown, res.Skipped, len(res.Results))
	}
	for i := 0; i < 50; i++ {
		item := res.Results[i]
		if item.UID != uids[i] || item.Status != BatchMoveUnknown || item.Code != "mail_move_unknown" {
			t.Fatalf("in-flight result[%d] = %+v, want unknown UID %d", i, item, uids[i])
		}
	}
	for i := 50; i < 60; i++ {
		item := res.Results[i]
		if item.UID != uids[i] || item.Status != BatchMoveSkipped || item.Code != "mail_response_too_large" || item.Message != "mail-errors.response_too_large" {
			t.Fatalf("unsent result[%d] = %+v, want skipped UID %d with mail_response_too_large", i, item, uids[i])
		}
	}
	if srv.dials.Load() != 1 || srv.host.cached.client != nil {
		t.Fatalf("dials=%d cached=%v, want 1 and discarded", srv.dials.Load(), srv.host.cached.client != nil)
	}
}

func TestBatchMovePreWriteBudgetCloseReasonMarksRemaining(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	huge := fmt.Sprintf("* 1 FETCH (UID 1 ENVELOPE (\"Mon, 02 Jan 2006 15:04:05 -0700\" %q NIL NIL NIL NIL NIL NIL NIL NIL NIL))\r\n", strings.Repeat("z", 8192))
	var closed atomic.Bool
	srv := newFakeMoveServer(t, 4096, func(chunk int, c *imapclient.Client) {
		if chunk == 1 && closed.CompareAndSwap(false, true) {
			_ = c.Noop().Wait()
		}
	}, func(conn int32, _ net.Conn, line string, fields []string) string {
		if len(fields) >= 2 && fields[1] == "NOOP" {
			return huge
		}
		if len(fields) >= 3 && fields[1] == "UID" && fields[2] == "FETCH" {
			var out strings.Builder
			for uid := 1; uid <= 60; uid++ {
				fmt.Fprintf(&out, "* %d FETCH (UID %d)\r\n", uid, uid)
			}
			return out.String()
		}
		return ""
	})
	uids := make([]uint32, 60)
	for i := range uids {
		uids[i] = uint32(i + 1)
	}
	res, err := srv.moves.MoveMessages(ctx, srv.account.ID.String(), srv.moveRequestUIDs(uids...))
	if err != nil {
		t.Fatalf("MoveMessages: %v", err)
	}
	if res.Moved != 50 || res.Skipped != 10 || len(res.Results) != 60 {
		t.Fatalf("result moved=%d skipped=%d len=%d, want 50/10/60", res.Moved, res.Skipped, len(res.Results))
	}
	for i := 0; i < 50; i++ {
		if res.Results[i].UID != uids[i] || res.Results[i].Status != BatchMoveMoved {
			t.Fatalf("completed result[%d] = %+v, want moved UID %d", i, res.Results[i], uids[i])
		}
	}
	for i := 50; i < 60; i++ {
		item := res.Results[i]
		if item.UID != uids[i] || item.Status != BatchMoveSkipped || item.Code != "mail_response_too_large" || item.Message != "mail-errors.response_too_large" {
			t.Fatalf("unsent result[%d] = %+v, want skipped UID %d with mail_response_too_large", i, item, uids[i])
		}
	}
	if srv.dials.Load() != 1 || srv.host.cached.client != nil {
		t.Fatalf("dials=%d cached=%v, want 1 and discarded", srv.dials.Load(), srv.host.cached.client != nil)
	}
}

func TestBatchMovePrecheckBudgetErrorNotRetriedOrMasked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	huge := fmt.Sprintf("* 1 FETCH (UID 1 ENVELOPE (\"Mon, 02 Jan 2006 15:04:05 -0700\" %q NIL NIL NIL NIL NIL NIL NIL NIL NIL))\r\n", strings.Repeat("z", 2048))
	srv := newFakeMoveServer(t, 300, nil, func(conn int32, _ net.Conn, line string, fields []string) string {
		if len(fields) >= 3 && fields[1] == "UID" && fields[2] == "FETCH" {
			return huge
		}
		return ""
	})

	_, err := srv.moves.MoveMessages(ctx, srv.account.ID.String(), srv.moveRequest())
	var tooLarge *ResponseTooLargeError
	var unreachable *UnreachableError
	if !errors.As(err, &tooLarge) || !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("MoveMessages err = %v, want ResponseTooLargeError", err)
	}
	if errors.As(err, &unreachable) {
		t.Fatalf("MoveMessages err = %v, must not be UnreachableError", err)
	}
	if srv.dials.Load() != 1 {
		t.Fatalf("dials = %d, want 1 (budget error must not retry)", srv.dials.Load())
	}
	if srv.host.cached.client != nil {
		t.Fatal("budget-failed connection remained cached")
	}
	assertNoMoveWrites(t, srv.commandLines())
}

func TestBatchMoveReconnectPrecheckBudgetErrorNotMasked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	hugeList := fmt.Sprintf("* LIST (\\HasNoChildren) \"/\" %q\r\n", strings.Repeat("z", 2048))
	var closed atomic.Bool
	srv := newFakeMoveServer(t, 300, func(chunk int, c *imapclient.Client) {
		if chunk == 0 && closed.CompareAndSwap(false, true) {
			closeClientBounded(t, c, 2*time.Second)
		}
	}, func(conn int32, _ net.Conn, line string, fields []string) string {
		if conn == 2 && len(fields) >= 2 && fields[1] == "LIST" {
			return hugeList
		}
		if len(fields) >= 3 && fields[1] == "UID" && fields[2] == "FETCH" {
			return "* 1 FETCH (UID 1)\r\n"
		}
		return ""
	})

	_, err := srv.moves.MoveMessages(ctx, srv.account.ID.String(), srv.moveRequest())
	var tooLarge *ResponseTooLargeError
	var unreachable *UnreachableError
	if !errors.As(err, &tooLarge) || !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("MoveMessages err = %v, want ResponseTooLargeError", err)
	}
	if errors.As(err, &unreachable) {
		t.Fatalf("MoveMessages err = %v, must not be UnreachableError", err)
	}
	if srv.dials.Load() != 2 {
		t.Fatalf("dials = %d, want 2 (initial connection plus one reconnect)", srv.dials.Load())
	}
	if srv.host.cached.client != nil {
		t.Fatal("budget-failed reconnected connection remained cached")
	}
	assertNoMoveWrites(t, srv.commandLines())
}
