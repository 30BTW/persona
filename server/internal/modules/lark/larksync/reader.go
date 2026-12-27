package larksync

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/syncalgo"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// The reader and the run are shared with the Lark extension (server/extensions/lark/syncread, syncrun). This file and
// service_store.go are where the built-in sync meets them: its records, messages and kinds of error, both ways.

// reader reads one binding. One per binding: its rate limits are its own.
type reader interface {
	syncrun.Reader
	Media(ctx context.Context, b syncread.Binding, token tokenFunc, ref string, limit int64) ([]byte, string, error)
}

type tokenFunc = func(ctx context.Context) (string, error)

// readerApp is what the reader needs of an app: never its secret.
func readerApp(a larksyncwire.App) syncread.App {
	return syncread.App{AppID: syncread.AppID(a.AppID), Domain: a.Domain}
}

// each converts a slice, keeping nil nil.
func each[A, B any](in []A, f func(A) B) []B {
	if in == nil {
		return nil
	}
	out := make([]B, len(in))
	for i, v := range in {
		out[i] = f(v)
	}
	return out
}

// readerToken hands the reader the hub's token failures as its own kind of error: it stops a run by their kind.
func readerToken(token tokenFunc) tokenFunc {
	return func(ctx context.Context) (string, error) {
		tok, err := token(ctx)
		return tok, readerError(err)
	}
}

func readerError(err error) error {
	var e *larksyncwire.Error
	if errors.As(err, &e) && e != nil {
		return &syncread.Error{Kind: syncread.ErrorKind(e.Kind), Op: e.Op, Code: e.Code, HTTPStatus: e.HTTPStatus, Msg: e.Msg, RetryAfter: e.RetryAfter}
	}
	return err
}

// hubError is a reader's failure as the hub's error.
func hubError(err error) error {
	var e *syncread.Error
	switch {
	case errors.As(err, &e) && e != nil:
		return &larksyncwire.Error{Kind: string(e.Kind), Op: e.Op, Code: e.Code, HTTPStatus: e.HTTPStatus, Msg: e.Msg, RetryAfter: e.RetryAfter}
	case errors.Is(err, syncread.ErrTooLarge):
		return fmt.Errorf("%w%s", botcard.ErrTooLarge, strings.TrimPrefix(err.Error(), syncread.ErrTooLarge.Error()))
	}
	return err
}

func readerSource(r larksyncwire.SourceRef) syncread.SourceRef { return syncread.SourceRef(r) }
func hubSource(r syncread.SourceRef) larksyncwire.SourceRef    { return larksyncwire.SourceRef(r) }

func readerRecord(r larksyncwire.IndexRecord) syncread.IndexRecord {
	return syncread.IndexRecord{Key: r.Key, Kind: syncread.RecordKind(r.Kind), Revision: r.Revision, BodyHash: r.BodyHash, Sources: each(r.Sources, readerSource), Updated: r.Updated}
}

func hubRecord(r syncread.IndexRecord) larksyncwire.IndexRecord {
	return larksyncwire.IndexRecord{Key: r.Key, Kind: string(r.Kind), Revision: r.Revision, BodyHash: r.BodyHash, Sources: each(r.Sources, hubSource), Updated: r.Updated}
}

func hubMessage(m syncread.Message) larksyncwire.Message {
	return larksyncwire.Message{ID: string(m.ID), ChatID: string(m.ChatID), ChatName: m.ChatName, ChatType: string(m.ChatType), ThreadID: string(m.ThreadID),
		SenderID: string(m.SenderID), SenderName: m.SenderName, Mine: m.Mine, Type: string(m.Type), Text: m.Text, At: m.At,
		Files: each(m.Files, func(a syncread.Attachment) larksyncwire.Attachment {
			return larksyncwire.Attachment{Ref: a.Ref, Name: a.Name, Kind: string(a.Kind)}
		}),
		Sources: each(m.Sources, hubSource)}
}

// TokenFromURL returns the document, wiki or minutes token used by the knowledge base.
func TokenFromURL(u string) (kind, token string) { return syncalgo.TokenFromURL(u) }

// MessageFingerprint matches messages across sync and gateway reads.
func MessageFingerprint(chatName, sender string, at time.Time, body string) string {
	return syncalgo.MessageFingerprint(chatName, sender, at, body)
}
