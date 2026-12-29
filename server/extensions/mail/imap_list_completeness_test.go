package mail

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"pgregory.net/rapid"
)

func TestMissingFetchUIDCountBoundaries(t *testing.T) {
	uids := []imap.UID{3, 2, 1}
	done := map[imap.UID]struct{}{3: {}, 1: {}}
	for _, tc := range []struct {
		name string
		end  int
		want int
	}{
		{"negative end", -1, 0},
		{"zero end", 0, 0},
		{"partial end", 2, 1},
		{"full end", 3, 1},
		{"past end", 10, 1},
	} {
		if got := missingFetchUIDCount(uids, done, tc.end); got != tc.want {
			t.Fatalf("%s: missingFetchUIDCount = %d, want %d", tc.name, got, tc.want)
		}
	}
	if got := missingFetchUIDCount(nil, done, 5); got != 0 {
		t.Fatalf("empty uids = %d, want 0", got)
	}
}

func TestMissingFetchUIDCountRapidModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 16).Draw(rt, "n")
		uids := make([]imap.UID, n)
		done := make(map[imap.UID]struct{})
		for i := range uids {
			uids[i] = imap.UID(rapid.IntRange(1, 12).Draw(rt, fmt.Sprintf("uid_%d", i)))
			if rapid.Bool().Draw(rt, fmt.Sprintf("done_%d", i)) {
				done[uids[i]] = struct{}{}
			}
		}
		end := rapid.IntRange(-2, n+2).Draw(rt, "end")
		want := 0
		clamped := end
		if clamped < 0 {
			clamped = 0
		}
		if clamped > len(uids) {
			clamped = len(uids)
		}
		for _, u := range uids[:clamped] {
			if _, ok := done[u]; !ok {
				want++
			}
		}
		if got := missingFetchUIDCount(uids, done, end); got != want {
			rt.Fatalf("missingFetchUIDCount(end=%d) = %d, want %d", end, got, want)
		}
	})
}

func TestIMAPListMissingUIDReturnsExplicitError(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	account := &MailAccount{
		ID: "missing", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.com", IMAPPort: 143, IMAPSecurity: "none",
	}
	done := make(chan struct{})
	var once sync.Once
	dial := func(context.Context, string) (net.Conn, error) {
		client, peer := net.Pipe()
		go func() {
			defer once.Do(func() { close(done) })
			defer peer.Close()
			fmt.Fprint(peer, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
			sc := bufio.NewScanner(peer)
			for sc.Scan() {
				fields := strings.Fields(sc.Text())
				if len(fields) < 2 {
					continue
				}
				switch fields[1] {
				case "CAPABILITY":
					fmt.Fprint(peer, "* CAPABILITY IMAP4rev1\r\n")
				case "LOGIN":
				case "EXAMINE", "SELECT":
					fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 9] ok\r\n")
				case "UID":
					switch fields[2] {
					case "SEARCH":
						fmt.Fprint(peer, "* SEARCH 1 2\r\n")
					case "FETCH":
						fmt.Fprint(peer, "* 2 FETCH (UID 2 ENVELOPE (\"Mon, 02 Jan 2006 15:04:05 -0700\" \"Two\" ((\"A\" NIL \"a\" \"example.com\")) NIL NIL ((\"B\" NIL \"b\" \"example.com\")) NIL NIL NIL \"<m2@example.com>\") BODY[TEXT]<0> {2}\r\nhi)\r\n")
					}
				}
				if _, err := fmt.Fprintf(peer, "%s OK done\r\n", fields[0]); err != nil {
					return
				}
			}
		}()
		return client, nil
	}
	host := newReaderHost(t, account)
	host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
		return DialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil)
	}
	s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
	t.Cleanup(func() {
		if host.cached.client != nil {
			host.cached.client.Close()
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("fake IMAP server did not exit")
		}
	})

	res, err := s.ListMessages(ctx, ListOptions{AccountID: account.ID, Mailbox: "INBOX", Limit: 2})
	if err == nil {
		t.Fatalf("ListMessages = %+v, want missing UID error", res)
	}
	var missing *MissingFetchUIDError
	if !errors.As(err, &missing) || missing.Missing != 1 {
		t.Fatalf("ListMessages err = %v, want MissingFetchUIDError with 1 missing", err)
	}
	if !errors.Is(err, ErrMissingFetchUID) {
		t.Fatalf("ListMessages err = %v, want ErrMissingFetchUID", err)
	}
}
