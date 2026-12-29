package mail

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"pgregory.net/rapid"
)

func listRow(uid int) string {
	return fmt.Sprintf(`* %d FETCH (UID %d ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" "Subject %d" (("A" NIL "a" "example.com")) NIL NIL (("B" NIL "b" "example.com")) NIL NIL NIL "<m%d@example.com>") BODY[TEXT]<0> {2}`+"\r\nhi)\r\n", uid, uid, uid, uid)
}

type fakeListServer struct {
	account  *MailAccount
	host     *readerHost
	imap     *IMAP
	dials    atomic.Int32
	searches atomic.Int32
	fetches  atomic.Int32

	mu       sync.Mutex
	peers    []net.Conn
	commands []string
	wg       sync.WaitGroup
}

func newFakeListServer(t *testing.T, budget int64, search func(n int32, line string) (untagged, status string), fetch func(n int32, line string) string) *fakeListServer {
	t.Helper()
	account := &MailAccount{
		ID: "list-expunge", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.com", IMAPPort: 143, IMAPSecurity: "none",
	}
	srv := &fakeListServer{account: account}
	dial := func(context.Context, string) (net.Conn, error) {
		client, peer := net.Pipe()
		srv.dials.Add(1)
		srv.mu.Lock()
		srv.peers = append(srv.peers, peer)
		srv.mu.Unlock()
		srv.wg.Add(1)
		go func() {
			defer srv.wg.Done()
			defer peer.Close()
			fmt.Fprint(peer, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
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
					fmt.Fprint(peer, "* CAPABILITY IMAP4rev1\r\n")
				case "LOGIN":
				case "EXAMINE", "SELECT":
					fmt.Fprint(peer, "* 3 EXISTS\r\n* OK [UIDVALIDITY 9] ok\r\n")
				case "UID":
					if len(fields) < 3 {
						status = "BAD missing uid command"
						break
					}
					switch fields[2] {
					case "SEARCH":
						untagged, s := search(srv.searches.Add(1), line)
						if untagged != "" {
							fmt.Fprint(peer, untagged)
						}
						if s != "" {
							status = s
						}
					case "FETCH":
						if row := fetch(srv.fetches.Add(1), line); row != "" {
							fmt.Fprint(peer, row)
						}
					default:
						status = "BAD unexpected UID command"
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

func (s *fakeListServer) commandLines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

func TestListMissingUIDDecisionRapidModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 12).Draw(rt, "n")
		uids := make([]imap.UID, n)
		done := make(map[imap.UID]struct{})
		for i := range uids {
			uids[i] = imap.UID(rapid.IntRange(1, 8).Draw(rt, fmt.Sprintf("uid_%d", i)))
			if rapid.Bool().Draw(rt, fmt.Sprintf("done_%d", i)) {
				done[uids[i]] = struct{}{}
			}
		}
		end := rapid.IntRange(-2, n+2).Draw(rt, "end")
		missing := missingFetchUIDs(uids, done, end)
		clamped := min(max(end, 0), len(uids))
		var want []imap.UID
		for _, u := range uids[:clamped] {
			if _, ok := done[u]; !ok {
				want = append(want, u)
			}
		}
		if !slices.Equal(missing, want) {
			rt.Fatalf("missingFetchUIDs(end=%d) = %v, want %v", end, missing, want)
		}
		if got := missingFetchUIDCount(uids, done, end); got != len(want) {
			rt.Fatalf("missingFetchUIDCount(end=%d) = %d, want %d", end, got, len(want))
		}
		presentSet := make(map[imap.UID]struct{})
		for i, u := range want {
			if rapid.Bool().Draw(rt, fmt.Sprintf("present_%d", i)) {
				presentSet[u] = struct{}{}
			}
		}
		found := make([]imap.UID, 0, len(presentSet)+1)
		for u := range presentSet {
			found = append(found, u)
		}
		unrelated := rapid.Bool().Draw(rt, "unrelated")
		if unrelated {
			found = append(found, 99)
		}
		var set imap.UIDSet
		set.AddNum(found...)
		gotPresent, valid := uidSetSubsetCount(set, want)
		if unrelated {
			if valid {
				rt.Fatalf("uidSetSubsetCount accepted unrelated UID in %v for requested %v", set, want)
			}
		} else if !valid || gotPresent != len(presentSet) {
			rt.Fatalf("uidSetSubsetCount = %d, %v, want %d, true", gotPresent, valid, len(presentSet))
		}
		recheckFailed := rapid.Bool().Draw(rt, "recheck_failed")
		reported := recheckFailed || !valid || gotPresent > 0
		if reported != (recheckFailed || unrelated || len(presentSet) > 0) {
			rt.Fatalf("recheck decision mismatch: failed=%v present=%d unrelated=%v valid=%v", recheckFailed, gotPresent, unrelated, valid)
		}
	})
}

func TestNewestUIDsFromSetRapidModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 16).Draw(rt, "n")
		seen := make(map[imap.UID]struct{})
		var uids []imap.UID
		for i := range n {
			u := imap.UID(rapid.IntRange(1, 24).Draw(rt, fmt.Sprintf("uid_%d", i)))
			if _, ok := seen[u]; ok {
				continue
			}
			seen[u] = struct{}{}
			uids = append(uids, u)
		}
		slices.Sort(uids)
		var set imap.UIDSet
		set.AddNum(uids...)
		limit := rapid.IntRange(0, 20).Draw(rt, "limit")
		got, more, ok := newestUIDsFromSet(set, limit, 0)
		if !ok {
			rt.Fatalf("newestUIDsFromSet rejected valid set %v", set)
		}
		wantMore := len(uids) > limit
		wantStart := max(0, len(uids)-limit)
		var want []imap.UID
		if limit > 0 {
			want = uids[wantStart:]
		}
		if !slices.Equal(got, want) || more != wantMore {
			rt.Fatalf("newestUIDsFromSet(limit=%d) = %v, %v; want %v, %v", limit, got, more, want, wantMore)
		}
	})
}

func TestSearchUIDsReturnsBoundedNewestUIDsForCompressedRange(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := &MailAccount{
		ID: "range-search", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.com", IMAPPort: 143, IMAPSecurity: "none",
	}
	run := func(t *testing.T, rangeText string, want int, expected []imap.UID) {
		t.Helper()
		client, peer := net.Pipe()
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer peer.Close()
			fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1 ESEARCH] ready\r\n")
			sc := bufio.NewScanner(peer)
			for sc.Scan() {
				line := sc.Text()
				tag, rest, _ := strings.Cut(line, " ")
				if strings.HasPrefix(rest, "UID SEARCH") {
					fmt.Fprintf(peer, "* ESEARCH (TAG %q) UID ALL %s\r\n%s OK done\r\n", tag, rangeText, tag)
				} else {
					fmt.Fprintf(peer, "%s OK done\r\n", tag)
				}
			}
		}()
		c := imapclient.New(client, nil)
		if err := c.WaitGreeting(); err != nil {
			t.Fatalf("WaitGreeting: %v", err)
		}
		t.Cleanup(func() {
			closeFixture(t, c, func() { peer.Close() }, &wg, "fake IMAP server", 5*time.Second)
		})
		s := NewIMAP(newReaderHost(t, a), IMAPLimits{})
		got, err := s.searchUIDs(ctx, c, a, "INBOX", 0, "", want, time.Now())
		if err != nil {
			t.Fatalf("searchUIDs: %v", err)
		}
		if !slices.Equal(got.uids, expected) {
			t.Fatalf("searchUIDs uids = %v, want %v", got.uids, expected)
		}
	}
	t.Run("bounded range", func(t *testing.T) {
		run(t, "1:200000", 6, []imap.UID{199995, 199996, 199997, 199998, 199999, 200000})
	})
	t.Run("max uint32 range", func(t *testing.T) {
		run(t, "1:4294967295", 3, []imap.UID{4294967293, 4294967294, 4294967295})
	})
}

func TestIMAPListPreReadSearchAfterOKDoesNotAdvance(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	account := &MailAccount{
		ID: "list-pre-read", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.com", IMAPPort: 143, IMAPSecurity: "none",
	}
	var mu sync.Mutex
	var peers []net.Conn
	var wg sync.WaitGroup
	var dials, searches, fetches atomic.Int32
	dial := func(context.Context, string) (net.Conn, error) {
		client, peer := net.Pipe()
		dials.Add(1)
		mu.Lock()
		peers = append(peers, peer)
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer peer.Close()
			fmt.Fprint(peer, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
			sc := bufio.NewScanner(peer)
			for sc.Scan() {
				fields := strings.Fields(sc.Text())
				if len(fields) < 2 {
					continue
				}
				preRead := false
				switch fields[1] {
				case "CAPABILITY":
					fmt.Fprint(peer, "* CAPABILITY IMAP4rev1\r\n")
				case "LOGIN":
				case "EXAMINE", "SELECT":
					fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 9] ok\r\n")
				case "UID":
					switch fields[2] {
					case "SEARCH":
						if searches.Add(1) == 1 {
							fmt.Fprint(peer, "* SEARCH 1 2\r\n")
						} else {
							fmt.Fprintf(peer, "%s OK done\r\n* SEARCH\r\n", fields[0])
							preRead = true
						}
					case "FETCH":
						fetches.Add(1)
						fmt.Fprint(peer, listRow(2))
					}
				}
				if preRead {
					continue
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
		closeFixture(t, host.cached.client, func() {
			mu.Lock()
			for _, peer := range peers {
				peer.Close()
			}
			mu.Unlock()
		}, &wg, "fake IMAP server", 5*time.Second)
	})
	res, err := s.ListMessages(ctx, ListOptions{AccountID: account.ID, Mailbox: "INBOX", Limit: 2})
	var missing *MissingFetchUIDError
	if !errors.As(err, &missing) || missing.Missing != 1 {
		t.Fatalf("ListMessages = %+v, %v; want MissingFetchUIDError with 1 missing", res, err)
	}
	if res != nil {
		t.Fatalf("ListMessages returned page %+v despite pre-read SEARCH reply", res)
	}
	if dials.Load() != 1 || searches.Load() != 2 || fetches.Load() != 1 {
		t.Fatalf("dials=%d searches=%d fetches=%d, want 1/2/1", dials.Load(), searches.Load(), fetches.Load())
	}
}

func TestIMAPListRecheckRejectsHugeCompressedRange(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	srv := newFakeListServer(t, 0, func(n int32, line string) (string, string) {
		if n == 1 {
			return "* SEARCH 1 2\r\n", ""
		}
		tag, _, _ := strings.Cut(line, " ")
		return fmt.Sprintf("* ESEARCH (TAG %q) UID ALL 1:4294967295\r\n", tag), ""
	}, func(n int32, _ string) string {
		if n == 1 {
			return listRow(2)
		}
		return ""
	})
	_, err := srv.imap.ListMessages(ctx, ListOptions{AccountID: srv.account.ID, Mailbox: "INBOX", Limit: 2})
	var missing *MissingFetchUIDError
	if !errors.As(err, &missing) || missing.Missing != 1 {
		t.Fatalf("ListMessages err = %v, want MissingFetchUIDError with 1 missing", err)
	}
	if srv.dials.Load() != 1 || srv.searches.Load() != 2 {
		t.Fatalf("dials=%d searches=%d, want 1/2", srv.dials.Load(), srv.searches.Load())
	}
}

func TestIMAPListConcurrentExpungeIgnoredAndCursorAdvances(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	srv := newFakeListServer(t, 0, func(n int32, line string) (string, string) {
		switch n {
		case 1:
			return "* SEARCH 1 2 3\r\n", ""
		case 2:
			return "* SEARCH\r\n", ""
		case 3:
			return "* SEARCH 1\r\n", ""
		default:
			return "", "BAD unexpected search"
		}
	}, func(n int32, _ string) string {
		switch n {
		case 1:
			// Page 1 requested UIDs 2 and 3; UID 3 was expunged after SEARCH.
			return listRow(2)
		case 2:
			return listRow(1)
		default:
			return ""
		}
	})

	res, err := srv.imap.ListMessages(ctx, ListOptions{AccountID: srv.account.ID, Mailbox: "INBOX", Limit: 2})
	if err != nil {
		t.Fatalf("ListMessages page 1: %v", err)
	}
	if len(res.Messages) != 1 || res.Messages[0].UID != 2 {
		t.Fatalf("page 1 messages = %+v, want only UID 2", res.Messages)
	}
	if !res.HasMore || res.NextBeforeUID != 2 {
		t.Fatalf("page 1 cursor = hasMore=%v next=%d, want true and 2", res.HasMore, res.NextBeforeUID)
	}
	if srv.dials.Load() != 1 || srv.searches.Load() != 2 || srv.fetches.Load() != 1 {
		t.Fatalf("dials=%d searches=%d fetches=%d, want 1/2/1", srv.dials.Load(), srv.searches.Load(), srv.fetches.Load())
	}
	var recheck string
	for _, line := range srv.commandLines() {
		if strings.Contains(line, "UID SEARCH") && strings.Contains(line, "3") {
			recheck = line
		}
	}
	if recheck == "" {
		t.Fatalf("missing UID 3 was not rechecked with UID SEARCH on the same connection: %v", srv.commandLines())
	}

	page2, err := srv.imap.ListMessages(ctx, ListOptions{AccountID: srv.account.ID, Mailbox: "INBOX", Limit: 2, BeforeUID: res.NextBeforeUID})
	if err != nil {
		t.Fatalf("ListMessages page 2: %v", err)
	}
	if len(page2.Messages) != 1 || page2.Messages[0].UID != 1 || page2.HasMore || page2.NextBeforeUID != 0 {
		t.Fatalf("page 2 = %+v, want only UID 1 with no further pages", page2)
	}
	if srv.dials.Load() != 1 || srv.searches.Load() != 3 || srv.fetches.Load() != 2 {
		t.Fatalf("after page 2 dials=%d searches=%d fetches=%d, want 1/3/2", srv.dials.Load(), srv.searches.Load(), srv.fetches.Load())
	}
}

func TestIMAPListMissingUIDRecheckOutcomes(t *testing.T) {
	hugeRecheck := "* SEARCH " + strings.Repeat("999999 ", 200) + "\r\n"
	tests := []struct {
		name          string
		initial       string
		fetchRows     []string
		recheck       string
		recheckStatus string
		budget        int64
		wantMissing   int
		wantUID       uint32
		wantDiscard   bool
	}{
		{
			name:        "expunged uid ignored",
			initial:     "* SEARCH 1 2\r\n",
			fetchRows:   []string{listRow(2)},
			recheck:     "* SEARCH\r\n",
			wantUID:     2,
			wantMissing: 0,
		},
		{
			name:        "unrelated recheck uid fails closed",
			initial:     "* SEARCH 1 2\r\n",
			fetchRows:   []string{listRow(2)},
			recheck:     "* SEARCH 99\r\n",
			wantMissing: 1,
		},
		{
			name:        "unrequested compressed range fails closed",
			initial:     "* SEARCH 1 2\r\n",
			fetchRows:   []string{listRow(2)},
			recheck:     "* ESEARCH (TAG \"{TAG}\") UID ALL 1000:200000\r\n",
			wantMissing: 1,
		},
		{
			name:        "eseach wrong tag fails closed",
			initial:     "* SEARCH 1 2\r\n",
			fetchRows:   []string{listRow(2)},
			recheck:     "* ESEARCH (TAG \"WRONG\") UID ALL 1:2\r\n",
			wantMissing: 1,
		},
		{
			name:        "eseach count zero accepted as empty",
			initial:     "* SEARCH 1 2\r\n",
			fetchRows:   []string{listRow(2)},
			recheck:     "* ESEARCH (TAG \"{TAG}\") UID COUNT 0\r\n",
			wantUID:     2,
			wantMissing: 0,
		},
		{
			name:        "eseach without fields accepted as empty",
			initial:     "* SEARCH 1 2\r\n",
			fetchRows:   []string{listRow(2)},
			recheck:     "* ESEARCH (TAG \"{TAG}\") UID\r\n",
			wantUID:     2,
			wantMissing: 0,
		},
		{
			name:        "eseach positive count without all fails closed",
			initial:     "* SEARCH 1 2\r\n",
			fetchRows:   []string{listRow(2)},
			recheck:     "* ESEARCH (TAG \"{TAG}\") UID COUNT 1\r\n",
			wantMissing: 1,
		},
		{
			name:        "eseach min max without all fails closed",
			initial:     "* SEARCH 1 2\r\n",
			fetchRows:   []string{listRow(2)},
			recheck:     "* ESEARCH (TAG \"{TAG}\") UID MIN 1 MAX 1\r\n",
			wantMissing: 1,
		},
		{
			name:        "eseach count mismatch fails closed",
			initial:     "* SEARCH 1 2\r\n",
			fetchRows:   []string{listRow(2)},
			recheck:     "* ESEARCH (TAG \"{TAG}\") UID ALL 1 COUNT 2\r\n",
			wantMissing: 1,
		},
		{
			name:        "eseach sequence result fails closed",
			initial:     "* SEARCH 1 2\r\n",
			fetchRows:   []string{listRow(2)},
			recheck:     "* ESEARCH (TAG \"{TAG}\") ALL 1\r\n",
			wantMissing: 1,
		},
		{
			name:        "requested range still present",
			initial:     "* SEARCH 1 2 3\r\n",
			fetchRows:   []string{listRow(3)},
			recheck:     "* ESEARCH (TAG \"{TAG}\") UID ALL 2:2\r\n",
			wantMissing: 1,
		},
		{
			name:        "missing uid still present",
			initial:     "* SEARCH 1 2\r\n",
			fetchRows:   []string{listRow(2)},
			recheck:     "* SEARCH 1\r\n",
			wantMissing: 1,
		},
		{
			name:        "partial missing still present",
			initial:     "* SEARCH 1 2 3\r\n",
			fetchRows:   []string{listRow(3)},
			recheck:     "* SEARCH 2\r\n",
			wantMissing: 1,
		},
		{
			name:        "two missing both still present",
			initial:     "* SEARCH 1 2 3\r\n",
			fetchRows:   nil,
			recheck:     "* SEARCH 2 3\r\n",
			wantMissing: 2,
		},
		{
			name:          "recheck refused returns missing error",
			initial:       "* SEARCH 1 2\r\n",
			fetchRows:     []string{listRow(2)},
			recheckStatus: "NO search failed",
			wantMissing:   1,
		},
		{
			name:        "recheck budget exceeded returns missing error and discards",
			initial:     "* SEARCH 1 2\r\n",
			fetchRows:   []string{listRow(2)},
			recheck:     hugeRecheck,
			budget:      300,
			wantMissing: 1,
			wantDiscard: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			srv := newFakeListServer(t, tc.budget, func(n int32, line string) (string, string) {
				if n == 1 {
					return tc.initial, ""
				}
				recheck := tc.recheck
				if tag, _, ok := strings.Cut(line, " "); ok {
					recheck = strings.ReplaceAll(recheck, "{TAG}", tag)
				}
				return recheck, tc.recheckStatus
			}, func(n int32, _ string) string {
				if n == 1 && len(tc.fetchRows) > 0 {
					return tc.fetchRows[0]
				}
				return ""
			})

			res, err := srv.imap.ListMessages(ctx, ListOptions{AccountID: srv.account.ID, Mailbox: "INBOX", Limit: 2})
			if srv.dials.Load() != 1 || srv.searches.Load() != 2 || srv.fetches.Load() != 1 {
				t.Fatalf("dials=%d searches=%d fetches=%d, want 1/2/1", srv.dials.Load(), srv.searches.Load(), srv.fetches.Load())
			}
			if tc.wantMissing > 0 {
				var missing *MissingFetchUIDError
				var unreachable *UnreachableError
				var tooLarge *ResponseTooLargeError
				if !errors.As(err, &missing) || missing.Missing != tc.wantMissing {
					t.Fatalf("ListMessages err = %v, want MissingFetchUIDError with %d missing", err, tc.wantMissing)
				}
				if !errors.Is(err, ErrMissingFetchUID) {
					t.Fatalf("ListMessages err = %v, want ErrMissingFetchUID", err)
				}
				if errors.As(err, &unreachable) || errors.As(err, &tooLarge) {
					t.Fatalf("ListMessages err = %v, must not be UnreachableError or ResponseTooLargeError", err)
				}
			} else {
				if err != nil {
					t.Fatalf("ListMessages: %v", err)
				}
				if len(res.Messages) != 1 || res.Messages[0].UID != tc.wantUID {
					t.Fatalf("messages = %+v, want only UID %d", res.Messages, tc.wantUID)
				}
			}
			if tc.wantDiscard != (srv.host.cached.client == nil) {
				t.Fatalf("cached client discarded = %v, want %v", srv.host.cached.client == nil, tc.wantDiscard)
			}
		})
	}
}
