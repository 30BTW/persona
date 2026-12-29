package mail

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	gomessage "github.com/emersion/go-message"
	gomail "github.com/emersion/go-message/mail"
)

// attachmentMetadata binds IDs to MIME order, metadata and decoded content.
func attachmentMetadata(h *gomail.AttachmentHeader, body io.Reader, index int, dst io.Writer) (Attachment, error) {
	name, ct := PartName(h), PartType(h)
	sum := sha256.New()
	fmt.Fprintf(sum, "%d\x00%s\x00%s\x00", index, name, ct)
	n, err := io.Copy(io.MultiWriter(sum, dst), body)
	return Attachment{ID: MailAttachmentID(strconv.Itoa(index) + "-" + hex.EncodeToString(sum.Sum(nil))), Filename: name, Mime: ct, Size: n}, err
}

// nextAttachment is the shared flat walk for listings and downloads. Count
// a physical file before decoding its body, even if that decode later fails.
// Unknown charsets retain their raw bytes. Unknown transfer encodings have
// no usable header and are skipped by both callers.
func nextAttachment(r *gomail.Reader) (*gomail.AttachmentHeader, io.Reader, error) {
	for {
		part, err := r.NextPart()
		if gomessage.IsUnknownEncoding(err) {
			continue
		}
		if err != nil && !gomessage.IsUnknownCharset(err) {
			return nil, nil, err
		}
		switch h := part.Header.(type) {
		case *gomail.InlineHeader:
			// Apple Mail marks named files inline. Broken disposition
			// parameters can also make an attached text file look inline.
			if isFilePart(h.Header) {
				return &gomail.AttachmentHeader{Header: h.Header}, part.Body, nil
			}
		case *gomail.AttachmentHeader:
			disp := headerToken(h.Get("Content-Disposition"))
			if (disp == "inline" && !isFilePart(h.Header)) || (disp != "attachment" && strings.HasPrefix(contentMediaType(h.Header), "text/")) {
				continue
			}
			return h, part.Body, nil
		}
	}
}

// isFilePart: the part is marked attachment, or it is marked inline, named, and neither text nor an image.
func isFilePart(h gomessage.Header) bool {
	disposition, contentType := h.Get("Content-Disposition"), h.Get("Content-Type")
	switch headerToken(disposition) {
	case "attachment":
		return true
	case "inline":
		return !staysInline(headerToken(contentType)) && (hasParam(disposition, "filename") || hasParam(contentType, "name"))
	}
	return false
}

// staysInline: inline parts of these media types are body, never attachments. No type means text/plain (RFC 2045).
func staysInline(mediaType string) bool {
	return mediaType == "" || strings.HasPrefix(mediaType, "text/") || strings.HasPrefix(mediaType, "image/") ||
		strings.HasPrefix(mediaType, "multipart/")
}

// headerToken is a raw header value's leading token (the media type or disposition), lowercased, even when the
// parameters after it do not parse.
func headerToken(value string) string {
	token, _, _ := strings.Cut(value, ";")
	return strings.ToLower(strings.TrimSpace(token))
}

// contentMediaType is h's lowercased media type, falling back to headerToken when a parameter fails to parse.
func contentMediaType(h gomessage.Header) string {
	if mt, _, err := h.ContentType(); err == nil {
		return mt
	}
	return headerToken(h.Get("Content-Type"))
}

// hasParam reports whether a raw header value carries a non-empty key parameter in any form (key=, or the RFC 2231
// key*= and key*0=), including values in a syntax or charset Go's mime package rejects.
func hasParam(value, key string) bool {
	params, _ := MediaParams(value)
	return params[key] != ""
}

// cappedSpool stores at most left bytes but consumes the full stream. Hashing and MIME parsing therefore see
// all the data, so identity checks and the IMAP connection remain correct even when the saved file is too large.
type cappedSpool struct {
	file    io.Writer
	left    int64
	limit   int64
	resetFn func() error
}

func newFileSpool(file *os.File, limit int64) *cappedSpool {
	return &cappedSpool{
		file:  file,
		left:  limit,
		limit: limit,
		resetFn: func() error {
			if err := file.Truncate(0); err != nil {
				return err
			}
			_, err := file.Seek(0, io.SeekStart)
			return err
		},
	}
}

func (w *cappedSpool) reset() error {
	if w.resetFn == nil {
		return errors.New("attachment spool cannot be reset")
	}
	if err := w.resetFn(); err != nil {
		return err
	}
	w.left = w.limit
	return nil
}

func (w *cappedSpool) Write(p []byte) (int, error) {
	keep := min(int64(len(p)), w.left)
	if keep > 0 {
		n, err := w.file.Write(p[:int(keep)])
		w.left -= int64(n)
		if err != nil {
			return n, err
		}
		if n != int(keep) {
			return n, io.ErrShortWrite
		}
	}
	return len(p), nil
}

func messageAttachments(raw []byte) []Attachment {
	var out []Attachment
	r, _ := gomail.CreateReader(bytes.NewReader(raw))
	if r == nil {
		return nil
	}
	defer r.Close()
	for index := 1; ; index++ {
		h, body, err := nextAttachment(r)
		if err != nil {
			return out
		}
		a, err := attachmentMetadata(h, body, index, io.Discard)
		if err == nil {
			out = append(out, a)
		}
	}
}

// MaxAttachmentBytes is the hard limit on decoded bytes for both downloads
// and saves. A caller may impose a smaller limit.
const MaxAttachmentBytes = 25 << 20

var (
	ErrAttachmentTooLarge = errors.New("attachment too large")
	errAttachmentNotFound = errors.New("attachment not found")
)

func attachmentIndex(id string) (int, error) {
	indexText, digest, ok := strings.Cut(id, "-")
	index, parseErr := strconv.Atoi(indexText)
	if !ok || parseErr != nil || index < 1 || len(digest) != 64 {
		return 0, errors.New("invalid attachment id")
	}
	return index, nil
}

// ReadAttachment gives read a verified, seekable attachment for the duration
// of the call. The historical digest identifies a part, never an account.
// Resolve and authorize the requested mailbox before using that digest.
func (s *IMAP) ReadAttachment(ctx context.Context, accountID string, uid uint32, mailbox, id string, limit int64, read func(Attachment, io.ReadSeeker) error) (Attachment, error) {
	return s.ReadAttachmentWithValidity(ctx, accountID, uid, mailbox, 0, id, limit, read)
}

// ReadAttachmentWithValidity is ReadAttachment that optionally checks the
// selected mailbox's UIDVALIDITY when validity is non-zero.
func (s *IMAP) ReadAttachmentWithValidity(ctx context.Context, accountID string, uid uint32, mailbox string, validity uint32, id string, limit int64, read func(Attachment, io.ReadSeeker) error) (Attachment, error) {
	if uid == 0 {
		return Attachment{}, errors.New("invalid uid")
	}
	if limit < 0 {
		return Attachment{}, errors.New("invalid attachment limit")
	}
	a, err := s.host.Account(accountID)
	if err != nil {
		return Attachment{}, err
	}
	if accountID == "" || a.ID.String() != accountID {
		return Attachment{}, errAttachmentNotFound
	}
	index, err := attachmentIndex(id)
	if err != nil {
		return Attachment{}, err
	}
	if mailbox == "" {
		mailbox = "INBOX"
	}
	grant, err := s.host.Grant(a)
	if err != nil {
		return Attachment{}, err
	}
	limit = min(limit, MaxAttachmentBytes)
	file, err := os.CreateTemp("", "persona-mail-attachment-*")
	if err != nil {
		return Attachment{}, err
	}
	defer os.Remove(file.Name())
	defer file.Close()

	var meta Attachment
	err = s.withConn(ctx, a, "attachment "+mailbox, func(c *imapclient.Client) error {
		// A reconnect starts a new stream, including a fresh byte budget.
		dst := newFileSpool(file, limit)
		if err := dst.reset(); err != nil {
			return err
		}
		sel, err := c.Select(mailbox, &imap.SelectOptions{ReadOnly: true}).Wait()
		if err != nil {
			return FailedAt("select "+mailbox, err)
		}
		if validity != 0 && sel.UIDValidity != validity {
			return FailedAt("select "+mailbox, &UIDValidityError{Mailbox: mailbox, Expected: validity, Actual: sel.UIDValidity})
		}
		// Stream the message with a hard byte bound while preserving the
		// 128 MiB multi-attachment streaming read budget contract, spooling at
		// most limit decoded bytes for the requested attachment part.
		part, err := s.fetchPartBounded(a.ID.String(), c, imap.UID(uid), index, maxAttachmentStreamBytes, dst)
		if err != nil {
			return err
		}
		if part.ID.String() != id {
			return errAttachmentNotFound
		}
		meta = part
		return nil
	})
	if err != nil {
		return Attachment{}, err
	}
	if err := grant.Check(); err != nil {
		return Attachment{}, err
	}
	if meta.Size > limit {
		return meta, fmt.Errorf("%w: %d bytes, the limit is %d", ErrAttachmentTooLarge, meta.Size, limit)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return Attachment{}, err
	}
	return meta, read(meta, file)
}

type boundedLiteralReader struct {
	r        io.Reader
	limit    int64
	hasSize  bool
	declared int64
	consumed int64
	eof      bool
	exceeded bool
	readErr  error
}

func newBoundedLiteralReader(lit io.Reader, limit int64) *boundedLiteralReader {
	br := &boundedLiteralReader{r: lit, limit: limit}
	if lr, ok := lit.(imap.LiteralReader); ok {
		br.hasSize = true
		br.declared = lr.Size()
	}
	return br
}

func (b *boundedLiteralReader) Read(p []byte) (int, error) {
	if b.exceeded {
		return 0, ErrMessageTooLarge
	}
	if b.readErr != nil {
		return 0, b.readErr
	}
	if b.eof {
		return 0, io.EOF
	}
	if b.limit < 0 || (b.hasSize && b.declared > b.limit) {
		b.exceeded = true
		return 0, ErrMessageTooLarge
	}
	if len(p) == 0 {
		return 0, nil
	}
	left := b.limit - b.consumed + 1
	want := min(int64(len(p)), left)
	n, err := b.r.Read(p[:int(want)])
	if n > 0 {
		b.consumed += int64(n)
		if b.consumed > b.limit {
			b.exceeded = true
			return 0, ErrMessageTooLarge
		}
	}
	if err == io.EOF {
		if b.hasSize && b.consumed < b.declared {
			b.readErr = io.ErrUnexpectedEOF
			return n, io.ErrUnexpectedEOF
		}
		b.eof = true
		return n, io.EOF
	}
	if err != nil {
		b.readErr = err
		return n, err
	}
	return n, nil
}

type fetchMessage interface {
	Next() imapclient.FetchItemData
}

type fetchStream interface {
	next() fetchMessage
	close() error
	abort(msg fetchMessage, activeLit io.Reader, activeConsumed int64)
	waitClosed()
}

type imapFetchStream struct {
	s         *IMAP
	accountID string
	c         *imapclient.Client
	fetch     *imapclient.FetchCommand
}

func (f *imapFetchStream) next() fetchMessage {
	msg := f.fetch.Next()
	if msg == nil {
		return nil
	}
	return msg
}

func (f *imapFetchStream) close() error {
	return f.fetch.Close()
}

func (f *imapFetchStream) abort(msg fetchMessage, activeLit io.Reader, activeConsumed int64) {
	var raw *imapclient.FetchMessageData
	if msg != nil {
		raw, _ = msg.(*imapclient.FetchMessageData)
	}
	f.s.abortFetch(f.accountID, f.c, f.fetch, raw, activeLit, activeConsumed)
}

func (f *imapFetchStream) waitClosed() {
	<-f.c.Closed()
}

// fetchPartBounded requests only BODY.PEEK, available on IMAP4rev1, while
// enforcing a hard byte limit across every literal in the response. A UID can
// follow the literal, so verify it before releasing any of the spooled data.
func (s *IMAP) fetchPartBounded(accountID string, c *imapclient.Client, uid imap.UID, index int, maxBytes int64, dst *cappedSpool) (Attachment, error) {
	fetch := c.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{
		UID:         true,
		RFC822Size:  true,
		BodySection: []*imap.FetchItemBodySection{{Peek: true}},
	})
	return fetchPartFromStream(&imapFetchStream{
		s:         s,
		accountID: accountID,
		c:         c,
		fetch:     fetch,
	}, uid, index, maxBytes, dst)
}

func fetchPartFromStream(stream fetchStream, uid imap.UID, index int, maxBytes int64, dst *cappedSpool) (Attachment, error) {
	return fetchPartFromStreamWithReset(stream, uid, index, maxBytes, dst, dst.reset)
}

type fetchPartStream interface {
	nextMessage() fetchPartMessage
	Close() error
}

type fetchPartMessage interface {
	Next() imapclient.FetchItemData
}

type fetchPartStreamAdapter struct {
	fetch fetchPartStream
}

func (a fetchPartStreamAdapter) next() fetchMessage {
	return a.fetch.nextMessage()
}

func (a fetchPartStreamAdapter) close() error {
	return a.fetch.Close()
}

func (a fetchPartStreamAdapter) abort(fetchMessage, io.Reader, int64) {}
func (a fetchPartStreamAdapter) waitClosed()                          {}

// maxAttachmentTailBytes bounds how much of a skipped or trailing message
// literal is drained so a server cannot stream unbounded content through an
// attachment fetch.
const maxAttachmentTailBytes = defaultIMAPReadBudget

// maxAttachmentStreamBytes sits slightly above defaultIMAPReadBudget so
// DialIMAP's 128 MiB transport read budget triggers ResponseTooLargeError at
// the streaming boundary, while grossly oversized declared literals still abort
// immediately and custom non-DialIMAP streams remain strictly bounded.
const maxAttachmentStreamBytes = defaultIMAPReadBudget + (64 << 10)

func readFetchPart(fetch fetchPartStream, uid imap.UID, index int, dst io.Writer, reset func() error) (Attachment, error) {
	return fetchPartFromStreamWithReset(fetchPartStreamAdapter{fetch: fetch}, uid, index, maxAttachmentTailBytes, dst, reset)
}

func fetchPartFromStreamWithReset(stream fetchStream, uid imap.UID, index int, maxBytes int64, dst io.Writer, reset func() error) (Attachment, error) {
	remaining := maxBytes
	var (
		meta     Attachment
		spoolErr error
		spooled  bool
	)
	oversized := func(litSize int64) error {
		var reported int64
		if litSize > maxBytes {
			reported = litSize
		}
		return &MessageTooLargeError{Size: reported, Limit: maxBytes}
	}
	for msg := stream.next(); msg != nil; msg = stream.next() {
		var (
			got       imap.UID
			msgMeta   Attachment
			msgSpool  bool
			msgBadErr error
		)
		for item := msg.Next(); item != nil; item = msg.Next() {
			switch item := item.(type) {
			case imapclient.FetchItemDataUID:
				got = item.UID
			case imapclient.FetchItemDataRFC822Size:
				if item.Size > maxBytes {
					stream.abort(msg, nil, 0)
					return Attachment{}, &MessageTooLargeError{Size: item.Size, Limit: maxBytes}
				}
			case imapclient.FetchItemDataBodySection:
				if !isFullBodySection(item.Section) || item.Literal == nil {
					if item.Literal != nil {
						_, consumed, exceeded, rerr := readCappedAndDrainLiteral(item.Literal, 0, remaining)
						if rerr != nil {
							stream.waitClosed()
							return Attachment{}, FailedAt("fetch", rerr)
						}
						if exceeded {
							stream.abort(msg, item.Literal, consumed)
							return Attachment{}, oversized(item.Literal.Size())
						}
						remaining -= consumed
					}
					continue
				}
				// Skip unsolicited messages or duplicate body sections without
				// touching dst, still bounding literal drainage.
				if (got != 0 && got != uid) || spooled || msgSpool {
					_, consumed, exceeded, rerr := readCappedAndDrainLiteral(item.Literal, 0, remaining)
					if rerr != nil {
						stream.waitClosed()
						return Attachment{}, FailedAt("fetch", rerr)
					}
					if exceeded {
						stream.abort(msg, item.Literal, consumed)
						return Attachment{}, oversized(item.Literal.Size())
					}
					remaining -= consumed
					if (got == 0 || got == uid) && msgBadErr == nil {
						msgBadErr = errAttachmentNotFound
					}
					continue
				}
				if item.Literal.Size() > remaining {
					stream.abort(msg, item.Literal, 0)
					return Attachment{}, oversized(item.Literal.Size())
				}
				msgSpool = true
				br := newBoundedLiteralReader(item.Literal, remaining)
				part, err := spoolPart(br, index, dst)
				if !br.eof && !br.exceeded && br.readErr == nil {
					// Drain any unread tail of this literal through the same bounded
					// reader so the IMAP stream stays synchronized and within budget.
					_, _ = io.Copy(io.Discard, br)
				}
				if br.exceeded {
					stream.abort(msg, item.Literal, br.consumed)
					return Attachment{}, oversized(item.Literal.Size())
				}
				if br.readErr != nil {
					stream.waitClosed()
					return Attachment{}, FailedAt("fetch", br.readErr)
				}
				remaining -= br.consumed
				if err != nil {
					msgBadErr = err
				} else {
					msgMeta = part
				}
			case imapclient.FetchItemDataBinarySection:
				if item.Literal != nil {
					_, consumed, exceeded, rerr := readCappedAndDrainLiteral(item.Literal, 0, remaining)
					if rerr != nil {
						stream.waitClosed()
						return Attachment{}, FailedAt("fetch", rerr)
					}
					if exceeded {
						stream.abort(msg, item.Literal, consumed)
						return Attachment{}, oversized(item.Literal.Size())
					}
					remaining -= consumed
				}
			}
		}
		if got == 0 || got != uid {
			if msgSpool {
				// The server sent a body literal before UID for an unsolicited
				// message; discard its spooled bytes so a subsequent matching
				// UID response can still succeed while keeping the shared
				// stream byte budget (remaining) debited.
				if reset == nil {
					stream.abort(nil, nil, 0)
					return Attachment{}, errors.New("attachment spool cannot be reset")
				}
				if err := reset(); err != nil {
					stream.abort(nil, nil, 0)
					return Attachment{}, err
				}
				meta = Attachment{}
			}
			continue
		}
		if msgSpool {
			spooled = true
		}
		if msgBadErr != nil {
			spoolErr = msgBadErr
			meta = Attachment{}
		} else if msgMeta.ID != "" {
			meta = msgMeta
		}
	}
	if err := stream.close(); err != nil {
		return Attachment{}, FailedAt("fetch", err)
	}
	if spoolErr != nil {
		return Attachment{}, spoolErr
	}
	if meta.ID == "" {
		return Attachment{}, errAttachmentNotFound
	}
	return meta, nil
}

func spoolPart(raw io.Reader, index int, dst io.Writer) (Attachment, error) {
	reader, err := gomail.CreateReader(raw)
	if reader == nil {
		return Attachment{}, err
	}
	defer reader.Close()
	for ordinal := 1; ; ordinal++ {
		header, body, err := nextAttachment(reader)
		if err == io.EOF {
			return Attachment{}, errAttachmentNotFound
		}
		if err != nil {
			return Attachment{}, err
		}
		if ordinal == index {
			return attachmentMetadata(header, body, ordinal, dst)
		}
	}
}

// FetchAttachment is the bounded in-memory form for mail_save_attachment.
func (s *IMAP) FetchAttachment(ctx context.Context, accountID string, uid uint32, mailbox, id string, limit int64) (Attachment, []byte, error) {
	return s.FetchAttachmentWithValidity(ctx, accountID, uid, mailbox, 0, id, limit)
}

// FetchAttachmentWithValidity is FetchAttachment that optionally checks the
// selected mailbox's UIDVALIDITY when validity is non-zero.
func (s *IMAP) FetchAttachmentWithValidity(ctx context.Context, accountID string, uid uint32, mailbox string, validity uint32, id string, limit int64) (Attachment, []byte, error) {
	var data []byte
	meta, err := s.ReadAttachmentWithValidity(ctx, accountID, uid, mailbox, validity, id, limit, func(a Attachment, r io.ReadSeeker) error {
		b, err := io.ReadAll(io.LimitReader(r, a.Size+1))
		if err != nil {
			return err
		}
		if int64(len(b)) != a.Size {
			return errors.New("attachment changed while reading")
		}
		data = b
		return nil
	})
	return meta, data, err
}
