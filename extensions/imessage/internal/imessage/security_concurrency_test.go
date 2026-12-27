package imessage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestServePackagedRejectsUnicodeFoldedAndDuplicateKeepBypass(t *testing.T) {
	sqlite := sqlite3WithJSON(t)
	r := &Reader{Home: messagesHome, SQLite: sqlite}
	ctx := context.Background()

	cases := []struct {
		name   string
		method string
		params string
	}{
		{"chats duplicate keep bypass", "connector.chats", `{"id":"imessage","keep":"contacts","keep":""}`},
		{"chats kelvin sign keep bypass", "connector.chats", `{"id":"imessage","keep":"contacts","\u212aeep":""}`},
		{"chats uppercase keep bypass", "connector.chats", `{"id":"imessage","keep":"contacts","Keep":""}`},
		{"changes kelvin sign keep", "connector.changes", `{"id":"imessage","\u212aeep":"contacts"}`},
		{"search duplicate query", "connector.search", `{"id":"imessage","keep":"contacts","query":"a","query":"b"}`},
		{"chats trailing token", "connector.chats", `{"id":"imessage","keep":"contacts"} extra`},
		{"chats non-object null", "connector.chats", `null`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := ServePackaged(ctx, r, tc.method, []byte(tc.params))
			if err == nil {
				t.Fatalf("%s(%s) unexpectedly succeeded with %+v", tc.method, tc.params, res)
			}
			_, msg := extCodeMessage(t, err)
			if msg != "invalid parameters" {
				t.Fatalf("%s(%s) error message = %q, want invalid parameters", tc.method, tc.params, msg)
			}
		})
	}

	// Forward-compatible additive unknown fields remain allowed (A6 rolling upgrade).
	if _, err := ServePackaged(ctx, r, "connector.chats", []byte(`{"id":"imessage","keep":"contacts","limit":1,"future_hint":true}`)); err != nil {
		t.Fatalf("ServePackaged rejected additive field: %v", err)
	}
}

func TestReaderNamesDoesNotBlockCanceledPeerWhileLoading(t *testing.T) {
	realSQLite := sqlite3WithJSON(t)
	home := copyHomeWithInboundContact(t, realSQLite, false)

	loadEntered := make(chan struct{})
	r := &Reader{
		Home:   home,
		SQLite: makeCancelSQLiteWrapper(t, realSQLite, "AddressBook-v22.abcddb", func() { close(loadEntered) }),
		Via:    "ssh",
	}

	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()
	errA := make(chan error, 1)
	go func() {
		_, err := r.names(ctxA)
		errA <- err
	}()
	<-loadEntered

	// Peer B has a short deadline while A is blocked in sqlite3; B must return promptly on ctx cancel
	// instead of blocking behind r.mu until A finishes or times out.
	ctxB, cancelB := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelB()
	start := time.Now()
	_, errB := r.names(ctxB)
	elapsed := time.Since(start)
	if !errors.Is(errB, context.DeadlineExceeded) {
		cancelA()
		<-errA
		t.Fatalf("peer B error = %v, want context.DeadlineExceeded", errB)
	}
	if elapsed > time.Second {
		cancelA()
		<-errA
		t.Fatalf("peer B blocked %v waiting on r.mu during peer A's load", elapsed)
	}

	cancelA()
	if err := <-errA; !errors.Is(err, context.Canceled) {
		t.Fatalf("peer A error = %v, want context.Canceled", err)
	}
}

func TestReaderQueryPreventsSQLiteHyphenFlagInjection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell wrapper requires POSIX sh")
	}
	sqlite := sqlite3WithJSON(t)
	dir := t.TempDir()
	// Create a relative directory starting with '-' inside dir and run query with a hyphen-prefixed relative db path.
	hyphenHome := "-evil"
	chatDir := filepath.Join(dir, hyphenHome, "Library", "Messages")
	if err := os.MkdirAll(chatDir, 0o700); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(filepath.Join(messagesHome, "Library", "Messages", "chat.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chatDir, "chat.db"), src, 0o600); err != nil {
		t.Fatal(err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	r := &Reader{Home: hyphenHome, SQLite: sqlite, Via: "ssh"}
	st := r.Status(context.Background())
	if st.State != "ok" {
		t.Fatalf("hyphen-prefixed Home failed SQLite status check (flag injection): %+v", st)
	}
}

func TestReaderQueryBoundsOversizedStdoutAndStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell wrapper requires POSIX sh")
	}
	wrapper := filepath.Join(t.TempDir(), "loud-sqlite")
	// Emit >256 KiB on stderr and exit 1; firstLine must remain bounded and readable.
	script := "#!/bin/sh\nawk 'BEGIN{for(i=0;i<5000;i++) printf \"errline-%05d xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\\n\", i}' >&2\nexit 1\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &Reader{Home: messagesHome, SQLite: wrapper}
	var out []struct{ N int }
	err := r.query(context.Background(), r.chatDB(), "SELECT 1", &out)
	if err == nil || !strings.HasPrefix(err.Error(), "sqlite3: errline-00000") {
		t.Fatalf("unexpected stderr-bounded error: %v", err)
	}

	// Oversized stdout must fail closed and terminate the subprocess promptly.
	bigOut := filepath.Join(t.TempDir(), "big-stdout-sqlite")
	bigScript := "#!/bin/sh\nawk 'BEGIN{printf \"[\"; for(i=0;i<500;i++) printf \"%s{\\\"n\\\":%d}\", (i?\",\":\"\"), i; printf \"]\"}'\n"
	if err := os.WriteFile(bigOut, []byte(bigScript), 0o755); err != nil {
		t.Fatal(err)
	}
	rBig := &Reader{Home: messagesHome, SQLite: bigOut, maxStdout: 4096}
	err = rBig.query(context.Background(), rBig.chatDB(), "SELECT 1", &out)
	if err == nil || !strings.Contains(err.Error(), "exceeds limit") {
		t.Fatalf("oversized stdout error = %v, want exceeds limit", err)
	}
}

func TestReaderSearchOrphanOnlyMatchesReturnsEmpty(t *testing.T) {
	r := multiChatFixture(t)
	modifyMultiChatFixture(t, r, `
INSERT INTO message (ROWID, guid, text, handle_id, service, date, is_from_me, is_read, item_type, associated_message_type)
  VALUES (980, 'msg-orphan-980', 'unique_orphan_needle_xyz', 1, 'iMessage', 800000000000000000, 0, 0, 0, 0);
INSERT INTO chat_message_join (chat_id, message_id, message_date) VALUES (99999, 980, 800000000000000000);
`)
	hits, err := r.Search(context.Background(), "unique_orphan_needle_xyz", 10, fixtureSince, KeepAll)
	if err != nil {
		t.Fatalf("Search orphan-only match failed: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("Search orphan-only match returned %+v, want empty", hits)
	}
}

func TestReaderNamesSingleflightPartialCancelPreservesHealthyPeer(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls int
	r := &Reader{
		Home: messagesHome,
		loadContactsHook: func(ctx context.Context, _, _ string) (*contacts, error) {
			calls++
			close(started)
			select {
			case <-release:
				c := &contacts{byNumber: map[string]string{}, bySeven: map[string]string{}, byEmail: map[string]string{}}
				c.addNumber("+15550101", "李四")
				return c, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}

	resA := make(chan *contacts, 1)
	errA := make(chan error, 1)
	go func() {
		c, err := r.names(context.Background())
		resA <- c
		errA <- err
	}()
	<-started

	ctxB, cancelB := context.WithCancel(context.Background())
	errB := make(chan error, 1)
	go func() {
		_, err := r.names(ctxB)
		errB <- err
	}()
	// Wait deterministically until peer B has joined the in-flight singleflight load.
	waitDeadline := time.NewTimer(2 * time.Second)
	defer waitDeadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		r.mu.Lock()
		waiters := 0
		if r.loading != nil {
			waiters = r.loading.waiters
		}
		r.mu.Unlock()
		if waiters >= 2 {
			break
		}
		select {
		case <-waitDeadline.C:
			close(release)
			t.Fatal("peer B did not join in-flight contacts load")
		case <-tick.C:
		}
	}

	cancelB()
	if err := <-errB; !errors.Is(err, context.Canceled) {
		close(release)
		t.Fatalf("canceled peer B err = %v, want context.Canceled", err)
	}

	// Releasing the load must deliver full contacts to healthy peer A in a single load call.
	close(release)
	if err := <-errA; err != nil {
		t.Fatalf("healthy peer A err = %v", err)
	}
	cA := <-resA
	if cA == nil || cA.name("+15550101") != "李四" {
		t.Fatalf("healthy peer A contacts = %+v, want 李四", cA)
	}
	if calls != 1 {
		t.Fatalf("loadContactsHook calls = %d, want 1", calls)
	}
}

func TestReaderAttachmentsClampsNegativeSize(t *testing.T) {
	r := multiChatFixture(t)
	modifyMultiChatFixture(t, r, `UPDATE attachment SET total_bytes = -42;`)
	files, err := r.attachments(context.Background(), []int64{6})
	if err != nil {
		t.Fatalf("attachments: %v", err)
	}
	if len(files[6]) != 1 || files[6][0].Size != 0 {
		t.Fatalf("negative attachment size was not clamped to 0: %+v", files[6])
	}
}
