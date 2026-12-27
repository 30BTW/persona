// Package imessage reads the Messages app's data on a Mac (docs/plans/plan-connectors.md "5. iMessage connector"):
// ~/Library/Messages/chat.db and the address book for names, read-only, through macOS's own /usr/bin/sqlite3
// (personad is built without cgo). It runs in the node of the Mac the hub was told to read (imessage.machine): the
// files are protected by macOS (Full Disk Access), and nothing here writes to them, marks anything read or sends.
//
// Conversations are what the user sees in Messages: a person's chats over iMessage, SMS and RCS are one, a group is
// its own. Their ids are hashes (imessage-<12 hex>): no phone number in an id, a URL or a log line.
package imessage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona-extensions/extensions/imessage/internal/textfmt"
)

// ID is the connector's id: the key in hub.json, the RPCs' "id".
const ID = imessagewire.ID

// Reader reads one home's Messages data.
type Reader struct {
	Home string
	// SQLite is the sqlite3 to run; macOS's own when empty.
	SQLite string
	// Via is how this node runs, for the permission guide: "launchd" (a resident node: Full Disk Access goes to
	// personad) or "ssh" (it goes to sshd-keygen-wrapper, through the "Remote Login" switch).
	Via string
	// Executable is this personad's path, for the launchd guide.
	Executable string

	mu               sync.Mutex
	contacts         *contacts
	loaded           time.Time
	loading          *contactsLoad
	maxStdout        int64                                                                // optional per-reader cap (test seam)
	loadContactsHook func(ctx context.Context, home, sqliteBin string) (*contacts, error) // test seam
}

// contactsLoad coordinates concurrent address-book refreshes without holding r.mu across subprocess I/O.
type contactsLoad struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	aborted bool
	res     *contacts
	err     error
}

// The reader's page and status shapes are the pure contract imessagewire (docs/architecture/core-and-modules.md
// "Provider seams"); these aliases keep the module's code and tests on the old names. The tags are the contract's, so
// the JSON the Mac's reader answers is byte-identical.
type (
	// Status is whether this Mac's messages can be read, and if not, how to fix it.
	Status = imessagewire.ReaderStatus
	// Person is someone in a conversation: their number or address, and their name in this Mac's contacts.
	Person = imessagewire.Person
	// Chat is a conversation as the list shows it.
	Chat = imessagewire.Chat
	// Message is one message, or a line about the group (Kind event).
	Message = imessagewire.Message
	// Attachment is described, not copied: its file stays on the Mac.
	Attachment = imessagewire.Attachment
	// ChatsPage is a page of conversations, newest first; Before asks for the next one.
	ChatsPage = imessagewire.ChatsPage
	// MessagesPage is a page of one conversation's messages, oldest first; Before asks for the older ones.
	MessagesPage = imessagewire.MessagesPage
)

// Why a read failed (errors.Is); defined in the contract package imessagewire, so the manager names them too.
var (
	// ErrNoPermission: macOS does not let this process read the Messages data (Full Disk Access).
	ErrNoPermission = imessagewire.ErrNoPermission
	// ErrNoChat: no conversation has that id.
	ErrNoChat = imessagewire.ErrNoChat
)

func (r *Reader) chatDB() string { return filepath.Join(r.Home, "Library", "Messages", "chat.db") }

func (r *Reader) sqlite() string {
	if r.SQLite != "" {
		return r.SQLite
	}
	return "/usr/bin/sqlite3"
}

// Status checks that chat.db is there and readable.
func (r *Reader) Status(ctx context.Context) Status {
	st := Status{State: imessagewire.ReaderStateOK, Via: r.Via}
	if _, err := os.Stat(r.chatDB()); err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return r.denied(st)
		}
		st.State, st.Error = imessagewire.ReaderStateNotConfigured, imessagewire.ReaderError("这台电脑上没有「信息」的数据")
		return st
	}
	var rows []struct{ N int }
	if err := r.query(ctx, r.chatDB(), "SELECT count(*) AS n FROM chat", &rows); err != nil {
		if errors.Is(err, ErrNoPermission) {
			return r.denied(st)
		}
		st.State, st.Error = imessagewire.ReaderStateError,
			imessagewire.ReaderError("读不了「信息」的数据："+err.Error())
	}
	return st
}

func (r *Reader) denied(st Status) Status {
	st.State = imessagewire.ReaderStateNoPermission
	st.Error = imessagewire.ReaderError("macOS 不让 Persona 读这台 Mac 上的「信息」：要给它「完全磁盘访问权限」")
	if r.Via == "launchd" {
		exe := r.Executable
		if exe == "" {
			exe = "personad"
		}
		st.Guide = []string{
			"在这台 Mac 上打开「系统设置 › 隐私与安全性 › 完全磁盘访问权限」",
			"点「+」，按 ⇧⌘G 输入 " + exe + "，选中它，打开它的开关",
			"回到 Persona 刷新。personad 更新后如果又读不了，把它的开关关了再打开",
		}
	} else {
		st.Guide = []string{
			"在这台 Mac 上打开「系统设置 › 通用 › 共享」",
			"点「远程登录」右边的 ⓘ，打开「允许远程用户完全访问磁盘」",
			"回到 Persona 刷新。注意：这样经 ssh 登录这台 Mac 的任何会话都能读整个磁盘",
		}
	}
	return st
}

// Bounded output limits for sqlite3 invocations.
const (
	defaultMaxSQLiteStdoutBytes int64 = 128 << 20 // 128 MiB
	maxSQLiteStderrBytes              = 64 << 10  // 64 KiB
)

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if remain := b.limit - b.buf.Len(); remain > 0 {
		if len(p) > remain {
			p = p[:remain]
		}
		_, _ = b.buf.Write(p)
	}
	return n, nil
}

func (b *limitedBuffer) String() string { return b.buf.String() }

// safeSQLiteDBPath rejects empty or NUL-containing paths and prevents a leading hyphen from being
// parsed by sqlite3 as a command-line option.
func safeSQLiteDBPath(db string) (string, error) {
	if db == "" || strings.ContainsRune(db, 0) {
		return "", errors.New("invalid database path")
	}
	if strings.HasPrefix(db, "-") {
		return "./" + db, nil
	}
	return db, nil
}

// query runs one SELECT read-only and decodes its rows (sqlite3's -json) into out, a pointer to a slice of structs.
// Every value spliced into SQL is an integer or a checked identifier: nothing from a request reaches it as text.
func (r *Reader) query(ctx context.Context, db, sql string, out any) error {
	return queryWithSQLiteLimit(ctx, r.sqlite(), db, sql, r.maxStdout, out)
}

func queryWithSQLite(ctx context.Context, sqliteBin, db, sql string, out any) error {
	return queryWithSQLiteLimit(ctx, sqliteBin, db, sql, 0, out)
}

func queryWithSQLiteLimit(ctx context.Context, sqliteBin, db, sql string, stdoutLimit int64, out any) error {
	safeDB, err := safeSQLiteDBPath(db)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sqliteBin, "-readonly", "-bail", "-json", "-cmd", ".timeout 3000", safeDB)
	cmd.Stdin = strings.NewReader(sql)
	stderr := &limitedBuffer{limit: maxSQLiteStderrBytes}
	cmd.Stderr = stderr
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			if errors.Is(ctxErr, context.DeadlineExceeded) {
				return fmt.Errorf("sqlite3 took too long: %w", ctxErr)
			}
			return ctxErr
		}
		return fmt.Errorf("sqlite3: %s", firstLine(stderr.String(), err))
	}
	limit := stdoutLimit
	if limit <= 0 {
		limit = defaultMaxSQLiteStdoutBytes
	}
	raw, readErr := io.ReadAll(io.LimitReader(stdoutPipe, limit+1))
	if int64(len(raw)) > limit {
		cancel()
		_ = cmd.Wait()
		return errors.New("sqlite3: output exceeds limit")
	}
	waitErr := cmd.Wait()
	if waitErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			if errors.Is(ctxErr, context.DeadlineExceeded) {
				return fmt.Errorf("sqlite3 took too long: %w", ctxErr)
			}
			return ctxErr
		}
		msg := strings.ToLower(stderr.String())
		switch {
		case strings.Contains(msg, "authorization denied"), strings.Contains(msg, "not permitted"),
			strings.Contains(msg, "unable to open database"):
			return ErrNoPermission
		}
		// The error names the database's path at most, never a row.
		return fmt.Errorf("sqlite3: %s", firstLine(stderr.String(), waitErr))
	}
	if readErr != nil {
		return readErr
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil // no rows: sqlite3 prints nothing
	}
	return json.Unmarshal(raw, out)
}

func firstLine(s string, err error) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if s == "" {
		s = err.Error()
	}
	return textfmt.Cut(s, 200)
}

// appleEpoch is 2001-01-01 UTC, where Messages counts its dates from: nanoseconds since macOS 10.13, seconds before.
const appleEpoch = 978307200

func appleTime(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	if v > 1e11 || v < -1e11 {
		return time.Unix(appleEpoch+v/1e9, v%1e9).UTC()
	}
	return time.Unix(appleEpoch+v, 0).UTC()
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func ints(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ",")
}

func isContextErr(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// names are this Mac's contacts, read again every few minutes. Concurrent callers coalesce onto a single
// lock-free in-flight load while respecting individual caller context cancellation: canceling one peer
// unblocks immediately without aborting the load for remaining peers, and only the last waiter exiting
// cancels the underlying sqlite3 subprocess.
func (r *Reader) names(ctx context.Context) (*contacts, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	r.mu.Lock()
	if r.contacts != nil && time.Since(r.loaded) < 5*time.Minute {
		c := r.contacts
		r.mu.Unlock()
		return c, nil
	}
	load := r.loading
	if load != nil {
		load.waiters++
		r.mu.Unlock()
	} else {
		loadCtx, cancel := context.WithCancel(context.Background())
		load = &contactsLoad{
			done:    make(chan struct{}),
			cancel:  cancel,
			waiters: 1,
		}
		r.loading = load
		home, sqliteBin, hook := r.Home, r.sqlite(), r.loadContactsHook
		r.mu.Unlock()
		go r.runContactsLoad(load, loadCtx, home, sqliteBin, hook)
	}

	var doneCh <-chan struct{}
	if ctx != nil {
		doneCh = ctx.Done()
	}
	select {
	case <-load.done:
		return load.res, load.err
	case <-doneCh:
		var cancelLoad context.CancelFunc
		r.mu.Lock()
		load.waiters--
		if load.waiters == 0 {
			load.aborted = true
			cancelLoad = load.cancel
			if r.loading == load {
				r.loading = nil
			}
		}
		r.mu.Unlock()
		if cancelLoad != nil {
			cancelLoad()
		}
		return nil, ctx.Err()
	}
}

func (r *Reader) runContactsLoad(load *contactsLoad, loadCtx context.Context, home, sqliteBin string, hook func(context.Context, string, string) (*contacts, error)) {
	defer load.cancel()
	defer func() {
		if rec := recover(); rec != nil {
			load.err = fmt.Errorf("load contacts panic: %v", rec)
			r.mu.Lock()
			if r.loading == load {
				r.loading = nil
			}
			r.mu.Unlock()
			close(load.done)
		}
	}()

	var (
		c   *contacts
		err error
	)
	if hook != nil {
		c, err = hook(loadCtx, home, sqliteBin)
	} else {
		c, err = r.loadContactsFrom(loadCtx, home, sqliteBin)
	}
	if err != nil {
		if isContextErr(loadCtx, err) {
			load.err = err
			r.mu.Lock()
			if r.loading == load {
				r.loading = nil
			}
			r.mu.Unlock()
			close(load.done)
			return
		}
		c = &contacts{} // no names: numbers are shown instead
	}
	if c == nil {
		c = &contacts{}
	}

	r.mu.Lock()
	if !load.aborted && r.loading == load && loadCtx.Err() == nil {
		r.contacts, r.loaded = c, time.Now()
		load.res = c
	} else {
		if loadCtx.Err() != nil {
			load.err = loadCtx.Err()
		} else {
			load.err = context.Canceled
		}
	}
	if r.loading == load {
		r.loading = nil
	}
	r.mu.Unlock()
	close(load.done)
}
